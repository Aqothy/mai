import AquaCanvas
import CoreGraphics
import Foundation
import Observation

/// Store observation, incremental row rebuilds, and frame-paced live streaming.
extension TranscriptController {
    func start(store: ThreadStore, threadID: String) {
        guard self.store == nil else { return }
        self.store = store
        self.threadID = threadID
        if let saved = store.savedTranscriptPlace(for: threadID) {
            restoreSavedPlace(saved)
        }
        if let remembered = store.transcriptMeasuredHeights(for: threadID) {
            canvas.seedMeasuredSizes(remembered)
        }
        observeStore()
        canvas.beginRevealTimeout()
    }

    private func observeStore() {
        guard let store, let threadID else { return }
        let thread = withObservationTracking {
            store.selectedThread
        } onChange: { [weak self] in
            Task { @MainActor [weak self] in self?.observeStore() }
        }
        guard let thread, thread.id == threadID else { return }
        hasOlderTurns = thread.older != nil

        let planChanged = !Self.samePlan(plan, thread.plan)
        plan = thread.plan

        let canDiffPrefix =
            lastSnapshotID == thread.snapshotID
            && thread.turnRevisions.count == thread.turns.count
            && turnRevisions.count == turns.count
            && turns.count <= thread.turns.count

        if canDiffPrefix {
            var firstChanged = 0
            while firstChanged < turns.count,
                turns[firstChanged].id == thread.turns[firstChanged].id,
                turnRevisions[firstChanged] == thread.turnRevisions[firstChanged]
            {
                firstChanged += 1
            }
            if firstChanged == thread.turns.count && turns.count == thread.turns.count && !planChanged {
                loadOlderTurnsIfNearTop()
                return
            }
            if firstChanged < turns.count {
                turns.removeSubrange(firstChanged...)
            }
            for index in firstChanged..<thread.turns.count {
                turns.append(TranscriptTurn(thread.turns[index]))
            }
            turnRevisions = thread.turnRevisions
            updateWorkingPhrase()
            updateStreams()
            rebuildRows(fromTurnIndex: firstChanged)
        } else {
            lastSnapshotID = thread.snapshotID
            turns = thread.turns.map(TranscriptTurn.init)
            turnRevisions = thread.turnRevisions
            updateWorkingPhrase()
            updateStreams()
            rebuildRows()
        }
        loadOlderTurnsIfNearTop()
    }

    func loadOlderTurnsIfNearTop() {
        guard hasOlderTurns, let store, !canvas.isAwaitingInitialAlignment, let viewport = canvas.lastViewport else {
            return
        }
        guard canvas.viewportTop < max(240, viewport.visibleHeight) else {
            requestedOlderBefore = nil
            return
        }
        guard let oldest = turns.first?.id, requestedOlderBefore != oldest else { return }
        requestedOlderBefore = oldest
        Task { await store.loadOlderTurns() }
    }

    func rebuildRows(fromTurnIndex firstChangedTurn: Int = 0) {
        let builder = TranscriptBuilder(
            blocks: { [self] messageID, source in blocks(forMessage: messageID, source: source) },
            metrics: { [self] messageID in streams[messageID]?.metrics ?? parsedMessages[messageID]?.metrics },
            hasStreamedBlocks: { [self] messageID in streams[messageID]?.blocks.isEmpty == false },
            expandedTurnIDs: expandedTurnIDs, workingPhrase: workingPhrase, plan: plan)
        let existingCount = canvas.items.count
        guard existingCount > 0 else {
            setRows(builder.rows(for: turns))
            return
        }
        let startRow: Int
        let replacement: [TranscriptRow]
        if firstChangedTurn > 0, firstChangedTurn <= turns.count {
            let prevTurnID = turns[firstChangedTurn - 1].id
            var lastPrevRow: Int?
            var idx = existingCount - 1
            while idx >= 0 {
                if row(at: idx)?.turnID == prevTurnID {
                    lastPrevRow = idx
                    break
                }
                idx -= 1
            }
            if let lastPrevRow {
                startRow = lastPrevRow + 1
                replacement = builder.rows(
                    for: turns[firstChangedTurn...], hasRunningTurn: turns.contains(where: \.isRunning))
            } else {
                startRow = 0
                replacement = builder.rows(for: turns)
            }
        } else {
            startRow = 0
            replacement = builder.rows(for: turns)
        }
        let oldCount = existingCount - startRow
        let shorter = min(oldCount, replacement.count)
        func same(_ old: Int, _ new: Int) -> Bool {
            guard let existing = row(at: old) else { return false }
            return existing.id == replacement[new].id && existing.kind == replacement[new].kind
        }
        var prefix = 0
        while prefix < shorter, same(startRow + prefix, prefix) { prefix += 1 }
        var suffix = 0
        while suffix < shorter - prefix, same(existingCount - 1 - suffix, replacement.count - 1 - suffix) { suffix += 1 }
        guard prefix < oldCount || prefix < replacement.count else { return }
        replaceRows(
            (startRow + prefix)..<(existingCount - suffix),
            with: Array(replacement[prefix..<(replacement.count - suffix)]), heights: [:])
    }

    private func blocks(forMessage messageID: String, source: String) -> [MarkdownBlock]? {
        if let stream = streams[messageID] { return stream.blocks }
        if let parsed = parsedMessages[messageID], parsed.source == source { return parsed.blocks }
        return nil
    }

    func toggleExpansion(turnID: String) {
        canvas.noteExpansion()
        if expandedTurnIDs.remove(turnID) == nil { expandedTurnIDs.insert(turnID) }
        rebuildRows()
    }

    private func updateWorkingPhrase() {
        guard let turn = turns.last(where: \.isRunning) else { return }
        let key = "\(turn.id)|\(turn.entries.last?.ref ?? "")"
        guard key != workingActivityKey else { return }
        if workingActivityKey != nil { workingPhrase = ChatWorkingPhrases.next(after: workingPhrase) }
        workingActivityKey = key
    }

    // MARK: Streaming

    private func updateStreams() {
        guard let store, let threadID else { return }
        var live: Set<String> = []
        for turn in turns where turn.isRunning {
            for entry in turn.entries where entry.kind == .assistantMessage || entry.kind == .reasoning {
                let kind: TranscriptMessage.Kind = entry.kind == .reasoning ? .thought : .assistant
                let messageID = "\(turn.id)|\(entry.ref)"
                live.insert(messageID)
                var stream = streams[messageID] ?? TranscriptStream(kind: kind, text: nil, entryText: entry.text)
                stream.kind = kind
                stream.text = store.streamingText(threadID: threadID, rowID: messageID)
                stream.entryText = entry.text
                streams[messageID] = stream
            }
        }
        for (messageID, stream) in streams where !live.contains(messageID) && !stream.isFinishing {
            var finishing = stream
            finishing.isFinishing = true
            finishing.entryText = finalText(of: messageID) ?? stream.currentText
            finishing.text = nil
            streams[messageID] = finishing
        }
        canvas.setNeedsFrameUpdates(!streams.isEmpty)
    }

    private static func samePlan(_ lhs: [PlanEntry], _ rhs: [PlanEntry]) -> Bool {
        guard lhs.count == rhs.count else { return false }
        for (a, b) in zip(lhs, rhs) where a.content != b.content || a.status != b.status || a.priority != b.priority {
            return false
        }
        return true
    }

    private func finalText(of messageID: String) -> String? {
        for turn in turns {
            for entry in turn.entries where "\(turn.id)|\(entry.ref)" == messageID { return entry.text }
        }
        return nil
    }

    func streamFrameDidTick() {
        guard canvas.columnWidth > 0 else { return }
        let reducesMotion = CanvasMotion.isReduced
        for (messageID, var stream) in streams where !stream.isInFlight {
            let text = stream.currentText
            guard stream.isFinishing || stream.releasedLength < text.utf8.count else { continue }
            let shown = stream.releasedLength
            let released = String(stream.release(text, reducesMotion: reducesMotion || canvas.isAwaitingInitialAlignment))
            guard stream.isFinishing || stream.releasedLength > shown else { continue }
            stream.isInFlight = true
            streams[messageID] = stream
            let update = TranscriptStreamWorker.Update(
                messageID: messageID, kind: stream.kind, text: released, isFinished: stream.isFinishing,
                width: canvas.columnWidth, style: canvas.style, codeColors: [:], isDark: canvas.palette?.isDark)
            let worker = streamWorker
            Task { [weak self] in
                let result = await worker.run(update)
                self?.applyStream(result)
            }
        }
    }

    private func applyStream(_ result: TranscriptStreamWorker.Result) {
        canvas.updating { applyStreamResult(result) }
    }

    private func applyStreamResult(_ result: TranscriptStreamWorker.Result) {
        guard var stream = streams[result.messageID] else { return }
        canvas.pauseBackfillBriefly(rebuildAfter: false)
        stream.isInFlight = false
        if result.isFinished {
            streams[result.messageID] = nil
            cacheParsedMessage(
                id: result.messageID, source: stream.entryText, blocks: result.blocks, metrics: result.metrics)
            canvas.setNeedsFrameUpdates(!streams.isEmpty)
        } else {
            guard result.textLength >= stream.shownLength else {
                streams[result.messageID] = stream
                return
            }
            stream.blocks = result.blocks
            stream.metrics = result.metrics
            stream.shownLength = result.textLength
            streams[result.messageID] = stream
        }
        applyStreamRows(result)
    }

    private func applyStreamRows(_ result: TranscriptStreamWorker.Result) {
        let messageID = result.messageID
        let parts = messageID.split(separator: "|", maxSplits: 1)
        let parsedTurnID = parts.first.map(String.init) ?? ""
        let parsedRef = parts.count > 1 ? String(parts[1]) : messageID
        let message = TranscriptMessage(kind: result.kind, turnID: parsedTurnID, ref: parsedRef)
        let firstID = message.parsedRowID(at: 0)

        var existing: [Int] = []
        if let first = canvas.layout.index(for: firstID) {
            var index = first
            while index < canvas.items.count, let existingRow = row(at: index),
                existingRow.sourceID == messageID, existingRow.role == message.role
            {
                existing.append(index)
                index += 1
            }
        }
        let turnID = existing.first.flatMap { row(at: $0)?.turnID } ?? (parsedTurnID.isEmpty ? nil : parsedTurnID)
        let expectedRowCount =
            if result.blocks.isEmpty {
                0
            } else if result.kind == .assistant {
                result.blocks.count
            } else {
                1
            }
        let selectionFollows = selectionEnd(atEndOf: existing)
        let laidOut = result.width == canvas.columnWidth && result.styleVersion == canvas.style.version ? result.rows : []
        var heights: [String: CGFloat] = [:]
        let sameCountAndIDs =
            existing.count == expectedRowCount
            && (existing.isEmpty || canvas.items[existing[existing.count - 1]].id == message.parsedRowID(at: existing.count - 1))

        var changedRows: [(Int, TranscriptRow)] = []
        var replacementRows: [TranscriptRow] = []
        if sameCountAndIDs, !existing.isEmpty {
            changedRows.reserveCapacity(result.rows.count)
            for row in result.rows where row.index < existing.count {
                let id = message.parsedRowID(at: row.index)
                let rowMetrics = row.index < result.metrics.count ? result.metrics[row.index] : nil
                let updated = TranscriptRow(
                    id: id, sourceID: messageID, kind: row.kind, messageID: message.messageID, role: message.role,
                    turnID: turnID, metrics: rowMetrics)
                changedRows.append((existing[row.index], updated))
            }
        } else {
            let kinds = TranscriptMessage.rowKinds(for: result.blocks, kind: result.kind)
            replacementRows = kinds.enumerated().map { index, kind in
                let rowMetrics = index < result.metrics.count ? result.metrics[index] : nil
                return TranscriptRow(
                    id: message.parsedRowID(at: index), sourceID: messageID, kind: kind,
                    messageID: message.messageID, role: message.role, turnID: turnID, metrics: rowMetrics)
            }
        }

        // Only notify UIKit's textWillChange/textDidChange when the selected text itself actually changes
        // (or grows at the stream tail); firing it on every streaming tick dismisses UIKit's edit menu.
        let selectedTextChanges: Bool = {
            if selectionFollows != nil { return true }
            guard let ordered = canvas.orderedSelection(), let first = existing.first, let last = existing.last,
                ordered.start.index <= last && ordered.end.index >= first
            else { return false }
            let lo = max(ordered.start.index, first)
            let hi = min(ordered.end.index, last)
            let updatedByIndex: [Int: TranscriptRow] =
                if sameCountAndIDs {
                    Dictionary(uniqueKeysWithValues: changedRows)
                } else {
                    Dictionary(
                        uniqueKeysWithValues: replacementRows.enumerated().compactMap { offset, row in
                            offset < existing.count ? (existing[offset], row) : nil
                        })
                }
            for idx in lo...hi {
                if !sameCountAndIDs, (idx - first) >= replacementRows.count { return true }
                guard let nextRow = updatedByIndex[idx] else { continue }
                guard let oldText = canvas.selectableText(ofItemAt: idx) else { return true }
                let newText = RowSelectableText.string(for: nextRow.kind, style: canvas.style) ?? ""
                let oldNS = oldText as NSString
                let newNS = newText as NSString
                let from = idx == ordered.start.index ? min(ordered.start.offset, oldNS.length) : 0
                let to = idx == ordered.end.index ? min(ordered.end.offset, oldNS.length) : oldNS.length
                if to > newNS.length { return true }
                if from < to {
                    let slice = NSRange(location: from, length: to - from)
                    if oldNS.substring(with: slice) != newNS.substring(with: slice) { return true }
                }
            }
            return false
        }()
        if selectedTextChanges { canvas.host?.selectedTextWillChange() }

        let lastRowID: String?
        if sameCountAndIDs, !existing.isEmpty {
            for row in laidOut where row.index < existing.count {
                let id = message.parsedRowID(at: row.index)
                heights[id] = row.prepared.height
                canvas.measuredItemHeights[id] = row.prepared.height
            }
            updateRows(changedRows, heights: heights)
            lastRowID = message.parsedRowID(at: existing.count - 1)
        } else {
            for row in laidOut where row.index < replacementRows.count && replacementRows[row.index].kind == row.kind {
                heights[replacementRows[row.index].id] = row.prepared.height
                canvas.measuredItemHeights[replacementRows[row.index].id] = row.prepared.height
            }
            if let first = existing.first, let last = existing.last {
                replaceRows(first..<(last + 1), with: replacementRows, heights: heights, shouldSchedule: false)
            } else {
                rebuildRows()
                setHeights(heights)
            }
            lastRowID = replacementRows.last?.id
        }
        for row in laidOut where row.index < expectedRowCount {
            let id = message.parsedRowID(at: row.index)
            guard let rowIndex = canvas.layout.index(for: id), self.row(at: rowIndex)?.kind == row.kind else { continue }
            let key = canvas.currentKey(forItemAt: rowIndex)
            let entry = PreparedEntry(itemID: id, key: key, content: row.prepared)
            canvas.storePreparedItem(entry)
        }
        if !sameCountAndIDs || (laidOut.isEmpty && !result.rows.isEmpty) {
            canvas.scheduleWork()
        }
        if canvas.isAwaitingInitialAlignment { canvas.alignInitialIfPossible() }
        var selectionGrew = false
        if let selectionFollows, let lastID = lastRowID, let index = canvas.layout.index(for: lastID),
            let length = canvas.selectableLength(ofItemAt: index), var selection = canvas.selection
        {
            let end = TextPosition(itemID: lastID, offset: length)
            if selectionFollows == .anchor { selection.anchor = end } else { selection.focus = end }
            canvas.selection = selection
            selectionGrew = true
        }
        if selectedTextChanges { canvas.host?.selectedTextDidChange() }
        if selectionGrew { canvas.host?.setNeedsSelectionDisplay() }
        canvas.host?.setNeedsItemPlacement()
    }

    private enum SelectionEnd { case anchor, focus }

    private func selectionEnd(atEndOf indices: [Int]) -> SelectionEnd? {
        guard let selection = canvas.selection, !selection.isEmpty, let last = indices.last,
            let length = canvas.selectableLength(ofItemAt: last)
        else { return nil }
        let end = TextPosition(itemID: canvas.items[last].id, offset: length)
        guard let ordered = canvas.orderedSelection(), ordered.end.index == last, ordered.end.offset == length else {
            return nil
        }
        return selection.focus == end ? .focus : .anchor
    }
}

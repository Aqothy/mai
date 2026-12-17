import AquaDisplay
import AquaText
import CoreGraphics
import Foundation

/// Chat-domain coordinator over `AquaDisplay.DisplayController`: observes
/// `ThreadStore`, turns conversation turns into display items, drives live
/// Markdown streaming, persists reading place and measured sizes, and handles
/// chat-specific actions (turn expansion, Copy Reply, Comment target).
@MainActor
final class TranscriptController {
    // Nonisolated for back-deployment: avoids the isolated-deinit runtime bug (swiftlang/swift#88036).
    nonisolated deinit {
        let retained = (parsedMessages, turns, turnRevisions)
        parsedMessages = [:]
        turns = []
        turnRevisions = []
        Task.detached(priority: .utility) { withExtendedLifetime(retained) {} }
    }

    let canvas: DisplayController
    let imageProvider = TranscriptImageProvider()

    // Content state used by TranscriptController+Rows.
    var store: ThreadStore?
    var threadID: String?
    var turns: [TranscriptTurn] = []
    var plan: [PlanEntry] = []
    var lastSnapshotID: Int?
    var turnRevisions: [Int] = []
    var expandedTurnIDs: Set<String> = []
    var workingPhrase = ChatWorkingPhrases.next(after: nil)
    var workingActivityKey: String?
    var parsedMessages: [String: (source: String, blocks: [MarkdownBlock], metrics: [TextMetrics])] = [:]
    var streams: [String: TranscriptStream] = [:]
    var hasOlderTurns = false
    var requestedOlderBefore: String?
    let streamWorker = TranscriptStreamWorker()
    var openStarted = ContinuousClock.now

    init(configuration: DisplayConfiguration = TranscriptController.defaultConfiguration) {
        let initialStyle = TranscriptStyle.current()
        let initialAppearance = DisplayAppearance.fallback.with(
            colors: TranscriptPalette.fallback, theme: initialStyle, themeVersion: initialStyle.version)
        canvas = DisplayController(configuration: configuration, appearance: initialAppearance)
        wireCanvasCallbacks()
    }

    static var defaultConfiguration: DisplayConfiguration {
        DisplayConfiguration(
            layout: ListLayout(maxWidth: 760, horizontalPadding: 16),
            scrollBehavior: .bottomPinned)
    }

    static var testingConfiguration: DisplayConfiguration {
        DisplayConfiguration(
            layout: ListLayout(maxWidth: 760, horizontalPadding: 16),
            laysOutItems: false,
            scrollBehavior: .bottomPinned)
    }

    private func wireCanvasCallbacks() {
        canvas.appearanceProvider = { base in
            base.with(colors: TranscriptPalette.resolve(isDark: base.isDark))
        }
        canvas.onEnvironmentChange = { [weak self] in
            guard let self else { return }
            let updated = TranscriptStyle.current()
            if updated.version != self.style.version {
                self.canvas.setTheme(updated, version: updated.version)
            }
        }
        canvas.onFrameTick = { [weak self] in self?.streamFrameDidTick() }
        canvas.onNearLeadingEdge = { [weak self] in self?.loadOlderTurnsIfNearTop() }
        canvas.onExpanded = { [weak self] source, expanded in
            guard let self, let pending = source as? TranscriptPendingItem else { return }
            let builtRows = expanded.compactMap { $0 as? TranscriptRow }
            let blocks = Self.extractBlocks(from: builtRows, kind: pending.message.kind)
            let metrics = builtRows.map(\.metrics)
            self.cacheParsedMessage(id: pending.message.id, source: pending.source, blocks: blocks, metrics: metrics)
        }
        canvas.onDetach = { [weak self] saved in
            self?.persistOnDetach(savedPlace: saved)
        }
        canvas.isInitialAlignmentBlocked = { [weak self] pendingRestore in
            guard let self, let saved = pendingRestore,
                self.canvas.index(forItemID: saved.anchorID) == nil,
                let stream = self.streams[saved.groupID]
            else { return false }
            return stream.shownLength < stream.currentText.utf8.count
        }
        #if DEBUG
            canvas.onDidShow = { [weak self] in
                ChatBenchmarkAutoRun.isNativeGeometryWarm = true
                ChatBenchmarkAutoRun.isInitialAlignmentComplete = true
                if let openStarted = self?.openStarted {
                    let elapsed = openStarted.duration(to: .now)
                    let ms = elapsed.components.seconds * 1000 + elapsed.components.attoseconds / 1_000_000_000_000_000
                    ChatBenchmarkAutoRun.trace("transcript shown ms=\(ms)")
                }
            }
            canvas.onVisibleItemsReady = {
                if !ChatBenchmarkAutoRun.isTranscriptWarm {
                    ChatBenchmarkAutoRun.noteTranscriptWarm()
                }
            }
        #endif
    }

    // MARK: Item conversions

    static func canvasItem(for row: TranscriptRow) -> any DisplayItem {
        if case .pendingMessage(let message, let source) = row.kind {
            return TranscriptPendingItem(row: row, message: message, source: source)
        }
        return row
    }

    static func transcriptRow(from item: any DisplayItem) -> TranscriptRow? {
        if let row = item as? TranscriptRow { return row }
        if let pending = item as? TranscriptPendingItem { return pending.row }
        return nil
    }

    func row(at index: Int) -> TranscriptRow? {
        guard canvas.items.indices.contains(index) else { return nil }
        return Self.transcriptRow(from: canvas.items[index])
    }

    var rows: [TranscriptRow] {
        canvas.items.compactMap(Self.transcriptRow(from:))
    }

    private static func extractBlocks(from rows: [TranscriptRow], kind: TranscriptMessage.Kind) -> [MarkdownBlock] {
        switch kind {
        case .assistant:
            return rows.compactMap { row in
                if case .markdownBlock(let block, _) = row.kind { return block }
                return nil
            }
        case .user:
            if let first = rows.first, case .userMessage(let blocks) = first.kind { return blocks }
            return []
        case .thought:
            if let first = rows.first, case .thought(let blocks) = first.kind { return blocks }
            return []
        }
    }

    // MARK: Delegated engine state

    var isEndVisible: Bool { canvas.isEndVisible }
    var isFollowing: Bool { canvas.isFollowing }
    var isAwaitingInitialEnd: Bool { canvas.isAwaitingInitialAlignment }
    var columnWidth: CGFloat { canvas.itemWidth }
    var style: TranscriptStyle {
        get { canvas.context.theme(as: TranscriptStyle.self) ?? TranscriptStyle.current() }
        set { canvas.setTheme(newValue, version: newValue.version) }
    }
    var palette: TranscriptPalette { TranscriptPalette.from(canvas.context) }
    var viewportTop: CGFloat { canvas.viewportTop }
    var lastViewport: DisplayViewport? { canvas.lastViewport }
    var selection: DisplaySelection? { canvas.selection }

    func attach(_ host: any DisplayViewportHost) { canvas.attach(host) }
    func detach(_ host: any DisplayViewportHost) { canvas.detach(host) }
    func viewportDidChange() { canvas.viewportDidChange() }
    func jumpToEnd(animated: Bool) { canvas.jumpToEnd(animated: animated) }
    func noteExpansion() { canvas.noteExpansion() }
    func setPalette(_ palette: TranscriptPalette) {
        canvas.setAppearance(canvas.appearance.with(colors: palette))
    }
    func setSelection(_ newSelection: DisplaySelection?) { canvas.setSelection(newSelection) }
    func selectAll() { canvas.selectAll() }
    func selectCurrentMessage() { canvas.selectCurrentGroup() }
    func selectedText() -> String { canvas.selectedText() }
    func frameDidTick() { canvas.frameDidTick() }

    func setRows(_ newRows: [TranscriptRow], measuredHeights: [String: CGFloat] = [:]) {
        let width = columnWidth
        canvas.setItems(
            newRows.map(Self.canvasItem(for:)),
            measuredSizes: measuredHeights.mapValues { CGSize(width: width, height: $0) })
    }

    func setHeights(_ heights: [String: CGFloat]) {
        let width = columnWidth
        canvas.setSizes(heights.mapValues { CGSize(width: width, height: $0) })
    }

    func replaceRows(
        _ range: Range<Int>, with replacement: [TranscriptRow], heights: [String: CGFloat] = [:],
        prepared: [String: any DisplayPreparedItem] = [:]
    ) {
        let width = columnWidth
        canvas.replaceItems(
            range, with: replacement.map(Self.canvasItem(for:)),
            sizes: heights.mapValues { CGSize(width: width, height: $0) }, prepared: prepared)
    }

    func updateRows(
        _ updates: [(index: Int, row: TranscriptRow)], heights: [String: CGFloat] = [:],
        prepared: [String: any DisplayPreparedItem] = [:]
    ) {
        let width = columnWidth
        canvas.updateItems(
            updates.map { ($0.index, Self.canvasItem(for: $0.row)) },
            sizes: heights.mapValues { CGSize(width: width, height: $0) }, prepared: prepared)
    }

    func cacheParsedMessage(id: String, source: String, blocks: [MarkdownBlock], metrics: [TextMetrics] = []) {
        let old = parsedMessages.updateValue((source, blocks, metrics), forKey: id)
        if let old {
            Task.detached(priority: .utility) { withExtendedLifetime(old) {} }
        }
    }

    // MARK: Chat actions & queries

    func handleTap(itemID: String) -> Bool {
        guard let index = canvas.index(forItemID: itemID),
            let row = row(at: index),
            case .turnHeader(let header) = row.kind, !header.isRunning
        else { return false }
        toggleExpansion(turnID: header.turnID)
        return true
    }

    func expandableTurn(atDocumentPoint point: CGPoint) -> String? {
        guard let hit = canvas.itemID(atDocumentPoint: point),
            let index = canvas.index(forItemID: hit.id),
            let row = row(at: index),
            case .turnHeader(let header) = row.kind, !header.isRunning
        else { return nil }
        return header.turnID
    }

    func replyMarkdown(forTurnID turnID: String) -> String {
        guard let turn = turns.first(where: { $0.id == turnID }) else { return "" }
        return turn.entries
            .filter { $0.kind == .assistantMessage && !$0.text.isEmpty }
            .map(\.text)
            .joined(separator: "\n\n")
    }

    /// The message a Comment on the selection belongs to: one message's id and
    /// role; across messages no id, and a role only when they all share it.
    func selectionCommentTarget() -> (messageID: String?, role: String?) {
        guard let ends = canvas.orderedSelection() else { return (nil, nil) }
        var messageIDs: Set<String> = []
        var roles: Set<TranscriptRole> = []
        for index in ends.start.index...ends.end.index where canvas.selectedRange(inItemAt: index) != nil {
            guard let row = row(at: index) else { continue }
            if let messageID = row.messageID { messageIDs.insert(messageID) }
            if let role = row.role { roles.insert(role) }
        }
        let role = roles.count == 1 ? roles.first?.rawValue : nil
        return (messageIDs.count == 1 ? messageIDs.first : nil, role)
    }

    // MARK: Saved place & measured sizes

    func savedPlace() -> TranscriptSavedPlace? {
        guard let place = canvas.savedPlace() else { return nil }
        return TranscriptSavedPlace(place: place, expandedTurnIDs: expandedTurnIDs)
    }

    func restoreSavedPlace(_ saved: TranscriptSavedPlace) {
        guard canvas.isAwaitingInitialAlignment else { return }
        expandedTurnIDs = saved.expandedTurnIDs
        canvas.restoreSavedPlace(saved.place)
    }

    func snapshotMeasuredHeights() -> DisplayMeasuredSizes? {
        let (volatileItemIDs, volatileGroupIDs) = volatileMeasuredExclusions()
        return canvas.snapshotMeasuredSizes(excludingItemIDs: volatileItemIDs, excludingGroupIDs: volatileGroupIDs)
    }

    private func volatileMeasuredExclusions() -> (itemIDs: Set<String>, groupIDs: Set<String>) {
        let runningTurnIDs = Set(turns.lazy.filter(\.isRunning).map(\.id))
        var volatileItemIDs: Set<String> = []
        var volatileGroupIDs = Set(streams.keys)
        if !runningTurnIDs.isEmpty || !volatileGroupIDs.isEmpty {
            for item in canvas.items {
                let row = Self.transcriptRow(from: item)
                if volatileGroupIDs.contains(item.groupID)
                    || row?.turnID.map({ runningTurnIDs.contains($0) }) == true
                {
                    volatileItemIDs.insert(item.id)
                    volatileGroupIDs.insert(item.groupID)
                }
            }
        }
        return (volatileItemIDs, volatileGroupIDs)
    }

    private func persistOnDetach(savedPlace saved: DisplaySavedPlace?) {
        guard let store, let threadID else { return }
        if canvas.itemWidth > 0, canvas.hasMeasuredSizes {
            let (volatileItemIDs, volatileGroupIDs) = volatileMeasuredExclusions()
            let builder = canvas.measuredSizesBuilder(
                excludingItemIDs: volatileItemIDs, excludingGroupIDs: volatileGroupIDs)
            store.saveTranscriptMeasuredHeights(for: threadID, compute: builder)
        }
        guard !canvas.isAwaitingInitialAlignment else { return }
        let place = saved.map { TranscriptSavedPlace(place: $0, expandedTurnIDs: expandedTurnIDs) }
        store.setSavedTranscriptPlace(place, for: threadID)
    }
}

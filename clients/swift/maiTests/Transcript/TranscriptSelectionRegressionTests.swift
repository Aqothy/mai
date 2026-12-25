@testable import AquaDisplay
@testable import AquaText
import CoreGraphics
import Foundation
import SwiftWords
import Testing

@testable import mai

struct TranscriptSelectionRegressionTests {
    @Test func giantParagraphAndJSONStayOneRowAndCopyMatchesSourceExactly() {
        let prose = Array(repeating: "configuration", count: 2_000).joined(separator: " ")
        let unbrokenToken = String(repeating: "configuration", count: 2_000)
        let jsonPrompt = "[" + String(repeating: #"{"config":"value","n":12345},"#, count: 1_000) + "]"

        for (kind, source) in [
            (TranscriptMessage.Kind.assistant, prose),
            (.assistant, unbrokenToken),
            (.user, jsonPrompt),
        ] {
            let message = TranscriptMessage(kind: kind, turnID: "t", ref: "r")
            let rows = message.rows(from: MarkdownParser.blocks(from: source))
            #expect(rows.count == 1, "expected one row per block with no slicing")

            let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
            controller.setRows(rows)
            controller.selectAll()
            let copied = controller.selectedText()
            #expect(copied == source, "copying must match the source verbatim")

            if let first = controller.canvas.firstTextPosition, let last = controller.canvas.lastTextPosition {
                #expect(controller.canvas.offset(from: first, to: last) == copied.utf16.count)
                let stepped = controller.canvas.position(from: first, offset: copied.utf16.count)
                #expect(stepped == last)
            }
        }
    }

    @Test func selectAllSurvivesPendingParseAndCopiesRenderedMarkdownConsistently() {
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        let msg = TranscriptMessage(kind: .assistant, turnID: "t0", ref: "a0")
        let source = "Hello **there** and `code`!"
        let pending = msg.pendingRow(source: source)
        controller.setRows([pending])
        controller.selectAll()
        #expect(controller.canvas.orderedSelection() != nil)

        let copiedBeforeParse = controller.selectedText()
        #expect(copiedBeforeParse == "Hello there and code!")

        let parsedRows = msg.rows(from: MarkdownParser.blocks(from: source))
        controller.replaceRows(0..<1, with: parsedRows, heights: [:])
        #expect(controller.canvas.orderedSelection() != nil)
        #expect(controller.selectedText() == copiedBeforeParse)
    }

    @Test func iosBoundarySelectionRectsAlwaysEmitStartAndEndHandleTags() {
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        controller.canvas.setViewportWidth(432)
        let rows = [
            TranscriptRow(id: "r0", kind: .markdownBlock(.paragraph([MarkdownInline(text: "First row")]), .single)),
            TranscriptRow(id: "r1", kind: .markdownBlock(.paragraph([MarkdownInline(text: "Second row")]), .single)),
        ]
        controller.setRows(rows)
        var heights: [String: CGFloat] = [:]
        for (index, row) in controller.rows.enumerated() {
            let entry = RowLayoutBuilder.entry(
                rowID: row.id, kind: row.kind, key: controller.canvas.currentKey(forItemAt: index),
                style: controller.style)
            controller.canvas.storePreparedItem(entry)
            heights[row.id] = entry.height
        }
        controller.setHeights(heights)

        let rectsStartBoundary = controller.canvas.columnSelectionRects(
            from: TextPosition(itemID: "r0", offset: 9),
            to: TextPosition(itemID: "r1", offset: 6),
            scrollX: { _ in 0 })
        #expect(rectsStartBoundary.contains { $0.isStart })
        #expect(rectsStartBoundary.contains { $0.isEnd })

        let rectsEndBoundary = controller.canvas.columnSelectionRects(
            from: TextPosition(itemID: "r0", offset: 2),
            to: TextPosition(itemID: "r1", offset: 0),
            scrollX: { _ in 0 })
        #expect(rectsEndBoundary.contains { $0.isStart })
        #expect(rectsEndBoundary.contains { $0.isEnd })
    }

    @Test func positionVerticallyStaysInRightAlignedTableColumnAndReturnsNilAtDocumentEnds() throws {
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        controller.canvas.setViewportWidth(432)
        let table = MarkdownTable(
            alignments: [.leading, .trailing],
            header: [[MarkdownInline(text: "Item")], [MarkdownInline(text: "1234567890")]],
            rows: [
                [[MarkdownInline(text: "Row1")], [MarkdownInline(text: "5")]],
                [[MarkdownInline(text: "Row2")], [MarkdownInline(text: "99999")]],
            ])
        let row = TranscriptRow(id: "t0", kind: .markdownBlock(.table(table), .single))
        controller.setRows([row])
        let entry = RowLayoutBuilder.entry(
            rowID: row.id, kind: row.kind, key: controller.canvas.currentKey(forItemAt: 0), style: controller.style)
        controller.canvas.storePreparedItem(entry)
        controller.setHeights(["t0": entry.height])

        let segments = (entry.content as? any SelectablePreparedItem)?.textSegments ?? []
        let col1Header = TextPosition(itemID: "t0", offset: segments[1].start + 2)
        #expect(controller.canvas.positionVertically(from: col1Header, lineOffset: 0) == col1Header)
        let row1Pos = try #require(controller.canvas.positionVertically(from: col1Header, lineOffset: 1))
        #expect(row1Pos.offset >= segments[3].start && row1Pos.offset <= segments[3].end)
        let row2Pos = try #require(controller.canvas.positionVertically(from: row1Pos, lineOffset: 1))
        #expect(row2Pos.offset >= segments[5].start && row2Pos.offset <= segments[5].end)

        let first = try #require(controller.canvas.firstTextPosition)
        let last = try #require(controller.canvas.lastTextPosition)
        #expect(controller.canvas.positionVertically(from: first, lineOffset: -1) == nil)
        #expect(controller.canvas.positionVertically(from: last, lineOffset: 1) == nil)
    }

    @Test func selectionRectsClipsOffscreenWideBlockAndColumnClampsEndpoint() throws {
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        controller.canvas.setViewportWidth(332)
        let wideCode = String(repeating: "x", count: 160)
        let rows = [
            TranscriptRow(id: "c0", kind: .markdownBlock(.code(language: nil, code: wideCode), .single)),
            TranscriptRow(id: "p1", kind: .markdownBlock(.paragraph([MarkdownInline(text: "Below")]), .single)),
        ]
        controller.setRows(rows)
        var heights: [String: CGFloat] = [:]
        for (index, row) in controller.rows.enumerated() {
            let entry = RowLayoutBuilder.entry(
                rowID: row.id, kind: row.kind, key: controller.canvas.currentKey(forItemAt: index),
                style: controller.style)
            controller.canvas.storePreparedItem(entry)
            heights[row.id] = entry.height
        }
        controller.setHeights(heights)

        let maxRight = controller.canvas.layout.frame(forItemAt: 0).maxX
        let rects = controller.canvas.selectionRects(
            from: TextPosition(itemID: "c0", offset: wideCode.utf16.count),
            to: TextPosition(itemID: "p1", offset: 3),
            scrollX: { _ in 0 })
        #expect(rects.count == 1)
        #expect(rects.allSatisfy { $0.maxX <= maxRight })

        let colRects = controller.canvas.columnSelectionRects(
            from: TextPosition(itemID: "c0", offset: wideCode.utf16.count),
            to: TextPosition(itemID: "p1", offset: 3),
            scrollX: { _ in 0 })
        #expect(colRects.contains { $0.isStart && $0.rect.maxX <= maxRight })
        #expect(colRects.contains { $0.isEnd })
    }

    @Test func crossRowSelectionKeepsRaggedRectsAndOffsetIsExact() throws {
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        controller.canvas.setViewportWidth(352)
        let rows = (0..<80).map { i in
            TranscriptRow(
                id: "p\(i)",
                kind: .markdownBlock(
                    .paragraph([MarkdownInline(text: "Paragraph \(i) with enough words to wrap across lines.")]),
                    .single))
        }
        controller.setRows(rows)
        var heights: [String: CGFloat] = [:]
        for (index, row) in controller.rows.enumerated() {
            let entry = RowLayoutBuilder.entry(
                rowID: row.id, kind: row.kind, key: controller.canvas.currentKey(forItemAt: index),
                style: controller.style)
            controller.canvas.storePreparedItem(entry)
            heights[row.id] = entry.height
        }
        controller.setHeights(heights)
        controller.selectAll()
        let first = try #require(controller.canvas.firstTextPosition)
        let last = try #require(controller.canvas.lastTextPosition)

        let rects = controller.canvas.selectionRects(from: first, to: last, scrollX: { _ in 0 })
        #expect(rects.count >= 80)
        #expect(rects.contains { $0.width < 300 })

        let expectedLen = controller.canvas.text(from: first, to: last).utf16.count
        #expect(controller.canvas.offset(from: first, to: last) == expectedLen)
        #expect(controller.canvas.offset(from: last, to: first) == -expectedLen)
    }

    @Test func selectAllTakesTheTranscriptAndSelectCurrentMessageItsMessage() throws {
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        controller.canvas.setViewportWidth(352)
        let rows = [
            TranscriptRow(
                id: "u1", kind: .userMessage([.paragraph([MarkdownInline(text: "User question")])]),
                messageID: "msg-user", role: .user),
            TranscriptRow(
                id: "a1", kind: .markdownBlock(.paragraph([MarkdownInline(text: "Agent part one")]), .single),
                messageID: "msg-agent", role: .assistant),
            TranscriptRow(
                id: "a2", kind: .markdownBlock(.code(language: "swift", code: "let x = 1"), .single),
                messageID: "msg-agent", role: .assistant),
            TranscriptRow(
                id: "u2", kind: .userMessage([.paragraph([MarkdownInline(text: "Follow up")])]),
                messageID: "msg-user-2", role: .user),
        ]
        controller.setRows(rows)
        controller.setSelection(
            DisplaySelection(
                anchor: TextPosition(itemID: "a1", offset: 0),
                focus: TextPosition(itemID: "a1", offset: 5)))
        controller.canvas.selectCurrentGroup()
        #expect(controller.selectedText() == "Agent part one\n\nlet x = 1")
        controller.selectAll()
        #expect(controller.selectedText() == "User question\n\nAgent part one\n\nlet x = 1\nFollow up")
        controller.setSelection(nil)
        controller.canvas.selectCurrentGroup()
        #expect(controller.selectedText() == "User question\n\nAgent part one\n\nlet x = 1\nFollow up")
    }

    private func laidOut(_ rows: [TranscriptRow], width: CGFloat = 320) -> TranscriptController {
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        controller.canvas.setViewportWidth(width + 32)
        controller.setRows(rows)
        var heights: [String: CGFloat] = [:]
        for (index, row) in controller.rows.enumerated() {
            let entry = RowLayoutBuilder.entry(
                rowID: row.id, kind: row.kind, key: controller.canvas.currentKey(forItemAt: index),
                style: controller.style)
            controller.canvas.storePreparedItem(entry)
            heights[row.id] = entry.height
        }
        controller.setHeights(heights)
        return controller
    }

    private func paragraph(_ id: String, _ text: String) -> TranscriptRow {
        TranscriptRow(id: id, kind: .markdownBlock(.paragraph([MarkdownInline(text: text)]), .single))
    }

    @Test func iosHighlightIsFullWidthBetweenItsEnds() throws {
        let text = "Paragraph with enough words in it to wrap across several lines of the column."
        var rows = (0..<200).map { paragraph("p\($0)", "\($0) " + text) }
        rows.insert(TranscriptRow(id: "actions", kind: .turnActions(turnID: "t", hasReply: true)), at: 100)
        let controller = laidOut(rows)
        let columnX: CGFloat = 16
        let right = columnX + 320
        let start = TextPosition(itemID: "p0", offset: 6)
        let end = TextPosition(itemID: "p199", offset: 12)
        let rects = controller.canvas.columnSelectionRects(from: start, to: end, scrollX: { _ in 0 })
        let startCaret = try #require(controller.canvas.caretRect(for: start))
        let endCaret = try #require(controller.canvas.caretRect(for: end))

        #expect(rects.count == 4, "first line, a band, a band past the buttons, last line: \(rects.map(\.rect))")
        let first = try #require(rects.first)
        #expect(first.isStart && !first.isEnd)
        #expect(first.rect.minX == startCaret.minX && first.rect.maxX == right && first.rect.minY == startCaret.minY)
        let last = try #require(rects.last)
        #expect(last.isEnd && !last.isStart)
        #expect(last.rect.minX == columnX && last.rect.maxX == endCaret.minX && last.rect.minY == endCaret.minY)
        let bands = rects.dropFirst().dropLast().map(\.rect)
        #expect(bands.allSatisfy { $0.minX == columnX && $0.maxX == right })
        #expect(bands.first?.minY == startCaret.maxY && bands.last?.maxY == endCaret.minY)
        let actions = try #require(controller.canvas.index(forItemID: "actions"))
        let actionsFrame = controller.canvas.layout.frame(forItemAt: actions)
        #expect(bands.first?.maxY == actionsFrame.minY)
        #expect(bands.last?.minY == actionsFrame.maxY)

        let inLine = controller.canvas.columnSelectionRects(
            from: TextPosition(itemID: "p5", offset: 2), to: TextPosition(itemID: "p5", offset: 9),
            scrollX: { _ in 0 })
        let a = try #require(controller.canvas.caretRect(for: TextPosition(itemID: "p5", offset: 2)))
        let b = try #require(controller.canvas.caretRect(for: TextPosition(itemID: "p5", offset: 9)))
        #expect(inLine.count == 1 && inLine[0].isStart && inLine[0].isEnd)
        #expect(inLine.first?.rect == CGRect(x: a.minX, y: a.minY, width: b.minX - a.minX, height: a.height))
    }

    @Test func iosHighlightFollowsARightToLeftParagraph() throws {
        let text = "هذه فقرة عربية طويلة بما يكفي لتلتف عبر عدة أسطر في العمود الضيق جدا هنا الآن."
        let controller = laidOut([paragraph("r0", text)], width: 200)
        let columnX: CGFloat = 16
        let start = TextPosition(itemID: "r0", offset: 3)
        let end = TextPosition(itemID: "r0", offset: (text as NSString).length - 3)
        let rects = controller.canvas.columnSelectionRects(from: start, to: end, scrollX: { _ in 0 })
        let startCaret = try #require(controller.canvas.caretRect(for: start))
        let endCaret = try #require(controller.canvas.caretRect(for: end))
        #expect(startCaret.minY < endCaret.minY)
        #expect(rects.first?.rect.minX == columnX && rects.first?.rect.maxX == startCaret.minX)
        #expect(rects.last?.rect.minX == endCaret.minX && rects.last?.rect.maxX == columnX + 200)
    }

    @Test func streamingAppendDoesNotNotifySelectedTextChangeWhenSelectedWordIsUnchanged() async throws {
        let base = Date(timeIntervalSince1970: 1_800_000_000)
        let summary = ThreadFixtures.summary(
            id: "synthetic-benchmark-stream-select", title: "Stream Select", cwd: "/tmp",
            agent: ("a", "A"), status: .running, createdAt: base, updatedAt: base)
        let turn = ThreadFixtures.turn(
            id: "t1", participant: summary.participants[0].id, state: .running,
            startedAt: base, settledAt: nil,
            entries: [
                ThreadFixtures.entry(
                    ref: "a1", kind: .assistantMessage, text: "Alpha beta gamma delta", status: .inProgress)
            ])
        let detail = ThreadFixtures.detail(summary: summary, turns: [turn])
        let store = ThreadStore(previewThreads: [summary], selectedThread: detail)
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        let host = FakeTranscriptHost()
        host.controller = controller
        controller.attach(host)
        controller.canvas.setViewportWidth(532)
        controller.start(store: store, threadID: detail.id)
        for _ in 0..<40 {
            controller.frameDidTick()
            try await Task.sleep(for: .milliseconds(5))
            if controller.rows.contains(where: { $0.id == "t1|a1#0" }),
                let idx = controller.canvas.index(forItemID: "t1|a1#0"),
                controller.canvas.selectableText(ofItemAt: idx)?.contains("delta") == true
            {
                break
            }
        }

        let rowID = "t1|a1#0"
        #expect(controller.canvas.index(forItemID: rowID) != nil)
        // Select the earlier word "beta" (6..<10), not touching the growing tail.
        controller.setSelection(
            DisplaySelection(
                anchor: TextPosition(itemID: rowID, offset: 6),
                focus: TextPosition(itemID: rowID, offset: 10)))
        #expect(controller.selectedText() == "beta")

        let delta1 = ThreadEvent(
            delivery: nil, entry: nil, kind: MaidThreadEventKind.text.rawValue,
            participant: nil, plan: nil, request: nil, resolved: nil,
            seq: detail.seq + 1, summary: nil,
            text: TextAppend(entry: "a1", stream: "", text: " epsilon zeta eta", turn: "t1"),
            thread: detail.id, turn: nil)
        store.applySyntheticBenchmarkEvent(delta1)
        for _ in 0..<40 {
            controller.frameDidTick()
            try await Task.sleep(for: .milliseconds(5))
            if let idx = controller.canvas.index(forItemID: rowID),
                controller.canvas.selectableText(ofItemAt: idx)?.contains("eta") == true
            {
                break
            }
        }
        #expect(controller.selectedText() == "beta")
        #expect(host.selectedTextWillChangeCount == 0)
        #expect(host.selectedTextDidChangeCount == 0)

        // Now select through the growing end of the streaming reply: as in a text view or browser, the
        // text streamed after it stays unselected and the host hears nothing.
        let idx = try #require(controller.canvas.index(forItemID: rowID))
        let endLen = try #require(controller.canvas.selectableLength(ofItemAt: idx))
        controller.setSelection(
            DisplaySelection(
                anchor: TextPosition(itemID: rowID, offset: 6),
                focus: TextPosition(itemID: rowID, offset: endLen)))
        let selectedToEnd = controller.selectedText()
        let delta2 = ThreadEvent(
            delivery: nil, entry: nil, kind: MaidThreadEventKind.text.rawValue,
            participant: nil, plan: nil, request: nil, resolved: nil,
            seq: detail.seq + 2, summary: nil,
            text: TextAppend(entry: "a1", stream: "", text: " theta", turn: "t1"),
            thread: detail.id, turn: nil)
        store.applySyntheticBenchmarkEvent(delta2)
        for _ in 0..<40 {
            controller.frameDidTick()
            try await Task.sleep(for: .milliseconds(5))
            if let idx = controller.canvas.index(forItemID: rowID),
                controller.canvas.selectableText(ofItemAt: idx)?.contains("theta") == true
            {
                break
            }
        }
        #expect(controller.canvas.selectableText(ofItemAt: idx)?.contains("theta") == true)
        #expect(controller.selectedText() == selectedToEnd)
        #expect(host.selectedTextWillChangeCount == 0)
        #expect(host.selectedTextDidChangeCount == 0)
    }
}

import AquaDisplay
import AquaText
import CoreGraphics
import Foundation
import Testing

@testable import mai

@MainActor
struct TranscriptSelectionTests {
    private let style = TranscriptStyle.current()

    private let table = MarkdownTable(
        alignments: [.leading, .leading],
        header: [[MarkdownInline(text: "Name")], [MarkdownInline(text: "Value")]],
        rows: [[[MarkdownInline(text: "a")], [MarkdownInline(text: "1")]]])

    private func blocks() -> [MarkdownBlock] {
        [
            .paragraph([MarkdownInline(text: "First paragraph.")]),
            .code(language: "swift", code: "let x = 1\nprint(x)"),
            .table(table),
        ]
    }

    private func rows() -> [TranscriptRow] {
        var rows = [
            TranscriptRow(
                id: "user|t|u", sourceID: "t|u",
                kind: .userMessage([.paragraph([MarkdownInline(text: "Hello there")])]), messageID: "t|u",
                role: .user)
        ]
        let blocks = blocks()
        for index in blocks.indices {
            rows.append(
                TranscriptRow(
                    id: "t|a#\(index)", sourceID: "t|a", kind: .markdownBlock(blocks[index], .of(index, in: blocks)),
                    messageID: "t|a", role: .assistant))
        }
        rows.append(TranscriptRow(id: "actions|t", kind: .turnActions(turnID: "t", hasReply: false)))
        return rows
    }

    private func make() -> TranscriptController {
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        let rows = rows()
        controller.setRows(rows, measuredHeights: Dictionary(uniqueKeysWithValues: rows.map { ($0.id, 40) }))
        return controller
    }

    @Test func aSelectionAcrossBlocksCopiesCodeVerbatimAndTablesTabSeparated() {
        let controller = make()
        controller.setSelection(
            DisplaySelection(
                anchor: TextPosition(itemID: "t|a#0", offset: 6), focus: TextPosition(itemID: "t|a#2", offset: 10)))
        #expect(controller.selectedText() == "paragraph.\nlet x = 1\nprint(x)\nName\tValue")
        #expect(controller.canvas.selectedRange(inItemAt: 1) == 6..<16)
        #expect(controller.canvas.selectedRange(inItemAt: 2) == 0..<18)
        #expect(controller.canvas.selectedRange(inItemAt: 3) == 0..<10)
        #expect(controller.canvas.selectedRange(inItemAt: 4) == nil)
    }

    @Test func aBackwardSelectionReadsTheSame() {
        let controller = make()
        controller.setSelection(
            DisplaySelection(
                anchor: TextPosition(itemID: "t|a#2", offset: 10), focus: TextPosition(itemID: "t|a#0", offset: 6)))
        #expect(controller.selectedText() == "paragraph.\nlet x = 1\nprint(x)\nName\tValue")
    }

    @Test func selectAllSpansEverySelectableRowAndSkipsChrome() {
        let controller = make()
        controller.selectAll()
        #expect(controller.selectedText().hasPrefix("Hello there\nFirst paragraph."))
        #expect(controller.selectedText().hasSuffix("Name\tValue\na\t1"))
    }

    @Test func commentTargetsOneMessageOrNoneAcrossMessages() {
        let controller = make()
        controller.setSelection(
            DisplaySelection(
                anchor: TextPosition(itemID: "t|a#0", offset: 0), focus: TextPosition(itemID: "t|a#1", offset: 3)))
        #expect(controller.selectionCommentTarget().messageID == "t|a")
        #expect(controller.selectionCommentTarget().role == "assistant")

        controller.setSelection(
            DisplaySelection(
                anchor: TextPosition(itemID: "user|t|u", offset: 0), focus: TextPosition(itemID: "t|a#0", offset: 3)))
        #expect(controller.selectionCommentTarget().messageID == nil)
        #expect(controller.selectionCommentTarget().role == nil)
    }

    @Test func wordsAndParagraphsSelectWithinARow() {
        let controller = make()
        let word = controller.canvas.wordRange(around: TextPosition(itemID: "t|a#0", offset: 8))
        #expect(word?.anchor.offset == 6)
        #expect(word?.focus.offset == 15)
        let line = controller.canvas.paragraphRange(around: TextPosition(itemID: "t|a#1", offset: 2))
        #expect(line?.anchor.offset == 0)
        #expect(line?.focus.offset == 9)
    }

    @Test func aWordRangeNeverCutsAGraphemeCluster() {
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        let text = ".✌︎かな()n\u{0308}\u{0308}a🇦🇧🇨fi\u{00AD}.✌︎ 👍ສະ"
        let row = TranscriptRow(id: "p", kind: .markdownBlock(.paragraph([MarkdownInline(text: text)]), .single))
        controller.setRows([row], measuredHeights: ["p": 40])
        let ns = text as NSString
        for offset in 0..<ns.length where ns.rangeOfComposedCharacterSequence(at: offset).location == offset {
            guard let word = controller.canvas.wordRange(around: TextPosition(itemID: "p", offset: offset)) else { continue }
            for edge in [word.anchor.offset, word.focus.offset] where edge < ns.length {
                #expect(
                    ns.rangeOfComposedCharacterSequence(at: edge).location == edge,
                    "word around \(offset) is \(word.anchor.offset)..<\(word.focus.offset): \(edge) cuts a cluster")
            }
        }
    }

    @Test func lineTerminatorsEndClustersAndClampLineEndClicks() {
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        for sample in ["abc\n\u{0301}def", "abc\u{2028}\u{0301}def"] {
            let row = TranscriptRow(id: "p", kind: .markdownBlock(.paragraph([MarkdownInline(text: sample)]), .single))
            controller.setRows([row], measuredHeights: ["p": 60])
            let atMark = TextPosition(itemID: "p", offset: 4)
            let charRange = controller.canvas.characterRange(around: atMark)
            #expect(charRange?.anchor.offset == 4 && charRange?.focus.offset == 5, "\(sample): char \(String(describing: charRange))")
            let wordRange = controller.canvas.wordRange(around: atMark)
            #expect((wordRange?.anchor.offset ?? 0) >= 4, "\(sample): word \(String(describing: wordRange)) crossed break")
        }
        let laid = RowLayoutBuilder.prose([.paragraph([MarkdownInline(text: "abc\u{2028}def")])], width: 400, style: style)
        #expect(laid.lines.count == 2)
        #expect(laid.lines[0].endsWithNewline)
        #expect(laid.offset(closestTo: CGPoint(x: 390, y: laid.lines[0].top + 1)) == 3)
    }

    @Test func textWithoutALayoutMatchesTheLayoutsText() {
        for row in rows() where row.kind.isSelectable {
            let prepared = RowLayoutBuilder.prepare(row.kind, width: 500, style: style)
            #expect(RowSelectableText.string(for: row.kind, style: style) == prepared.selectableString)
            #expect(prepared.selectableString.utf16.count == prepared.selectableLength)
        }
    }

    @Test func pointsMapToOffsetsAndBackToRects() {
        let text = RowLayoutBuilder.prose(
            [.paragraph([MarkdownInline(text: "Alpha beta")]), .paragraph([MarkdownInline(text: "Gamma")])],
            width: 400, style: style)
        let first = text.lines[0]
        let second = text.lines[1]
        #expect(first.endsWithNewline)
        #expect(text.offset(closestTo: CGPoint(x: 390, y: first.top + 1)) == 10)
        #expect(text.offset(closestTo: CGPoint(x: -5, y: second.top + 1)) == 11)
        #expect(text.offset(closestTo: CGPoint(x: 0, y: -20)) == 0)
        #expect(text.offset(closestTo: CGPoint(x: 0, y: text.size.height + 20)) == text.length)
        let rects = text.selectionRects(for: 6..<13)
        #expect(rects.count == 2)
        #expect(abs(rects[0].minX - text.caretOffsets(forLineAt: 0)[6]) < 0.01)
        #expect(abs(rects[1].maxX - text.caretOffsets(forLineAt: 1)[2]) < 0.01)
    }

    @Test func tableCellsHitTestWithinTheirBoxes() {
        let prepared = RowLayoutBuilder.prepare(
            .markdownBlock(.table(table), .init(isFirst: true, isLast: true)), width: 500, style: style)
        guard case .table(let tableLayout, let frame) = prepared.content else {
            Issue.record("not a table")
            return
        }
        let cell = tableLayout.cells[3]
        let point = CGPoint(
            x: frame.minX + cell.box.midX, y: frame.minY + tableLayout.toolbarHeight + cell.box.midY)
        let offset = prepared.textOffset(closestTo: point)
        #expect(offset == 13 || offset == 14)
    }

    @Test func offscreenSelectionEndpointsNeverTagMiddleRowsAsHandles() {
        let controller = make()
        controller.canvas.columnWidth = 500
        let middle = controller.rows[1]
        controller.canvas.storePreparedItem(
            RowLayoutBuilder.entry(
                rowID: middle.id, kind: middle.kind, key: controller.canvas.currentKey(forItemAt: 1),
                style: controller.style))
        let tagged = controller.canvas.columnSelectionRects(
            from: TextPosition(itemID: "user|t|u", offset: 0),
            to: TextPosition(itemID: "t|a#1", offset: 5),
            columnX: 0, scrollX: { _ in 0 })
        #expect(!tagged.isEmpty)
        #expect(tagged.allSatisfy { !$0.isStart && !$0.isEnd })

        let firstRow = controller.rows[0]
        controller.canvas.storePreparedItem(
            RowLayoutBuilder.entry(
                rowID: firstRow.id, kind: firstRow.kind, key: controller.canvas.currentKey(forItemAt: 0),
                style: controller.style))
        let withStart = controller.canvas.columnSelectionRects(
            from: TextPosition(itemID: "user|t|u", offset: 0),
            to: TextPosition(itemID: "t|a#1", offset: 5),
            columnX: 0, scrollX: { _ in 0 })
        #expect(withStart.first?.isStart == true)
        #expect(withStart.dropFirst().allSatisfy { !$0.isStart })
        #expect(withStart.allSatisfy { !$0.isEnd })
    }

    @Test func positionSnapsClustersMovesVerticallyAndClampsTokenBounds() throws {
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        controller.canvas.columnWidth = 400
        let rows = [
            TranscriptRow(
                id: "r0", sourceID: "m",
                kind: .markdownBlock(.paragraph([MarkdownInline(text: "👍n\u{0308}a\nSecond line")]), .single)),
            TranscriptRow(
                id: "r1", sourceID: "m",
                kind: .markdownBlock(.table(table), .single)),
        ]
        controller.setRows(rows, measuredHeights: ["r0": 60, "r1": 100])
        for (index, row) in controller.rows.enumerated() {
            controller.canvas.storePreparedItem(
                RowLayoutBuilder.entry(
                    rowID: row.id, kind: row.kind, key: controller.canvas.currentKey(forItemAt: index),
                    style: controller.style))
        }
        let afterEmoji = try #require(controller.canvas.position(from: TextPosition(itemID: "r0", offset: 0), offset: 1))
        #expect(afterEmoji == TextPosition(itemID: "r0", offset: 2))
        let backEmoji = try #require(controller.canvas.position(from: afterEmoji, offset: -1))
        #expect(backEmoji == TextPosition(itemID: "r0", offset: 0))
        let afterCombined = try #require(controller.canvas.position(from: afterEmoji, offset: 1))
        #expect(afterCombined == TextPosition(itemID: "r0", offset: 4))

        let rows3 = [
            TranscriptRow(
                id: "m3", sourceID: "m",
                kind: .markdownBlock(.paragraph([MarkdownInline(text: "First\nSecond\nThird")]), .single))
        ]
        controller.setRows(rows3, measuredHeights: ["m3": 90])
        controller.canvas.storePreparedItem(
            RowLayoutBuilder.entry(
                rowID: "m3", kind: controller.rows[0].kind, key: controller.canvas.currentKey(forItemAt: 0),
                style: controller.style))
        let line1Start = try #require(
            controller.canvas.positionVertically(from: TextPosition(itemID: "m3", offset: 0), lineOffset: 1, columnX: 0))
        #expect(line1Start == TextPosition(itemID: "m3", offset: 6))
        let line2Start = try #require(
            controller.canvas.positionVertically(from: line1Start, lineOffset: 1, columnX: 0))
        #expect(line2Start == TextPosition(itemID: "m3", offset: 13))
        let backToLine0 = try #require(
            controller.canvas.positionVertically(from: line1Start, lineOffset: -1, columnX: 0))
        #expect(backToLine0 == TextPosition(itemID: "m3", offset: 0))

        #expect(controller.canvas.strictTextPosition(atDocumentPoint: CGPoint(x: 350, y: 10), columnX: 0) == nil)

        controller.setRows(rows, measuredHeights: ["r0": 60, "r1": 100])
        for (index, row) in controller.rows.enumerated() {
            controller.canvas.storePreparedItem(
                RowLayoutBuilder.entry(
                    rowID: row.id, kind: row.kind, key: controller.canvas.currentKey(forItemAt: index),
                    style: controller.style))
        }
        let cellBounds = try #require(controller.canvas.tokenBoundaryRange(for: TextPosition(itemID: "r1", offset: 2)))
        #expect(cellBounds == 0..<4)
    }
}

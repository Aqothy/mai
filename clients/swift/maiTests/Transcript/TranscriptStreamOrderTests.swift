import AquaDisplay
import AquaText
import CoreGraphics
import CoreText
import Foundation
import Testing

@testable import mai

@MainActor
struct TranscriptStreamOrderTests {
    private let style = TranscriptStyle.current()

    @Test func rowsPaintOnlyTheirVisibleSubregion() {
        let key = LayoutKey(contentVersion: 0, width: 300, themeVersion: style.version)
        let actions = RowLayoutBuilder.entry(
            rowID: "a", kind: .turnActions(turnID: "t", hasReply: true), key: key, style: style)
        #expect(actions.content.paintedBounds(in: CGSize(width: 300, height: actions.height)).isEmpty)

        let wide = String(repeating: "x", count: 200)
        let code = TranscriptRowKind.markdownBlock(
            .code(language: "go", code: Array(repeating: wide, count: 60).joined(separator: "\n")),
            .init(isFirst: true, isLast: true))
        let codeEntry = RowLayoutBuilder.entry(rowID: "c", kind: code, key: key, style: style)
        #expect((codeEntry.content as? TranscriptPreparedRow)?.scrollableRegion != nil)
        #expect(codeEntry.height > DisplayRasterizer.tileSize.height)
        let bounds = codeEntry.content.paintedBounds(in: CGSize(width: 300, height: codeEntry.height))
        #expect(bounds.maxY <= DisplayRasterizer.tileSize.height)
    }

    @Test func aTextSizeChangeMidStreamLaysTheReplyOutAgain() async {
        let worker = TranscriptStreamWorker()
        let bigger = TranscriptStyle(version: style.version + 1) { role in
            CTFontCreateCopyWithAttributes(style.font(role).font, CTFontGetSize(style.font(role).font) + 4, nil, nil)
        }
        func update(_ style: TranscriptStyle) -> TranscriptStreamWorker.Update {
            .init(
                messageID: "m", text: "One\n\nTwo\n\nThr", isFinished: false, width: 400, style: style, codeColors: [:],
                isDark: nil)
        }
        _ = await worker.run(update(style))
        let result = await worker.run(update(bigger))
        #expect(result.rows.count == 3)
        #expect(result.styleVersion == bigger.version)
    }

    @Test func applyStreamRowsSplicesOnlyChangedTailAndCachesPreparedEntries() async {
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        let host = FakeTranscriptHost()
        host.size = CGSize(width: 732, height: 600)
        host.controller = controller
        controller.attach(host)
        let width = controller.canvas.itemWidth
        let worker = TranscriptStreamWorker()
        let message = TranscriptMessage(kind: .assistant, turnID: "t", ref: "a")

        let first = await worker.run(
            .init(
                messageID: message.id, text: "Alpha\n\nBeta\n\nGamma", isFinished: false, width: width, style: style,
                codeColors: [:], isDark: true))
        let initialRows = message.rows(from: first.blocks, metrics: first.metrics)
        controller.replaceRows(0..<0, with: initialRows)
        var shownCount = initialRows.count
        #expect(controller.canvas.items.count == 3)

        // Select inside the last paragraph before appending a fourth paragraph.
        let gammaID = message.parsedRowID(at: 2)
        controller.canvas.setSelection(
            DisplaySelection(
                anchor: TextPosition(itemID: gammaID, offset: 0),
                focus: TextPosition(itemID: gammaID, offset: 5)))

        let second = await worker.run(
            .init(
                messageID: message.id, text: "Alpha\n\nBeta\n\nGamma\n\nDelta", isFinished: false, width: width,
                style: style, codeColors: [:], isDark: true))
        controller.canvas.updating {
            shownCount = controller.applyStreamRows(second, previousShownRowCount: shownCount)
        }
        #expect(shownCount == 4)
        #expect(controller.canvas.items.count == 4)
        // Leading unchanged paragraphs keep contentVersion == 0; tail rows carry cached prepared entries.
        #expect(controller.canvas.currentKey(forItemAt: 0).contentVersion == 0)
        #expect(controller.canvas.currentKey(forItemAt: 1).contentVersion == 0)
        #expect(controller.canvas.preparedEntry(forItemID: gammaID)?.key == controller.canvas.currentKey(forItemAt: 2))
        let deltaID = message.parsedRowID(at: 3)
        #expect(controller.canvas.preparedEntry(forItemID: deltaID)?.key == controller.canvas.currentKey(forItemAt: 3))
        #expect(controller.selectedText() == "Gamma")

        // Updating in place (same row count) stamps post-update key and keeps selection.
        let third = await worker.run(
            .init(
                messageID: message.id, text: "Alpha\n\nBeta\n\nGamma\n\nDelta extended", isFinished: false,
                width: width, style: style, codeColors: [:], isDark: true))
        controller.canvas.updating {
            shownCount = controller.applyStreamRows(third, previousShownRowCount: shownCount)
        }
        #expect(shownCount == 4)
        #expect(controller.canvas.currentKey(forItemAt: 3).contentVersion == 1)
        #expect(controller.canvas.preparedEntry(forItemID: deltaID)?.key == controller.canvas.currentKey(forItemAt: 3))
        #expect(controller.selectedText() == "Gamma")
    }
}

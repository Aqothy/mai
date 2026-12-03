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
}

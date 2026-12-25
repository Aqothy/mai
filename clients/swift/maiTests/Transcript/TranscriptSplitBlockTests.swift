@testable import AquaDisplay
@testable import AquaText
import CoreGraphics
import Foundation
import SwiftWords
import Testing

#if os(macOS)
    import AppKit
#endif

@testable import mai

/// A wide code block keeps its sideways scroll offset across remounts, as a
/// browser keeps an element's `scrollLeft`, without leaking into pooled
/// scrollers reused for other blocks.
nonisolated struct TranscriptSplitBlockTests {
    #if os(macOS)
        @MainActor @Test func wideCodeBlockKeepsSidewaysOffsetAcrossRemounts() {
            let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
            let scroll = NSScrollView(frame: NSRect(x: 0, y: 0, width: 500, height: 600))
            scroll.automaticallyAdjustsContentInsets = false
            let document = DisplayDocumentView(controller: controller.canvas)
            scroll.documentView = document
            let window = NSWindow(contentRect: scroll.frame, styleMask: [.borderless], backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            window.contentView = scroll
            defer {
                window.contentView = nil
                window.close()
            }
            let code = (0..<12).map { "line \($0) " + String(repeating: "x", count: 10_000) }.joined(separator: "\n")
            let row = TranscriptRow(
                id: "m#0", sourceID: "m", kind: .markdownBlock(.code(language: nil, code: code), .single),
                messageID: "m", role: .assistant, turnID: "t")
            let spacer = TranscriptRow(id: "spacer", kind: .notice(title: "spacer", text: nil))
            let narrow = TranscriptRow(
                id: "narrow#0",
                kind: .markdownBlock(.code(language: nil, code: String(repeating: "x", count: 120)), .single))
            controller.setRows([row, spacer, narrow], measuredHeights: ["spacer": 4_000])
            let entry = RowLayoutBuilder.entry(
                rowID: row.id, kind: row.kind, key: controller.canvas.currentKey(forItemAt: 0), style: controller.style)
            let narrowEntry = RowLayoutBuilder.entry(
                rowID: narrow.id, kind: narrow.kind, key: controller.canvas.currentKey(forItemAt: 2),
                style: controller.style)
            controller.canvas.storePreparedItem(entry)
            controller.canvas.storePreparedItem(narrowEntry)
            controller.setHeights([row.id: entry.height, "spacer": 4_000, narrow.id: narrowEntry.height])
            controller.canvas.alignInitialIfPossible()
            scroll.contentView.scroll(to: .zero)
            scroll.reflectScrolledClipView(scroll.contentView)
            document.needsLayout = true
            document.layoutSubtreeIfNeeded()

            guard let scroller = document.scrollableRegionViews[row.id] else {
                Issue.record("expected wide block scroller")
                return
            }
            #expect(scroller.hasHorizontalScroller)

            scroller.contentView.scroll(to: NSPoint(x: 700, y: 0))
            scroller.reflectScrolledClipView(scroller.contentView)
            #expect(controller.canvas.scrollableRegionOffsets[row.id] == 700)

            // Scroll far away so row unmounts into pool and narrow mounts using pooled scroller.
            let bottom = max(0, document.frame.height - scroll.contentSize.height)
            scroll.contentView.scroll(to: NSPoint(x: 0, y: bottom))
            scroll.reflectScrolledClipView(scroll.contentView)
            document.needsLayout = true
            document.layoutSubtreeIfNeeded()
            #expect(document.scrollableRegionViews[row.id] == nil)
            #expect(controller.canvas.scrollableRegionOffsets[narrow.id] == nil)
            #expect((document.scrollableRegionViews[narrow.id]?.contentView.bounds.origin.x ?? 0) == 0)

            // Scroll back to top: row remounts with its saved sideways offset intact.
            scroll.contentView.scroll(to: .zero)
            scroll.reflectScrolledClipView(scroll.contentView)
            document.needsLayout = true
            document.layoutSubtreeIfNeeded()
            #expect(document.scrollableRegionViews[row.id]?.contentView.bounds.origin.x == 700)
        }
    #endif
}

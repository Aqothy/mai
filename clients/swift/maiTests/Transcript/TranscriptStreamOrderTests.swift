import AquaCanvas
import CoreGraphics
import CoreText
import Foundation
import ObjectiveC
import QuartzCore
import Synchronization
import Testing

#if os(macOS)
    import AppKit
#endif

@testable import mai

/// Bitmaps land in order: a band takes any bitmap newer than the one it
/// shows, and a streamed block shows its new text in the same placement as
/// its new size.
@MainActor
struct TranscriptStreamOrderTests {
    private let style = TextStyle.current()

    private func paragraph(_ text: String, version: Int) -> PreparedEntry {
        let kind = TranscriptRowKind.markdownBlock(
            .paragraph([MarkdownInline(text: text)]), .init(isFirst: true, isLast: true))
        return RowLayoutBuilder.entry(
            rowID: "row", kind: kind,
            key: LayoutKey(contentVersion: version, width: 400, styleVersion: style.version), style: style)
    }

    private func mounted(_ entry: PreparedEntry, palette: TextPalette) -> CanvasItemLayer {
        let layer = CanvasItemLayer()
        layer.frame = CGRect(x: 0, y: 0, width: entry.key.width, height: entry.height)
        layer.show(itemID: "row", entry: entry, palette: palette, drawsScrollableRegion: true, scale: 2)
        layer.drawBands(in: layer.bounds, visible: layer.bounds)
        return layer
    }

    @Test func aStreamedBlockShowsItsNewTextWithItsNewSize() {
        let palette = TextPalette.resolveForTests
        let before = paragraph("The first words", version: 0)
        let after = paragraph(String(repeating: "the first words and many more after them ", count: 8), version: 1)
        let layer = mounted(before, palette: palette)
        let drawn = DrawnBands.draw(
            after, after: before, palette: palette, scale: 2, colorSpace: CGColorSpace(name: CGColorSpace.sRGB)!)
        #expect(!drawn.bands.isEmpty)
        layer.frame.size.height = after.height
        layer.show(itemID: "row", entry: after, palette: palette, drawsScrollableRegion: true, scale: 2, drawn: drawn)
        let bands = layer.sublayers?.compactMap { $0 as? CanvasBandLayer } ?? []
        #expect(!bands.isEmpty)
        #expect(bands.allSatisfy { $0.isCurrent && $0.contents != nil })
        let expectedBounds = after.content.paintedBounds(
            drawsScrollableRegion: true, itemWidth: 400, itemHeight: after.height)
        #expect(bands.map(\.frame) == CanvasItemLayer.bandFrames(in: expectedBounds))
    }

    @Test func bandsDrawnWithAnotherPaletteAreNotShown() {
        let before = paragraph("The first words", version: 0)
        let after = paragraph("The first words and more", version: 1)
        let layer = mounted(before, palette: TextPalette.resolveForTests)
        let drawn = DrawnBands.draw(
            after, after: before, palette: TextPalette.resolveForTests, scale: 2,
            colorSpace: CGColorSpace(name: CGColorSpace.sRGB)!)
        layer.show(
            itemID: "row", entry: after, palette: TextPalette.resolveForTests, drawsScrollableRegion: true, scale: 2,
            drawn: drawn)
        let bands = layer.sublayers?.compactMap { $0 as? CanvasBandLayer } ?? []
        #expect(bands.contains { !$0.isCurrent })
    }

    @Test func aBandTakesAnyBitmapNewerThanItShowsButNotOlder() {
        let band = CanvasBandLayer()
        band.invalidate()
        let first = band.generation
        band.invalidate()
        band.invalidate()
        let current = band.generation
        #expect(band.wants(first))
        band.show(nil, generation: first + 1)
        #expect(!band.wants(first))
        #expect(band.wants(current))
        #expect(!band.isCurrent)
    }

    @Test func aReleasedBandTakesNoBitmapMadeBeforeTheRelease() {
        let band = CanvasBandLayer()
        band.invalidate()
        let before = band.generation
        band.release()
        #expect(!band.wants(before))
        band.invalidate()
        #expect(band.wants(band.generation))
    }

    private final class FreedThread: Sendable {
        let onMain = Mutex<Bool?>(nil)
    }

    private final class FreedMarker: Sendable {
        let thread: FreedThread

        init(_ thread: FreedThread) {
            self.thread = thread
        }

        deinit {
            thread.onMain.withLock { $0 = Thread.isMainThread }
        }
    }

    private static let freedMarkerKey = malloc(1)!

    @Test(arguments: [false, true]) func aBandFreesItsOldBitmapOffTheMainThread(replacing: Bool) async throws {
        let raster = BandRaster(
            content: EmptyPreparedItem(), palette: TextPalette.resolveForTests, drawsScrollableRegion: true,
            rect: CGRect(x: 0, y: 0, width: 64, height: 64), scale: 2, colorSpace: CanvasItemLayer.colorSpace)
        let band = CanvasBandLayer()
        let freed = FreedThread()
        do {
            let bitmap = try #require(BandRasterizer.bitmap(raster))
            objc_setAssociatedObject(bitmap.surface, Self.freedMarkerKey, FreedMarker(freed), .OBJC_ASSOCIATION_RETAIN)
            band.show(bitmap, generation: band.generation)
        }
        if replacing {
            band.show(BandRasterizer.bitmap(raster), generation: band.generation)
        } else {
            band.release()
        }
        for _ in 0..<200 where freed.onMain.withLock({ $0 }) == nil {
            try await Task.sleep(for: .milliseconds(5))
        }
        #expect(freed.onMain.withLock { $0 } == false)
    }

    @Test func rowsHoldBitmapsOnlyForWhatTheyPaint() {
        let palette = TextPalette.resolveForTests
        let key = LayoutKey(contentVersion: 0, width: 300, styleVersion: style.version)
        let actions = RowLayoutBuilder.entry(
            rowID: "a", kind: .turnActions(turnID: "t", hasReply: true), key: key, style: style)
        let actionsLayer = mounted(actions, palette: palette)
        let actionBands = actionsLayer.sublayers?.compactMap { $0 as? CanvasBandLayer } ?? []
        #expect(actionBands.isEmpty)

        let wide = String(repeating: "x", count: 200)
        let code = TranscriptRowKind.markdownBlock(
            .code(language: "go", code: Array(repeating: wide, count: 60).joined(separator: "\n")),
            .init(isFirst: true, isLast: true))
        let codeEntry = RowLayoutBuilder.entry(rowID: "c", kind: code, key: key, style: style)
        #expect((codeEntry.content as? TranscriptPreparedRow)?.scrollableRegion != nil)
        #expect(codeEntry.height > CanvasItemLayer.bandHeight)
        let codeLayer = CanvasItemLayer()
        codeLayer.frame = CGRect(x: 0, y: 0, width: 300, height: codeEntry.height)
        codeLayer.show(itemID: "c", entry: codeEntry, palette: palette, drawsScrollableRegion: false, scale: 2)
        codeLayer.drawBands(in: codeLayer.bounds, visible: codeLayer.bounds)
        let codeBands = codeLayer.sublayers?.compactMap { $0 as? CanvasBandLayer } ?? []
        #expect(codeBands.count == 1)
        #expect(codeBands.allSatisfy { $0.frame.maxY <= CanvasItemLayer.bandHeight })
    }

    @Test func aRowDrawsInItsWindowsColorSpace() {
        let palette = TextPalette.resolveForTests
        let before = paragraph("Colors", version: 0)
        let layer = mounted(before, palette: palette)
        let displayP3 = CGColorSpace(name: CGColorSpace.displayP3)!
        layer.show(
            itemID: "row", entry: before, palette: palette, drawsScrollableRegion: true, scale: 2,
            colorSpace: displayP3)
        let bands = layer.sublayers?.compactMap { $0 as? CanvasBandLayer } ?? []
        #expect(!bands.isEmpty)
        #expect(bands.allSatisfy { !$0.isCurrent })

        let after = paragraph("Colors and more", version: 1)
        let drawn = DrawnBands.draw(
            after, after: before, palette: palette, scale: 2, colorSpace: CGColorSpace(name: CGColorSpace.sRGB)!)
        layer.show(
            itemID: "row", entry: after, palette: palette, drawsScrollableRegion: true, scale: 2, colorSpace: displayP3,
            drawn: drawn)
        #expect(bands.allSatisfy { $0.contents == nil || !$0.isCurrent })
    }

    #if os(macOS)
        @Test func increasedContrastRedrawsAMountedRow() {
            let normal = TextPalette.resolve(for: NSAppearance(named: .aqua)!)
            let contrast = TextPalette.resolve(for: NSAppearance(named: .accessibilityHighContrastAqua)!)
            #expect(normal.isDark == contrast.isDark)
            let layout = paragraph("Contrast", version: 0)
            let layer = mounted(layout, palette: normal)
            layer.show(itemID: "row", entry: layout, palette: contrast, drawsScrollableRegion: true, scale: 2)
            let bands = layer.sublayers?.compactMap { $0 as? CanvasBandLayer } ?? []
            #expect(!bands.isEmpty)
            #expect(bands.allSatisfy { !$0.isCurrent })
        }
    #endif

    @Test func wideCodePreDrawsItsChangedBodyBands() {
        let palette = TextPalette.resolveForTests
        let longLine = String(repeating: "x", count: 200)
        let kind1 = TranscriptRowKind.markdownBlock(
            .code(language: "go", code: longLine), .init(isFirst: true, isLast: true))
        let kind2 = TranscriptRowKind.markdownBlock(
            .code(language: "go", code: longLine + "\n" + longLine), .init(isFirst: true, isLast: true))
        let key1 = LayoutKey(contentVersion: 0, width: 300, styleVersion: style.version)
        let key2 = LayoutKey(contentVersion: 1, width: 300, styleVersion: style.version)
        let l1 = RowLayoutBuilder.entry(rowID: "c", kind: kind1, key: key1, style: style)
        let l2 = RowLayoutBuilder.entry(rowID: "c", kind: kind2, key: key2, style: style)
        #expect((l2.content as? TranscriptPreparedRow)?.scrollableRegion != nil)
        let drawn = DrawnBands.draw(
            l2, after: l1, palette: palette, scale: 2, colorSpace: CGColorSpace(name: CGColorSpace.sRGB)!)
        #expect(!drawn.regionBands.isEmpty)
    }

    @Test func aTextSizeChangeMidStreamLaysTheReplyOutAgain() async {
        let worker = TranscriptStreamWorker()
        let bigger = TextStyle(version: style.version + 1) { role in
            CTFontCreateCopyWithAttributes(style.font(role).font, CTFontGetSize(style.font(role).font) + 4, nil, nil)
        }
        func update(_ style: TextStyle) -> TranscriptStreamWorker.Update {
            .init(
                messageID: "m", text: "One\n\nTwo\n\nThr", isFinished: false, width: 400, style: style, codeColors: [:],
                isDark: nil, drawing: nil)
        }
        _ = await worker.run(update(style))
        let result = await worker.run(update(bigger))
        #expect(result.rows.count == 3)
        #expect(result.styleVersion == bigger.version)
    }

    private final class MountRecorder: CanvasItemMounterDelegate {
        var wideOrigins: [String: CGPoint] = [:]
        var accessoryOrigins: [String: CGPoint] = [:]
        func showScrollableRegion(
            itemID: String, region: CanvasScrollableRegion, key: LayoutKey, origin: CGPoint, drawn: CGRect,
            visible: CGRect, streamed: DrawnBands?
        ) { wideOrigins[itemID] = origin }
        func removeScrollableRegion(itemID: String) { wideOrigins[itemID] = nil }
        func showScrollableRegionSelection(itemID: String, range: Range<Int>?, color: CGColor) {}
        func showAccessories(itemID: String, accessories: [CanvasAccessory], origin: CGPoint) {
            accessoryOrigins[itemID] = origin
        }
        func removeAccessories(itemID: String) { accessoryOrigins[itemID] = nil }
    }

    @Test func aKeptRowsWideBlockAndButtonsFollowIt() {
        var configuration = TranscriptController.defaultConfiguration
        configuration.concurrency = 1
        let controller = TranscriptController(configuration: configuration)
        let host = FakeTranscriptHost()
        host.controller = controller
        controller.attach(host)
        let long = String(repeating: "wide ", count: 60)
        controller.setRows(
            [
                TranscriptRow(id: "spacer", kind: .notice(title: "spacer", text: nil)),
                TranscriptRow(
                    id: "m#0", sourceID: "m",
                    kind: .markdownBlock(.code(language: "go", code: long), .init(isFirst: true, isLast: true)),
                    messageID: "m", role: .assistant),
                TranscriptRow(id: "tail", kind: .notice(title: "tail", text: nil)),
            ], measuredHeights: ["spacer": 400, "tail": 3000])
        let spacerEntry = RowLayoutBuilder.entry(
            rowID: "spacer", kind: controller.rows[0].kind, key: controller.canvas.currentKey(forItemAt: 0),
            style: controller.style)
        controller.canvas.storePreparedItem(spacerEntry)
        let codeEntry = RowLayoutBuilder.entry(
            rowID: "m#0", kind: controller.rows[1].kind, key: controller.canvas.currentKey(forItemAt: 1),
            style: controller.style)
        controller.canvas.storePreparedItem(codeEntry)
        controller.setHeights(["spacer": 400, "m#0": codeEntry.height, "tail": 3000])
        let mounter = CanvasItemMounter(container: CALayer())
        let recorder = MountRecorder()
        mounter.delegate = recorder
        let width = controller.columnWidth
        func place(at top: CGFloat) {
            mounter.place(
                controller.canvas, visible: CGRect(x: 0, y: top, width: width, height: 400), documentWidth: width,
                palette: TextPalette.resolveForTests, scale: 2, showsContent: true)
        }
        place(at: 0)
        #expect(recorder.wideOrigins["m#0"]?.y == 400)
        place(at: 1050)
        #expect(recorder.wideOrigins["m#0"]?.y == 400)
        controller.setHeights(["spacer": 450])
        mounter.invalidate()
        place(at: 1100)
        #expect(recorder.wideOrigins["m#0"]?.y == 450)
        #expect(recorder.accessoryOrigins["m#0"]?.y == 450)
    }
}

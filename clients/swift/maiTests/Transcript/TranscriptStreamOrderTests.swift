import AquaDisplay
import AquaText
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
    private let style = TranscriptStyle.current()

    private func paragraph(_ text: String, version: Int) -> PreparedEntry {
        let kind = TranscriptRowKind.markdownBlock(
            .paragraph([MarkdownInline(text: text)]), .init(isFirst: true, isLast: true))
        return RowLayoutBuilder.entry(
            rowID: "row", kind: kind,
            key: LayoutKey(contentVersion: version, width: 400, themeVersion: style.version), style: style)
    }

    private func mounted(_ entry: PreparedEntry, appearance: DisplayAppearance) -> CanvasItemLayer {
        let layer = CanvasItemLayer()
        layer.frame = CGRect(x: 0, y: 0, width: entry.key.width, height: entry.height)
        layer.show(itemID: "row", entry: entry, appearance: appearance, drawsScrollableRegion: true, scale: 2)
        layer.drawBands(in: layer.bounds, visible: layer.bounds)
        return layer
    }

    @Test func aStreamedBlockShowsItsNewTextWithItsNewSize() {
        let appearance = DisplayAppearance.resolveForTests
        let before = paragraph("The first words", version: 0)
        let after = paragraph(String(repeating: "the first words and many more after them ", count: 8), version: 1)
        let layer = mounted(before, appearance: appearance)
        layer.frame.size.height = after.height
        layer.show(itemID: "row", entry: after, appearance: appearance, drawsScrollableRegion: true, scale: 2)
        layer.drawBands(in: layer.bounds, visible: layer.bounds)
        let bands = layer.sublayers?.compactMap { $0 as? CanvasBandLayer } ?? []
        #expect(!bands.isEmpty)
        #expect(bands.allSatisfy { $0.isCurrent && $0.contents != nil })
        let expectedBounds = after.content.paintedBounds(
            drawsScrollableRegion: true, itemWidth: 400, itemHeight: after.height)
        #expect(bands.map(\.frame) == CanvasItemLayer.bandFrames(in: expectedBounds))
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
        // A size no other test rasters, so no parallel test takes this surface out of the shared pool.
        let raster = BandRaster(
            content: EmptyPreparedItem(), appearance: DisplayAppearance.resolveForTests, drawsScrollableRegion: true,
            rect: CGRect(x: 0, y: 0, width: 333, height: 333), scale: 2, colorSpace: CanvasItemLayer.colorSpace)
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
        // A retired surface is recycled into the pool off main; draining the pool frees it.
        for _ in 0..<200 where freed.onMain.withLock({ $0 }) == nil {
            BandRasterizer.drainSurfacePool()
            try await Task.sleep(for: .milliseconds(5))
        }
        #expect(freed.onMain.withLock { $0 } == false)
    }

    private struct TopRowFill: CanvasPreparedItem {
        let height: CGFloat
        func draw(in context: CGContext, clip: CGRect, displayContext: DisplayContext, drawsScrollableRegion: Bool) {
            context.setFillColor(CGColor(srgbRed: 1, green: 0, blue: 0, alpha: 1))
            context.fill(CGRect(x: 0, y: 0, width: 40, height: 4))
        }
    }

    /// Pooled surfaces round up to size buckets, so a band's bitmap is often taller than the band; its top
    /// rows must show at the band's top.
    @Test func aBitmapTallerThanItsBandShowsFromItsTopRow() throws {
        let rect = CGRect(x: 0, y: 0, width: 40, height: 37)
        let bitmap = try #require(
            BandRasterizer.bitmap(
                BandRaster(
                    content: TopRowFill(height: 37), appearance: DisplayAppearance.resolveForTests,
                    drawsScrollableRegion: true, rect: rect, scale: 1, colorSpace: CanvasItemLayer.colorSpace)))
        #expect(bitmap.surface.height > 37)
        let band = CanvasBandLayer()
        band.frame = rect
        band.show(bitmap, generation: band.generation)
        let root = CALayer()
        root.frame = rect
        root.addSublayer(band)
        let context = try #require(
            CGContext(
                data: nil, width: 40, height: 37, bitsPerComponent: 8, bytesPerRow: 160,
                space: CanvasItemLayer.colorSpace, bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue))
        #if os(macOS)
            root.isGeometryFlipped = true
            let topRow = 36 * 160
        #else
            // UIKit draws layers into a context flipped to a top-left origin.
            context.translateBy(x: 0, y: 37)
            context.scaleBy(x: 1, y: -1)
            let topRow = 0
        #endif
        root.render(in: context)
        let pixels = try #require(context.data?.assumingMemoryBound(to: UInt8.self))
        #expect(pixels[topRow] > 200)
    }

    @Test func rowsHoldBitmapsOnlyForWhatTheyPaint() {
        let appearance = DisplayAppearance.resolveForTests
        let key = LayoutKey(contentVersion: 0, width: 300, themeVersion: style.version)
        let actions = RowLayoutBuilder.entry(
            rowID: "a", kind: .turnActions(turnID: "t", hasReply: true), key: key, style: style)
        let actionsLayer = mounted(actions, appearance: appearance)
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
        codeLayer.show(itemID: "c", entry: codeEntry, appearance: appearance, drawsScrollableRegion: false, scale: 2)
        codeLayer.drawBands(in: codeLayer.bounds, visible: codeLayer.bounds)
        let codeBands = codeLayer.sublayers?.compactMap { $0 as? CanvasBandLayer } ?? []
        #expect(codeBands.count == 1)
        #expect(codeBands.allSatisfy { $0.frame.maxY <= CanvasItemLayer.bandHeight })
    }

    @Test func aRowDrawsInItsWindowsColorSpace() {
        let appearance = DisplayAppearance.resolveForTests
        let before = paragraph("Colors", version: 0)
        let layer = mounted(before, appearance: appearance)
        let displayP3 = CGColorSpace(name: CGColorSpace.displayP3)!
        layer.show(
            itemID: "row", entry: before, appearance: appearance, drawsScrollableRegion: true, scale: 2,
            colorSpace: displayP3)
        let bands = layer.sublayers?.compactMap { $0 as? CanvasBandLayer } ?? []
        #expect(!bands.isEmpty)
        #expect(bands.allSatisfy { !$0.isCurrent })
    }

    #if os(macOS)
        @Test func increasedContrastRedrawsAMountedRow() {
            let normal = DisplayAppearance.system(for: NSAppearance(named: .aqua)!)
            let contrast = DisplayAppearance.system(for: NSAppearance(named: .accessibilityHighContrastAqua)!)
            #expect(normal.isDark == contrast.isDark)
            let layout = paragraph("Contrast", version: 0)
            let layer = mounted(layout, appearance: normal)
            layer.show(itemID: "row", entry: layout, appearance: contrast, drawsScrollableRegion: true, scale: 2)
            let bands = layer.sublayers?.compactMap { $0 as? CanvasBandLayer } ?? []
            #expect(!bands.isEmpty)
            #expect(bands.allSatisfy { !$0.isCurrent })
        }
    #endif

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

    private final class MountRecorder: CanvasItemMounterDelegate {
        var wideOrigins: [String: CGPoint] = [:]
        var accessoryOrigins: [String: CGPoint] = [:]
        func showScrollableRegion(
            itemID: String, region: CanvasScrollableRegion, key: LayoutKey, origin: CGPoint, drawn: CGRect,
            visible: CGRect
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
                appearance: DisplayAppearance.resolveForTests, scale: 2, showsContent: true)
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

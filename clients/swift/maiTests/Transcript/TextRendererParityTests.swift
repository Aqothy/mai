import AquaDisplay
import AquaText
import CoreGraphics
import CoreText
import Foundation
import IOSurface
import Testing

@testable import mai

/// PLAN 3.5: a band drawn off the main thread (`BandRasterizer`, glyph runs
/// with `CTFontDrawGlyphs`) must look like Core Text drawing the line itself
/// (`CTLineDraw`), color emoji included; otherwise raster tasks would have to
/// re-run the layout.
struct TextRendererParityTests {
    private static func context(width: Int, height: Int) -> CGContext? {
        CGContext(
            data: nil, width: width, height: height, bitsPerComponent: 8, bytesPerRow: width * 4,
            space: CGColorSpace(name: CGColorSpace.sRGB) ?? CGColorSpaceCreateDeviceRGB(),
            bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue)
    }

    private static func pixels(_ context: CGContext) -> [UInt8] {
        guard let data = context.data else { return [] }
        let count = context.bytesPerRow * context.height
        return Array(UnsafeBufferPointer(start: data.assumingMemoryBound(to: UInt8.self), count: count))
    }

    @Test(arguments: [
        "Plain ASCII prose with AVToWaVe kerning and numbers 0123456789.",
        "Plain ASCII prose with AVToWaVe kerning, 12:34, and numbers 0123456789.",
        "Plain prose, café, and «quotes» — 123",
        "Emoji 👩🏽‍💻 🎉 and flags 🇨🇦 in a line",
    ])
    func glyphRunsDrawLikeTheirLine(text: String) throws {
        let font = CTFontCreateUIFontForLanguage(.system, 15, nil) ?? CTFontCreateWithName("Helvetica" as CFString, 15, nil)
        var styled = StyledText()
        styled.paragraphs = [StyledParagraph(start: 0, firstLineIndent: 0, headIndent: 0, spacingBefore: 0)]
        styled.append(text, font: TextFont(font: font), style: TextRunStyle())
        let layout = TextLayoutEngine.layout(styled, width: 2_000, options: TextLayoutOptions(lineSpacing: 0))
        let line = try #require(layout.lines.first)
        let scale = 2
        let (width, height) = (Int(ceil(layout.size.width) + 8) * scale, Int(ceil(line.height) + 8) * scale)
        let appearance = DisplayAppearance.resolveForTests
        let palette = TranscriptPalette.resolveForTests

        let sRGB = CGColorSpace(name: CGColorSpace.sRGB) ?? CGColorSpaceCreateDeviceRGB()
        let bitmap = try #require(
            BandRasterizer.bitmap(
                BandRaster(
                    content: TranscriptPreparedRow(
                        height: CGFloat(height / scale), content: .text(layout, origin: CGPoint(x: 4, y: 4))),
                    appearance: appearance, drawsScrollableRegion: true,
                    rect: CGRect(x: 0, y: 0, width: CGFloat(width / scale), height: CGFloat(height / scale)),
                    scale: CGFloat(scale), colorSpace: sRGB)))
        let surface = bitmap.surface
        surface.lock(options: .readOnly, seed: nil)
        let band = try #require(
            CGContext(
                data: surface.baseAddress, width: surface.width, height: surface.height, bitsPerComponent: 8,
                bytesPerRow: surface.bytesPerRow, space: sRGB,
                bitmapInfo: CGImageAlphaInfo.premultipliedFirst.rawValue | CGBitmapInfo.byteOrder32Little.rawValue
            )?.makeImage()?.cropping(to: CGRect(x: 0, y: 0, width: width, height: height)))
        surface.unlock(options: .readOnly, seed: nil)
        let ours = try #require(Self.context(width: width, height: height))
        ours.draw(band, in: CGRect(x: 0, y: 0, width: width, height: height))

        let reference = try #require(Self.context(width: width, height: height))
        reference.scaleBy(x: CGFloat(scale), y: CGFloat(scale))
        reference.setFillColor(palette.primary)
        let attributed = NSAttributedString(
            string: text,
            attributes: [
                NSAttributedString.Key(kCTFontAttributeName as String): font,
                NSAttributedString.Key(kCTForegroundColorFromContextAttributeName as String): true,
            ])
        let ctLine = CTLineCreateWithAttributedString(attributed)
        // Same baseline, bottom-up: Core Text's own coordinate system.
        reference.textPosition = CGPoint(x: 4, y: CGFloat(height / scale) - 4 - line.baseline)
        CTLineDraw(ctLine, reference)

        let a = Self.pixels(ours)
        let b = Self.pixels(reference)
        #expect(a.count == b.count)
        let differing = zip(a, b).reduce(0) { $0 + (abs(Int($1.0) - Int($1.1)) > 24 ? 1 : 0) }
        #expect(Double(differing) / Double(max(1, a.count)) < 0.002, "\(differing) of \(a.count) bytes differ")
        #expect(a.contains { $0 != 0 })
    }

    @Test(arguments: [
        "func greet(_ name: String) -> String { return \"Hello, \\(name)!\" }",
        "\tlet x = 1\t// tabbed code line",
    ])
    func slicedASCIICodeDrawsLikeCTLine(code: String) throws {
        let style = TranscriptStyle.current()
        let layout = CodeLayout.make(code: code, language: "swift", colors: nil, width: 200, style: style)
        let line = try #require(layout.body.lines.first)
        #expect(line.fastASCIIByteRange != nil)
        let scale = 2
        let (width, height) = (Int(ceil(layout.body.size.width) + 16) * scale, Int(ceil(line.height) + 8) * scale)
        let appearance = DisplayAppearance.resolveForTests
        let palette = TranscriptPalette.resolveForTests

        let sRGB = CGColorSpace(name: CGColorSpace.sRGB) ?? CGColorSpaceCreateDeviceRGB()
        let bitmap = try #require(
            BandRasterizer.bitmap(
                BandRaster(
                    content: TranscriptPreparedRow(
                        height: CGFloat(height / scale), content: .text(layout.body, origin: CGPoint(x: 4, y: 4))),
                    appearance: appearance, drawsScrollableRegion: true,
                    rect: CGRect(x: 0, y: 0, width: CGFloat(width / scale), height: CGFloat(height / scale)),
                    scale: CGFloat(scale), colorSpace: sRGB)))
        let surface = bitmap.surface
        surface.lock(options: .readOnly, seed: nil)
        let band = try #require(
            CGContext(
                data: surface.baseAddress, width: surface.width, height: surface.height, bitsPerComponent: 8,
                bytesPerRow: surface.bytesPerRow, space: sRGB,
                bitmapInfo: CGImageAlphaInfo.premultipliedFirst.rawValue | CGBitmapInfo.byteOrder32Little.rawValue
            )?.makeImage()?.cropping(to: CGRect(x: 0, y: 0, width: width, height: height)))
        surface.unlock(options: .readOnly, seed: nil)
        let ours = try #require(Self.context(width: width, height: height))
        ours.draw(band, in: CGRect(x: 0, y: 0, width: width, height: height))

        let reference = try #require(Self.context(width: width, height: height))
        reference.scaleBy(x: CGFloat(scale), y: CGFloat(scale))
        reference.setFillColor(palette.primary)
        let tabInterval = layout.body.prepared.codeTabInterval
        let tab = CTTextTabCreate(.left, Double(tabInterval), nil)
        let stops = [tab] as CFArray
        var defaultTab = tabInterval
        var settings = [
            CTParagraphStyleSetting(
                spec: .tabStops, valueSize: MemoryLayout<CFArray>.size, value: withUnsafePointer(to: stops) { $0 }),
            CTParagraphStyleSetting(
                spec: .defaultTabInterval, valueSize: MemoryLayout<CGFloat>.size,
                value: withUnsafePointer(to: &defaultTab) { $0 }),
        ]
        let paraStyle = CTParagraphStyleCreate(&settings, settings.count)
        let codeFont = style.font(.code).font
        let attrs: [NSAttributedString.Key: Any] = [
            NSAttributedString.Key(kCTFontAttributeName as String): codeFont,
            NSAttributedString.Key(kCTForegroundColorFromContextAttributeName as String): true,
            NSAttributedString.Key(kCTParagraphStyleAttributeName as String): paraStyle,
        ]
        let attributed = NSAttributedString(string: code, attributes: attrs)
        let ctLine = CTLineCreateWithAttributedString(attributed)
        reference.textPosition = CGPoint(x: 4, y: CGFloat(height / scale) - 4 - line.baseline)
        CTLineDraw(ctLine, reference)

        let a = Self.pixels(ours)
        let b = Self.pixels(reference)
        #expect(a.count == b.count)
        var differing = 0
        for i in 0..<min(a.count, b.count) where abs(Int(a[i]) - Int(b[i])) > 24 {
            differing += 1
        }
        #expect(Double(differing) / Double(max(1, a.count)) < 0.002, "\(differing) of \(a.count) bytes differ")
        #expect(a.contains { $0 != 0 })
    }
}

extension TranscriptPalette {
    /// Fixed colors, so tests don't depend on the system appearance.
    static var resolveForTests: TranscriptPalette {
        let black = CGColor(srgbRed: 0, green: 0, blue: 0, alpha: 1)
        return TranscriptPalette(
            primary: black, secondary: black, tertiary: black, separator: black, inlineCodeBackground: black,
            surfaceBackground: black, surfaceBorder: black, accentSurface: black, warning: black, error: black,
            isDark: false)
    }
}

extension DisplayAppearance {
    static var resolveForTests: DisplayAppearance {
        let black = CGColor(srgbRed: 0, green: 0, blue: 0, alpha: 1)
        return DisplayAppearance(
            isDark: false, selectionColor: black, inactiveSelectionColor: black,
            colors: TranscriptPalette.resolveForTests)
    }
}

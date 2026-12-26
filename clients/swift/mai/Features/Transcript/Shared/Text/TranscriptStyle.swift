import AquaText
import CoreGraphics
import CoreText
import Foundation

#if os(macOS)
    import AppKit
#else
    import UIKit
#endif

/// Chat and Markdown typography scale and layout metrics for `mai`.
nonisolated struct TranscriptStyle: Sendable {
    enum FontRole: Int, CaseIterable, Sendable {
        case body, code, bullet, callout, caption, heading1, heading2, heading3, heading4, heading5, heading6
    }

    let version: Int
    private let fonts: [TextFont]
    let codeColumnWidth: CGFloat

    let lineSpacing: CGFloat = 2
    let blockSpacing: CGFloat = 16
    let listIndent: CGFloat = 20
    let listItemSpacing: CGFloat = 8
    let quoteIndent: CGFloat = 14
    let quoteBarWidth: CGFloat = 3
    let codeLineSpacing: CGFloat = 4

    static let bubbleCornerRadius: CGFloat = 18
    static let codeCornerRadius: CGFloat = 18
    static let noticeCornerRadius: CGFloat = 12

    var messageVerticalInset: CGFloat { 10 }
    var bubbleHorizontalPadding: CGFloat { 14 }
    var bubbleVerticalPadding: CGFloat { 10 }

    var codeHorizontalInset: CGFloat { 16 }
    var codeBottomInset: CGFloat { 16 }
    var codeHeaderTopInset: CGFloat { 14 }
    var codeHeaderBottomInset: CGFloat { 10 }
    var codeHeaderHeight: CGFloat {
        codeHeaderTopInset + font(.callout).lineHeight + codeHeaderBottomInset
    }

    var tableMinimumColumnWidth: CGFloat { 96 }
    var tableMaximumColumnWidth: CGFloat { 280 }
    var tableColumnSpacing: CGFloat { 24 }
    var tableCellVerticalPadding: CGFloat { 12 }
    var tableToolbarHeight: CGFloat { 44 }

    func font(_ role: FontRole, bold: Bool = false, italic: Bool = false) -> TextFont {
        fonts[role.rawValue * 4 + (bold ? 1 : 0) + (italic ? 2 : 0)]
    }

    func headingRole(level: Int) -> FontRole {
        [.heading1, .heading2, .heading3, .heading4, .heading5, .heading6][
            max(1, min(6, level)) - 1]
    }

    var codeLineHeight: CGFloat { font(.code).lineHeight + codeLineSpacing }

    // 4-column tab grid; Core Text's default 12 stops at 28 pt misalign and stall past 336 pt.
    var codeTabInterval: CGFloat { 4 * codeColumnWidth }

    init(version: Int, baseFont: (FontRole) -> CTFont) {
        self.version = version
        var fonts: [TextFont] = []
        for role in FontRole.allCases {
            let base = TextFont(font: baseFont(role))
            for index in 0..<4 {
                fonts.append(base.with(bold: index & 1 != 0, italic: index & 2 != 0))
            }
        }
        self.fonts = fonts
        let code = fonts[FontRole.code.rawValue * 4].font
        var zero: UniChar = 0x30
        var glyph: CGGlyph = 0
        CTFontGetGlyphsForCharacters(code, &zero, &glyph, 1)
        codeColumnWidth = CGFloat(CTFontGetAdvancesForGlyphs(code, .horizontal, &glyph, nil, 1))
    }
}

extension TranscriptStyle {
    @MainActor private static var cached: TranscriptStyle?
    @MainActor private static var cachedFonts: [CTFont] = []

    @MainActor static func current() -> TranscriptStyle {
        let base = platformFonts()
        let fonts = FontRole.allCases.map(base)
        if let cached, fonts == cachedFonts { return cached }
        let style = TranscriptStyle(version: (cached?.version ?? 0) + 1, baseFont: base)
        cached = style
        cachedFonts = fonts
        return style
    }

    @MainActor private static func platformFonts() -> (FontRole) -> CTFont {
        #if os(macOS)
            typealias PlatformFont = NSFont
        #else
            typealias PlatformFont = UIFont
        #endif
        func preferred(_ style: PlatformFont.TextStyle) -> CTFont {
            PlatformFont.preferredFont(forTextStyle: style) as CTFont
        }
        let callout = PlatformFont.preferredFont(forTextStyle: .callout)
        let fonts: [FontRole: CTFont] = [
            .body: preferred(.body),
            .code: PlatformFont.monospacedSystemFont(ofSize: callout.pointSize, weight: .regular) as CTFont,
            .bullet: preferred(.headline),
            .callout: callout as CTFont,
            .caption: preferred(.caption1),
            .heading1: preferred(.title2),
            .heading2: preferred(.title3),
            .heading3: preferred(.headline),
            .heading4: preferred(.body),
            .heading5: preferred(.callout),
            .heading6: preferred(.subheadline),
        ]
        let body = preferred(.body)
        return { fonts[$0] ?? body }
    }
}

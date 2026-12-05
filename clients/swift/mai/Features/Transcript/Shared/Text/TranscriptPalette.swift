import AquaDisplay
import AquaText
import CoreGraphics
import Foundation

#if os(macOS)
    import AppKit
#else
    import UIKit
#endif

nonisolated extension TextColorToken {
    static let separator = TextColorToken(rawValue: 100)
    static let inlineCodeBackground = TextColorToken(rawValue: 101)
    static let surfaceBackground = TextColorToken(rawValue: 102)
    static let surfaceBorder = TextColorToken(rawValue: 103)
    static let accentSurface = TextColorToken(rawValue: 104)
    static let warning = TextColorToken(rawValue: 105)
    static let error = TextColorToken(rawValue: 106)
}

nonisolated extension TextColor {
    static let separator: TextColor = .token(.separator)
    static let inlineCodeBackground: TextColor = .token(.inlineCodeBackground)
    static let surfaceBackground: TextColor = .token(.surfaceBackground)
    static let surfaceBorder: TextColor = .token(.surfaceBorder)
    static let accentSurface: TextColor = .token(.accentSurface)
    static let warning: TextColor = .token(.warning)
    static let error: TextColor = .token(.error)
}

/// Chat-domain semantic color palette resolved for Light or Dark appearance.
nonisolated final class TranscriptPalette: TextColorResolving, @unchecked Sendable {
    let primary: CGColor
    let secondary: CGColor
    let tertiary: CGColor
    let separator: CGColor
    let inlineCodeBackground: CGColor
    let surfaceBackground: CGColor
    let surfaceBorder: CGColor
    let accentSurface: CGColor
    let warning: CGColor
    let error: CGColor
    let isDark: Bool

    init(
        primary: CGColor,
        secondary: CGColor,
        tertiary: CGColor,
        separator: CGColor,
        inlineCodeBackground: CGColor,
        surfaceBackground: CGColor,
        surfaceBorder: CGColor,
        accentSurface: CGColor,
        warning: CGColor,
        error: CGColor,
        isDark: Bool
    ) {
        self.primary = primary
        self.secondary = secondary
        self.tertiary = tertiary
        self.separator = separator
        self.inlineCodeBackground = inlineCodeBackground
        self.surfaceBackground = surfaceBackground
        self.surfaceBorder = surfaceBorder
        self.accentSurface = accentSurface
        self.warning = warning
        self.error = error
        self.isDark = isDark
    }

    func resolve(_ color: TextColor) -> CGColor? {
        switch color {
        case .token(let token):
            switch token {
            case .primary: primary
            case .secondary: secondary
            case .tertiary: tertiary
            case .clear: nil
            case .separator: separator
            case .inlineCodeBackground: inlineCodeBackground
            case .surfaceBackground: surfaceBackground
            case .surfaceBorder: surfaceBorder
            case .accentSurface: accentSurface
            case .warning: warning
            case .error: error
            default: nil
            }
        case .rgba(let red, let green, let blue, let alpha):
            CGColor(srgbRed: CGFloat(red), green: CGFloat(green), blue: CGFloat(blue), alpha: CGFloat(alpha))
        case .dynamic(let light, let dark):
            (isDark ? dark : light).resolvedCGColor
        }
    }

    static func from(_ context: DisplayContext) -> TranscriptPalette {
        (context.colors as? TranscriptPalette) ?? (context.isDark ? .darkFallback : .fallback)
    }

    static let fallback = TranscriptPalette(
        primary: CGColor(gray: 0, alpha: 0.85),
        secondary: CGColor(gray: 0, alpha: 0.5),
        tertiary: CGColor(gray: 0, alpha: 0.26),
        separator: CGColor(gray: 0, alpha: 0.1),
        inlineCodeBackground: CGColor(gray: 0, alpha: 0.07),
        surfaceBackground: CGColor(gray: 0, alpha: 0.055),
        surfaceBorder: CGColor(gray: 0, alpha: 0.08),
        accentSurface: CGColor(srgbRed: 0, green: 0.48, blue: 1, alpha: 0.15),
        warning: CGColor(srgbRed: 1, green: 0.58, blue: 0, alpha: 0.12),
        error: CGColor(srgbRed: 1, green: 0.23, blue: 0.19, alpha: 0.12),
        isDark: false)

    static let darkFallback = TranscriptPalette(
        primary: CGColor(gray: 1, alpha: 0.9),
        secondary: CGColor(gray: 1, alpha: 0.55),
        tertiary: CGColor(gray: 1, alpha: 0.3),
        separator: CGColor(gray: 1, alpha: 0.14),
        inlineCodeBackground: CGColor(gray: 1, alpha: 0.08),
        surfaceBackground: CGColor(gray: 1, alpha: 0.11),
        surfaceBorder: CGColor(gray: 1, alpha: 0.08),
        accentSurface: CGColor(srgbRed: 0.04, green: 0.52, blue: 1, alpha: 0.2),
        warning: CGColor(srgbRed: 1, green: 0.62, blue: 0.04, alpha: 0.15),
        error: CGColor(srgbRed: 1, green: 0.27, blue: 0.23, alpha: 0.15),
        isDark: true)
}

extension TranscriptPalette {
    @MainActor static func resolve(isDark: Bool) -> TranscriptPalette {
        #if os(macOS)
            let appearance = NSAppearance(named: isDark ? .darkAqua : .aqua) ?? NSApp?.effectiveAppearance
            guard let appearance else { return isDark ? .darkFallback : .fallback }
            var palette: TranscriptPalette?
            appearance.performAsCurrentDrawingAppearance {
                palette = TranscriptPalette(
                    primary: NSColor.labelColor.cgColor,
                    secondary: NSColor.secondaryLabelColor.cgColor,
                    tertiary: NSColor.tertiaryLabelColor.cgColor,
                    separator: NSColor.separatorColor.cgColor,
                    inlineCodeBackground: NSColor.labelColor.withAlphaComponent(0.07).cgColor,
                    surfaceBackground: NSColor.labelColor.withAlphaComponent(isDark ? 0.11 : 0.055).cgColor,
                    surfaceBorder: NSColor.labelColor.withAlphaComponent(0.08).cgColor,
                    accentSurface: NSColor.controlAccentColor.withAlphaComponent(0.15).cgColor,
                    warning: NSColor.systemOrange.withAlphaComponent(0.12).cgColor,
                    error: NSColor.systemRed.withAlphaComponent(0.12).cgColor,
                    isDark: isDark)
            }
            return palette ?? (isDark ? .darkFallback : .fallback)
        #else
            let traits = UITraitCollection(userInterfaceStyle: isDark ? .dark : .light)
            func cg(_ color: UIColor) -> CGColor { color.resolvedColor(with: traits).cgColor }
            return TranscriptPalette(
                primary: cg(.label),
                secondary: cg(.secondaryLabel),
                tertiary: cg(.tertiaryLabel),
                separator: cg(.separator),
                inlineCodeBackground: cg(UIColor.label.withAlphaComponent(0.07)),
                surfaceBackground: cg(UIColor.label.withAlphaComponent(isDark ? 0.11 : 0.055)),
                surfaceBorder: cg(UIColor.label.withAlphaComponent(0.08)),
                accentSurface: cg(UIColor.tintColor.withAlphaComponent(0.15)),
                warning: cg(UIColor.systemOrange.withAlphaComponent(0.12)),
                error: cg(UIColor.systemRed.withAlphaComponent(0.12)),
                isDark: isDark)
        #endif
    }
}

import SwiftWords

/// How the transcript shows Markdown that it has no look of its own for.
nonisolated extension MarkdownBlock {
    /// Raw HTML and TeX as a code block with their source, and any other block as it is.
    var shown: MarkdownBlock {
        switch self {
        case .html(let source): .code(language: "html", code: source)
        case .math(let source): .code(language: "latex", code: source)
        default: self
        }
    }

    /// The blocks in a quote, or in a footnote, which start with its label: `[1] The note.`
    var shownChildren: [MarkdownBlock] {
        switch self {
        case .quote(let blocks):
            return blocks
        case .footnote(let label, let blocks):
            let marker = MarkdownInline(text: label, style: .footnote)
            guard case .paragraph(let inlines)? = blocks.first else { return [.paragraph([marker])] + blocks }
            return [.paragraph([marker, MarkdownInline(text: " ")] + inlines)] + blocks.dropFirst()
        default:
            return []
        }
    }
}

nonisolated extension [MarkdownBlock] {
    /// Text such as `[WIP]: refactor` only defines links and has no blocks. It shows as written, so that no message
    /// looks empty.
    func orText(_ source: String) -> [MarkdownBlock] {
        isEmpty && source.contains { !$0.isWhitespace } ? [.paragraph([MarkdownInline(text: source)])] : self
    }
}

nonisolated extension MarkdownInline {
    /// The run's text, an image as `![text](destination)`, and a footnote's label in brackets.
    var shownText: String {
        if let image { return "![\(text)](\(image))" }
        return style.contains(.footnote) ? "[\(text)]" : text
    }

    /// Inline HTML and images are in the code font too.
    var isShownAsCode: Bool { !style.isDisjoint(with: [.code, .html]) || image != nil }
}

nonisolated extension MarkdownTable {
    var columnCount: Int { max(header.count, rows.lazy.map(\.count).max() ?? 0) }
}

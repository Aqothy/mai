import AquaDisplay
import AquaText
import Foundation
import SwiftWords

/// A row's selectable text without its layout: built by the same code the
/// layout's text comes from, so offsets agree (`RowContentLayout.selectableString`).
nonisolated enum RowSelectableText {
    static func string(for kind: TranscriptRowKind, style: TranscriptStyle) -> String? {
        switch kind {
        case .markdownBlock(.code(_, let code), _), .markdownBlock(.html(let code), _), .markdownBlock(.math(let code), _):
            return code
        case .markdownBlock(.table(let table), _):
            return TableLayout.tabSeparatedText(table)
        case .markdownBlock(let block, _):
            return blocksPlainText([block])
        case .userMessage(let blocks), .thought(let blocks):
            return blocksPlainText(blocks)
        case .pendingMessage(_, let source):
            return source
        case .notice(let title, let text):
            guard let text, !text.isEmpty else { return title }
            return title + "\n" + text
        case .activity, .turnHeader, .turnActions, .working, .imageAttachments:
            return nil
        }
    }

    /// Parses an unparsed `.pendingMessage` on demand when the user copies it,
    /// returning the exact same plain text it produces once parsed.
    static func renderedPendingString(message: TranscriptMessage, source: String, style: TranscriptStyle) -> String {
        let blocks = MarkdownParser.blocks(from: source).orText(source)
        let rows = message.rows(from: blocks)
        var result = ""
        var hasPart = false
        for row in rows {
            guard let part = string(for: row.kind, style: style) else { continue }
            if hasPart { result += "\n" }
            result += part
            hasPart = true
        }
        return result
    }

    /// Exact UTF-16 length of `string(for:style:)` without building fonts or
    /// layouts. Matches `RowContentLayout.selectableLength`.
    static func utf16Length(for kind: TranscriptRowKind) -> Int? {
        switch kind {
        case .markdownBlock(.code(_, let code), _), .markdownBlock(.html(let code), _), .markdownBlock(.math(let code), _):
            return code.utf16.count
        case .markdownBlock(.table(let table), _):
            return tableUTF16Length(table)
        case .markdownBlock(let block, _):
            return blocksUTF16Length([block])
        case .userMessage(let blocks), .thought(let blocks):
            return blocksUTF16Length(blocks)
        case .pendingMessage(_, let source):
            return source.utf16.count
        case .notice(let title, let text):
            guard let text, !text.isEmpty else { return title.utf16.count }
            return title.utf16.count + 1 + text.utf16.count
        case .activity, .turnHeader, .turnActions, .working, .imageAttachments:
            return nil
        }
    }

    private static func tableUTF16Length(_ table: MarkdownTable) -> Int {
        let columns = table.columnCount
        let rowCount = 1 + table.rows.count
        var total = max(0, rowCount - 1) + rowCount * max(0, columns - 1)
        func addRow(_ row: [[MarkdownInline]]) {
            let limit = min(columns, row.count)
            for col in 0..<limit {
                for inline in row[col] { total += inline.shownText.utf16.count }
            }
        }
        addRow(table.header)
        for row in table.rows { addRow(row) }
        return total
    }

    private static func blocksUTF16Length(_ blocks: [MarkdownBlock]) -> Int {
        var total = 0
        func beginParagraph() {
            if total > 0 { total += 1 }
        }
        func appendInlines(_ inlines: [MarkdownInline]) {
            for inline in inlines { total += inline.shownText.utf16.count }
        }
        func decimalDigitCount(_ value: Int) -> Int {
            var remaining = value.magnitude
            var count = value < 0 ? 2 : 1
            while remaining >= 10 {
                remaining /= 10
                count += 1
            }
            return count
        }
        func appendBlock(_ block: MarkdownBlock) {
            switch block {
            case .quote, .footnote:
                for child in block.shownChildren { appendBlock(child) }
            case .list(let list):
                for (offset, item) in list.items.enumerated() {
                    for (blockIndex, child) in item.blocks.enumerated() {
                        if blockIndex == 0 {
                            beginParagraph()
                            if item.taskChecked == nil {
                                if let start = list.startIndex {
                                    total += decimalDigitCount(start + offset) + 2
                                } else {
                                    total += 3
                                }
                            }
                            if case .paragraph(let inlines) = child {
                                appendInlines(inlines)
                                continue
                            }
                        }
                        appendBlock(child)
                    }
                }
            case .paragraph(let inlines), .heading(_, let inlines):
                beginParagraph()
                appendInlines(inlines)
            case .code(_, let code), .html(let code), .math(let code):
                beginParagraph()
                total += code.utf16.count
            case .table(let table):
                beginParagraph()
                var rowIndex = 0
                func addNestedRow(_ row: [[MarkdownInline]]) {
                    if rowIndex > 0 { total += 1 }
                    for (column, cell) in row.enumerated() {
                        if column > 0 { total += 5 }
                        appendInlines(cell)
                    }
                    rowIndex += 1
                }
                addNestedRow(table.header)
                for row in table.rows { addNestedRow(row) }
            case .rule(let spelling):
                beginParagraph()
                total += spelling.utf16.count
            }
        }
        for block in blocks { appendBlock(block) }
        return total
    }

    // MARK: Copy

    /// What Copy puts after a row: a blank line when it ends with a paragraph, as Chrome copies a
    /// `<p>`, else a line break.
    static func copyBreak(for kind: TranscriptRowKind) -> CopyBreak {
        switch kind {
        case .markdownBlock(let block, _): trailingBreak(of: [block])
        case .userMessage(let blocks), .thought(let blocks): trailingBreak(of: blocks)
        case .pendingMessage, .notice, .activity, .turnHeader, .turnActions, .working, .imageAttachments: .line
        }
    }

    /// The break after the last of `blocks`, as `AttributedTextBuilder` sets it: a paragraph is a
    /// `<p>` except directly in a tight list's item.
    private static func trailingBreak(of blocks: [MarkdownBlock], paragraph: CopyBreak = .paragraph) -> CopyBreak {
        switch blocks.last {
        case .paragraph?: paragraph
        case .quote?, .footnote?: trailingBreak(of: blocks.last?.shownChildren ?? [])
        case .list(let list)?: trailingBreak(of: list.items.last?.blocks ?? [], paragraph: list.isTight ? .line : .paragraph)
        default: .line
        }
    }

    /// The text Copy takes from `range` of a row's `text`, with blank lines where blocks inside the
    /// row are set apart by one.
    static func copiedText(
        for kind: TranscriptRowKind, _ range: Range<Int>, of text: String, style: TranscriptStyle
    ) -> String {
        copied(range, of: text, blankLines: blankLines(for: kind))
    }

    /// Offsets of the line breaks inside a row's text that copy as blank lines.
    private static func blankLines(for kind: TranscriptRowKind) -> [Int] {
        switch kind {
        case .markdownBlock(let block, _):
            switch block {
            case .list, .quote, .footnote: blocksBlankLines([block])
            default: []
            }
        case .userMessage(let blocks), .thought(let blocks):
            blocksBlankLines(blocks)
        case .pendingMessage, .notice, .activity, .turnHeader, .turnActions, .working, .imageAttachments:
            []
        }
    }

    /// Plain text of `blocks` matching `AttributedTextBuilder.build` without building fonts,
    /// `StyledText` runs, or paragraph decorations.
    private static func blocksPlainText(_ blocks: [MarkdownBlock]) -> String {
        var result = ""
        func beginParagraph() {
            if !result.isEmpty { result += "\n" }
        }
        func appendInlines(_ inlines: [MarkdownInline]) {
            for inline in inlines { result += inline.shownText }
        }
        func appendBlock(_ block: MarkdownBlock, listDepth: Int) {
            switch block {
            case .quote, .footnote:
                for child in block.shownChildren { appendBlock(child, listDepth: listDepth) }
            case .list(let list):
                let bullet = ["•", "◦", "▪"][listDepth % 3]
                for (offset, item) in list.items.enumerated() {
                    for (blockIndex, child) in item.blocks.enumerated() {
                        if blockIndex == 0 {
                            beginParagraph()
                            if item.taskChecked == nil {
                                if let start = list.startIndex {
                                    result += "\(start + offset). "
                                } else {
                                    result += "\(bullet)  "
                                }
                            }
                            if case .paragraph(let inlines) = child {
                                appendInlines(inlines)
                                continue
                            }
                        }
                        appendBlock(child, listDepth: listDepth + 1)
                    }
                }
            case .paragraph(let inlines), .heading(_, let inlines):
                beginParagraph()
                appendInlines(inlines)
            case .code(_, let code), .html(let code), .math(let code):
                beginParagraph()
                result += code
            case .table(let table):
                beginParagraph()
                var rowIndex = 0
                func addNestedRow(_ row: [[MarkdownInline]]) {
                    if rowIndex > 0 { result += "\n" }
                    for (column, cell) in row.enumerated() {
                        if column > 0 { result += "  │  " }
                        appendInlines(cell)
                    }
                    rowIndex += 1
                }
                addNestedRow(table.header)
                for row in table.rows { addNestedRow(row) }
            case .rule(let spelling):
                beginParagraph()
                result += spelling
            }
        }
        for block in blocks { appendBlock(block, listDepth: 0) }
        return result
    }

    /// UTF-16 offsets of the line breaks inside `blocks` that Copy turns into blank lines,
    /// matching Chrome's `<p>` rule without building a `StyledText`.
    private static func blocksBlankLines(_ blocks: [MarkdownBlock]) -> [Int] {
        var total = 0
        var breaks: [Int] = []
        var lastBreak: CopyBreak?
        func beginParagraph(copyBreak: CopyBreak) {
            if total > 0 {
                if lastBreak == .paragraph { breaks.append(total) }
                total += 1
            }
            lastBreak = copyBreak
        }
        func appendInlines(_ inlines: [MarkdownInline]) {
            for inline in inlines { total += inline.shownText.utf16.count }
        }
        func decimalDigitCount(_ value: Int) -> Int {
            var remaining = value.magnitude
            var count = value < 0 ? 2 : 1
            while remaining >= 10 {
                remaining /= 10
                count += 1
            }
            return count
        }
        func appendBlock(_ block: MarkdownBlock, paragraphBreak: CopyBreak) {
            switch block {
            case .quote, .footnote:
                for child in block.shownChildren { appendBlock(child, paragraphBreak: .paragraph) }
            case .list(let list):
                let nestedBreak: CopyBreak = list.isTight ? .line : .paragraph
                for (offset, item) in list.items.enumerated() {
                    for (blockIndex, child) in item.blocks.enumerated() {
                        if blockIndex == 0 {
                            beginParagraph(copyBreak: nestedBreak)
                            if item.taskChecked == nil {
                                if let start = list.startIndex {
                                    total += decimalDigitCount(start + offset) + 2
                                } else {
                                    total += 3
                                }
                            }
                            if case .paragraph(let inlines) = child {
                                appendInlines(inlines)
                                continue
                            }
                        }
                        appendBlock(child, paragraphBreak: nestedBreak)
                    }
                }
            case .paragraph(let inlines):
                beginParagraph(copyBreak: paragraphBreak)
                appendInlines(inlines)
            case .heading(_, let inlines):
                beginParagraph(copyBreak: .line)
                appendInlines(inlines)
            case .code(_, let code), .html(let code), .math(let code):
                beginParagraph(copyBreak: .line)
                total += code.utf16.count
            case .table(let table):
                beginParagraph(copyBreak: .line)
                var rowIndex = 0
                func addNestedRow(_ row: [[MarkdownInline]]) {
                    if rowIndex > 0 { total += 1 }
                    for (column, cell) in row.enumerated() {
                        if column > 0 { total += 5 }
                        appendInlines(cell)
                    }
                    rowIndex += 1
                }
                addNestedRow(table.header)
                for row in table.rows { addNestedRow(row) }
            case .rule(let spelling):
                beginParagraph(copyBreak: .line)
                total += spelling.utf16.count
            }
        }
        for block in blocks { appendBlock(block, paragraphBreak: .paragraph) }
        return breaks
    }

    private static func copied(_ range: Range<Int>, of text: String, blankLines: [Int]) -> String {
        let utf16 = text.utf16
        if blankLines.isEmpty {
            if range.lowerBound == 0, range.upperBound == utf16.count { return text }
            let start = utf16.index(utf16.startIndex, offsetBy: range.lowerBound)
            let end = utf16.index(start, offsetBy: range.upperBound - range.lowerBound)
            return String(text[start..<end])
        }
        var result = ""
        result.reserveCapacity(text.utf8.count + blankLines.count)
        var from = range.lowerBound
        var cursor = utf16.index(utf16.startIndex, offsetBy: from)
        // Past the start only: Chrome adds no blank line for a paragraph a selection starts at the
        // end of, as nothing of it was copied.
        for offset in blankLines where offset > range.lowerBound && offset < range.upperBound {
            let next = utf16.index(cursor, offsetBy: offset - from)
            result += text[cursor..<next]
            result += "\n"
            cursor = next
            from = offset
        }
        let end = utf16.index(cursor, offsetBy: range.upperBound - from)
        result += text[cursor..<end]
        return result
    }
}

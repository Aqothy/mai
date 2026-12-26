import AquaDisplay
import CoreGraphics
import Foundation
import SwiftWords

/// Parses streaming messages and prepares changed blocks off the
/// main thread, one update per frame at most.
actor TranscriptStreamWorker {
    struct Update: Sendable {
        let messageID: String
        var kind: TranscriptMessage.Kind = .assistant
        let text: String
        let isFinished: Bool
        let width: CGFloat
        let style: TranscriptStyle
        let codeColors: [String: CodeColors]
        let isDark: Bool?
    }

    struct Row: Sendable {
        let index: Int
        let kind: TranscriptRowKind
        let prepared: TranscriptPreparedRow
    }

    struct Result: Sendable {
        let messageID: String
        let kind: TranscriptMessage.Kind
        let textLength: Int
        let isFinished: Bool
        let blocks: [MarkdownBlock]
        let metrics: [TextMetrics]
        let width: CGFloat
        let styleVersion: Int
        let previousRowCount: Int
        let rows: [Row]
    }

    private struct ShownState {
        let width: CGFloat
        let styleVersion: Int
        let rows: [(kind: TranscriptRowKind, prepared: TranscriptPreparedRow)]
    }

    private var parsers: [String: StreamingMarkdownParser] = [:]
    private var shown: [String: ShownState] = [:]

    func run(_ update: Update) -> Result {
        var parser = parsers[update.messageID] ?? StreamingMarkdownParser()
        let blocks: [MarkdownBlock]
        if update.isFinished {
            blocks = parser.finish(update.text).orText(update.text)
            parsers[update.messageID] = nil
        } else {
            let snapshot = parser.update(update.text)
            blocks = snapshot.blocks
            parsers[update.messageID] = parser
        }
        let kinds = TranscriptMessage.rowKinds(for: blocks, kind: update.kind)
        let state = shown[update.messageID].flatMap {
            $0.width == update.width && $0.styleVersion == update.style.version ? $0 : nil
        }
        let previous = state?.rows ?? []
        var current: [(kind: TranscriptRowKind, prepared: TranscriptPreparedRow)] = []
        current.reserveCapacity(kinds.count)
        var changed: [Row] = []
        for index in 0..<kinds.count {
            let kind = kinds[index]
            let before = index < previous.count ? previous[index] : nil
            if let before, before.kind == kind {
                current.append(before)
                continue
            }
            let rowID = TranscriptMessage.parsedRowID(kind: update.kind, id: update.messageID, at: index)
            let prevContent = before.map { ($0.kind, $0.prepared.styleVersion, $0.prepared.content) }
            var colors: CodeColors?
            if case .markdownBlock(.code(_, let code), _) = kind,
                let isDark = update.isDark,
                let candidate = update.codeColors[rowID], candidate.matches(code: code, isDark: isDark)
            {
                colors = candidate
            }
            let prepared = RowLayoutBuilder.prepare(
                kind, width: update.width, style: update.style, codeColors: colors, previous: prevContent)
            current.append((kind, prepared))
            changed.append(Row(index: index, kind: kind, prepared: prepared))
        }
        if update.isFinished {
            shown[update.messageID] = nil
        } else {
            shown[update.messageID] = ShownState(
                width: update.width, styleVersion: update.style.version, rows: current)
        }
        let metrics = kinds.map(TextMetrics.init)
        return Result(
            messageID: update.messageID, kind: update.kind, textLength: update.text.utf8.count,
            isFinished: update.isFinished, blocks: blocks, metrics: metrics, width: update.width,
            styleVersion: update.style.version, previousRowCount: previous.count, rows: changed)
    }
}

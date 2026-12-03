import AquaDisplay
import AquaText
import CoreGraphics
import CoreText
import Foundation

/// Prepared chat row conforming to `AquaDisplay`'s item-rendering, selection,
/// scrollable-region, and accessory protocols.
nonisolated struct TranscriptPreparedRow: SelectablePreparedItem, ScrollableRegionPreparedItem, AccessoryPreparedItem {
    let height: CGFloat
    let kind: TranscriptRowKind?
    let styleVersion: Int
    let content: RowContentLayout

    init(height: CGFloat, kind: TranscriptRowKind? = nil, styleVersion: Int = 0, content: RowContentLayout) {
        self.height = max(1, ceil(height))
        self.kind = kind
        self.styleVersion = styleVersion
        self.content = content
    }

    var backgroundShape: CanvasBackgroundShape? {
        switch content {
        case .bubble(_, let frame, _, _):
            CanvasBackgroundShape(frame: frame, fill: .accentSurface, cornerRadius: TranscriptStyle.bubbleCornerRadius)
        case .code(_, let frame):
            CanvasBackgroundShape(
                frame: frame, fill: .surfaceBackground, cornerRadius: TranscriptStyle.codeCornerRadius,
                borderWidth: 1, borderColor: .surfaceBorder)
        case .notice(_, let frame, _):
            CanvasBackgroundShape(frame: frame, fill: .warning, cornerRadius: TranscriptStyle.noticeCornerRadius)
        default:
            nil
        }
    }

    var visualRevision: Int {
        let highlighted = content.isHighlighted ? 1 : 0
        let dark: Int =
            switch content.colorsAreDark {
            case .some(true): 2
            case .some(false): 4
            case .none: 0
            }
        return highlighted | dark
    }

    var retainedBytes: Int { content.retainedBytes }

    func paintedBounds(drawsScrollableRegion: Bool, itemWidth: CGFloat, itemHeight: CGFloat) -> CGRect {
        content.paintedBounds(drawsWideBody: drawsScrollableRegion, rowWidth: itemWidth, rowHeight: itemHeight)
    }

    func draw(
        in context: CGContext, clip: CGRect, displayContext: DisplayContext, drawsScrollableRegion: Bool
    ) {
        RowPainter.draw(
            content, clip: clip, palette: TranscriptPalette.from(displayContext),
            drawsWideBody: drawsScrollableRegion, in: context)
    }

    func unchangedHeight(from previous: any CanvasPreparedItem) -> CGFloat {
        guard let previous = previous as? TranscriptPreparedRow else { return 0 }
        return TranscriptRowDiff.unchangedHeight(previous.content, content)
    }

    var textSegments: [TextSegment] { content.textSegments }
    var selectableString: String { content.selectableString }
    var selectableLength: Int { content.selectableLength }

    var scrollableRegion: CanvasScrollableRegion? { content.scrollableRegion }

    func accessories() -> [CanvasAccessory] { content.accessories() }
}

nonisolated private func transcriptStyle(from context: DisplayContext) -> TranscriptStyle {
    if let style = context.theme(as: TranscriptStyle.self) { return style }
    return TranscriptStyle(version: context.themeVersion) { _ in
        CTFontCreateUIFontForLanguage(.system, 15, nil)
            ?? CTFontCreateWithName("Helvetica" as CFString, 15, nil)
    }
}

nonisolated extension TranscriptRow: CanvasItem, SelectableCanvasItem, AccessibleCanvasItem {
    var groupID: String { sourceID }
    var selectionGroupID: String? { messageID }
    var isSelectable: Bool { kind.isSelectable }

    func isContentEqual(to other: any CanvasItem) -> Bool {
        guard let other = other as? TranscriptRow else { return false }
        return kind == other.kind
    }

    func estimatedHeight(width: CGFloat, context: DisplayContext) -> CGFloat {
        HeightEstimator.estimate(self, width: width, style: transcriptStyle(from: context))
    }

    func prepare(width: CGFloat, context: DisplayContext, previous: (any CanvasPreparedItem)?)
        -> any CanvasPreparedItem
    {
        let prev = (previous as? TranscriptPreparedRow).flatMap { row in
            row.kind.map { (kind: $0, styleVersion: row.styleVersion, content: row.content) }
        }
        return RowLayoutBuilder.prepare(
            kind, width: width, style: transcriptStyle(from: context), previous: prev)
    }

    func selectableUTF16Length(context: DisplayContext) -> Int? {
        guard kind.isSelectable else { return nil }
        return metrics.selectableUTF16 ?? RowSelectableText.utf16Length(for: kind)
    }

    func selectableText(context: DisplayContext) -> String? {
        guard kind.isSelectable else { return nil }
        return RowSelectableText.string(for: kind, style: transcriptStyle(from: context))
    }

    func accessibilityDescriptor(context: DisplayContext) -> CanvasAccessibilityDescriptor? {
        switch kind {
        case .turnHeader(let header):
            return CanvasAccessibilityDescriptor(
                label: header.title,
                role: header.isRunning ? .staticText : .disclosure(isExpanded: header.isExpanded))
        case .activity(let summary):
            return CanvasAccessibilityDescriptor(label: summary, role: .staticText)
        case .working:
            return CanvasAccessibilityDescriptor(label: "Agent working", role: .staticText)
        default:
            guard let text = selectableText(context: context), !text.isEmpty else { return nil }
            let speaker: String
            switch kind {
            case .userMessage: speaker = "You: "
            case .pendingMessage(let message, _) where message.kind == .user: speaker = "You: "
            default: speaker = ""
            }
            return CanvasAccessibilityDescriptor(label: speaker + text, role: .staticText)
        }
    }
}

/// Unparsed chat message placeholder that expands lazily off the main thread
/// into one `TranscriptRow` per top-level Markdown block.
nonisolated struct TranscriptPendingItem: ExpandableCanvasItem, SelectableCanvasItem, AccessibleCanvasItem, Equatable {
    let row: TranscriptRow
    let message: TranscriptMessage
    let source: String

    var id: String { row.id }
    var groupID: String { row.sourceID }
    var selectionGroupID: String? { row.messageID }
    var isSelectable: Bool { true }

    func isContentEqual(to other: any CanvasItem) -> Bool {
        guard let other = other as? TranscriptPendingItem else { return false }
        return message == other.message && source == other.source
    }

    func estimatedHeight(width: CGFloat, context: DisplayContext) -> CGFloat {
        HeightEstimator.estimate(row, width: width, style: transcriptStyle(from: context))
    }

    func prepare(width: CGFloat, context: DisplayContext, previous: (any CanvasPreparedItem)?)
        -> any CanvasPreparedItem
    {
        EmptyPreparedItem(height: estimatedHeight(width: width, context: context))
    }

    func expand(context: DisplayContext) -> [any CanvasItem] {
        let blocks = MarkdownPlanner.blocks(from: source)
        return message.rows(from: blocks)
    }

    func renderedSelectableText(context: DisplayContext) -> String? {
        RowSelectableText.renderedPendingString(
            message: message, source: source, style: transcriptStyle(from: context))
    }

    func selectableUTF16Length(context: DisplayContext) -> Int? {
        source.utf16.count
    }

    func selectableText(context: DisplayContext) -> String? {
        source
    }

    func accessibilityDescriptor(context: DisplayContext) -> CanvasAccessibilityDescriptor? {
        guard !source.isEmpty else { return nil }
        let speaker = message.kind == .user ? "You: " : ""
        return CanvasAccessibilityDescriptor(label: speaker + source, role: .staticText)
    }
}

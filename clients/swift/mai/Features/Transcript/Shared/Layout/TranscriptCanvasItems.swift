import AquaDisplay
import AquaText
import CoreGraphics
import CoreText
import Foundation
import SwiftWords

/// Prepared chat row conforming to `AquaDisplay`'s item-rendering, selection,
/// scrollable-region, and overlay protocols.
nonisolated struct TranscriptPreparedRow: SelectablePreparedItem, ScrollableRegionPreparedItem, OverlayPreparedItem,
    ImagePreparedItem
{
    let size: CGSize
    let kind: TranscriptRowKind?
    let styleVersion: Int
    let content: RowContentLayout

    var height: CGFloat { size.height }

    init(
        size: CGSize, kind: TranscriptRowKind? = nil, styleVersion: Int = 0, content: RowContentLayout
    ) {
        self.size = CGSize(width: max(0, size.width), height: max(1, ceil(size.height)))
        self.kind = kind
        self.styleVersion = styleVersion
        self.content = content
    }

    var backgroundShape: DisplayBackgroundShape? {
        switch content {
        case .bubble(_, let frame, _, _):
            DisplayBackgroundShape(frame: frame, fill: .accentSurface, cornerRadius: TranscriptStyle.bubbleCornerRadius)
        case .code(_, let frame):
            DisplayBackgroundShape(
                frame: frame, fill: .surfaceBackground, cornerRadius: TranscriptStyle.codeCornerRadius,
                borderWidth: 1, borderColor: .surfaceBorder)
        case .notice(_, let frame, _):
            DisplayBackgroundShape(frame: frame, fill: .warning, cornerRadius: TranscriptStyle.noticeCornerRadius)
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

    func paintedBounds(in itemSize: CGSize) -> CGRect {
        content.paintedBounds(
            drawsWideBody: scrollableRegion == nil, rowWidth: itemSize.width, rowHeight: itemSize.height)
    }

    func draw(in context: CGContext, clip: CGRect, displayContext: DisplayContext) {
        RowPainter.draw(
            content, clip: clip, palette: TranscriptPalette.from(displayContext),
            drawsWideBody: scrollableRegion == nil, in: context)
    }

    func unchangedHeight(from previous: any DisplayPreparedItem) -> CGFloat {
        guard let previous = previous as? TranscriptPreparedRow else { return 0 }
        return TranscriptRowDiff.unchangedHeight(previous.content, content)
    }

    var textSegments: [TextSegment] { content.textSegments }
    var selectableString: String { content.selectableString }
    var selectableLength: Int { content.selectableLength }

    var scrollableRegion: DisplayScrollableRegion? { content.scrollableRegion }

    func overlaySlots() -> [DisplayOverlaySlot] { content.overlaySlots() }

    func imageSlots() -> [DisplayImageSlot] { content.imageSlots }
}

nonisolated private func transcriptStyle(from context: DisplayContext) -> TranscriptStyle {
    if let style = context.theme(as: TranscriptStyle.self) { return style }
    return TranscriptStyle(version: context.themeVersion) { _ in
        CTFontCreateUIFontForLanguage(.system, 15, nil)
            ?? CTFontCreateWithName("Helvetica" as CFString, 15, nil)
    }
}

nonisolated extension TranscriptRow: DisplayItem, SelectableDisplayItem, AccessibleDisplayItem {
    var groupID: String { sourceID }
    var selectionGroupID: String? { messageID }
    var isSelectable: Bool { kind.isSelectable }

    func isContentEqual(to other: any DisplayItem) -> Bool {
        guard let other = other as? TranscriptRow else { return false }
        return kind == other.kind
    }

    func estimatedSize(for constraint: DisplaySizeConstraint, context: DisplayContext) -> CGSize {
        CGSize(
            width: constraint.width,
            height: HeightEstimator.estimate(self, width: constraint.width, style: transcriptStyle(from: context)))
    }

    func prepare(
        for constraint: DisplaySizeConstraint, context: DisplayContext,
        previous: DisplayPreviousPrepared?
    ) -> any DisplayPreparedItem {
        let prev = (previous?.item as? TranscriptPreparedRow).flatMap { row in
            row.kind.map { (kind: $0, styleVersion: row.styleVersion, content: row.content) }
        }
        return RowLayoutBuilder.prepare(
            kind, width: constraint.width, style: transcriptStyle(from: context), previous: prev)
    }

    func selectableUTF16Length(context: DisplayContext) -> Int? {
        guard kind.isSelectable else { return nil }
        return metrics.selectableUTF16 ?? RowSelectableText.utf16Length(for: kind)
    }

    func selectableText(context: DisplayContext) -> String? {
        guard kind.isSelectable else { return nil }
        return RowSelectableText.string(for: kind, style: transcriptStyle(from: context))
    }

    var copyBreak: CopyBreak { RowSelectableText.copyBreak(for: kind) }

    func copiedText(_ range: Range<Int>, of text: String, context: DisplayContext) -> String {
        RowSelectableText.copiedText(for: kind, range, of: text, style: transcriptStyle(from: context))
    }

    func accessibilityDescriptor(context: DisplayContext) -> DisplayAccessibilityDescriptor? {
        switch kind {
        case .turnHeader(let header):
            return DisplayAccessibilityDescriptor(
                label: header.title,
                role: header.isRunning ? .staticText : .disclosure(isExpanded: header.isExpanded))
        case .activity(let summary):
            return DisplayAccessibilityDescriptor(label: summary, role: .staticText)
        case .working:
            return DisplayAccessibilityDescriptor(label: "Agent working", role: .staticText)
        case .imageAttachments(let attachments, _):
            let label =
                attachments.count == 1
                ? attachments[0].name
                : "\(attachments.count) attached images: " + attachments.map(\.name).joined(separator: ", ")
            return DisplayAccessibilityDescriptor(label: label, role: .image)
        default:
            guard let text = selectableText(context: context), !text.isEmpty else { return nil }
            let speaker: String
            switch kind {
            case .userMessage: speaker = "You: "
            case .pendingMessage(let message, _) where message.kind == .user: speaker = "You: "
            default: speaker = ""
            }
            return DisplayAccessibilityDescriptor(label: speaker + text, role: .staticText)
        }
    }
}

/// Unparsed chat message placeholder that expands lazily off the main thread
/// into one `TranscriptRow` per top-level Markdown block.
nonisolated struct TranscriptPendingItem: ExpandableDisplayItem, SelectableDisplayItem, AccessibleDisplayItem, Equatable {
    let row: TranscriptRow
    let message: TranscriptMessage
    let source: String

    var id: String { row.id }
    var groupID: String { row.sourceID }
    var selectionGroupID: String? { row.messageID }
    var isSelectable: Bool { true }

    func isContentEqual(to other: any DisplayItem) -> Bool {
        guard let other = other as? TranscriptPendingItem else { return false }
        return message == other.message && source == other.source
    }

    func estimatedSize(for constraint: DisplaySizeConstraint, context: DisplayContext) -> CGSize {
        CGSize(
            width: constraint.width,
            height: HeightEstimator.estimate(row, width: constraint.width, style: transcriptStyle(from: context)))
    }

    func prepare(
        for constraint: DisplaySizeConstraint, context: DisplayContext,
        previous: DisplayPreviousPrepared?
    ) -> any DisplayPreparedItem {
        EmptyPreparedItem(size: estimatedSize(for: constraint, context: context))
    }

    func expand(context: DisplayContext) -> [any DisplayItem] {
        let blocks = MarkdownParser.blocks(from: source).orText(source)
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

    func accessibilityDescriptor(context: DisplayContext) -> DisplayAccessibilityDescriptor? {
        guard !source.isEmpty else { return nil }
        let speaker = message.kind == .user ? "You: " : ""
        return DisplayAccessibilityDescriptor(label: speaker + source, role: .staticText)
    }
}

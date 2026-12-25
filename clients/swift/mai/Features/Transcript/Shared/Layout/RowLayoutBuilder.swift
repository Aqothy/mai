import AquaDisplay
import AquaText
import CoreGraphics
import Foundation
import SwiftWords

/// Lays one chat row out on any thread. Pure and thread-safe.
nonisolated enum RowLayoutBuilder {
    static func prepare(
        _ kind: TranscriptRowKind, width: CGFloat, style: TranscriptStyle, codeColors: CodeColors? = nil,
        previous: (kind: TranscriptRowKind, styleVersion: Int, content: RowContentLayout)? = nil
    ) -> TranscriptPreparedRow {
        let (height, content) = body(kind, width: width, style: style, codeColors: codeColors, previous: previous)
        return TranscriptPreparedRow(
            size: CGSize(width: width, height: height), kind: kind, styleVersion: style.version, content: content)
    }

    static func entry(
        rowID: String, kind: TranscriptRowKind, key: LayoutKey, style: TranscriptStyle, codeColors: CodeColors? = nil,
        previous: (kind: TranscriptRowKind, styleVersion: Int, content: RowContentLayout)? = nil
    ) -> PreparedEntry {
        let prepared = prepare(kind, width: key.width, style: style, codeColors: codeColors, previous: previous)
        return PreparedEntry(itemID: rowID, key: key, content: prepared)
    }

    private static func body(
        _ kind: TranscriptRowKind, width: CGFloat, style: TranscriptStyle, codeColors: CodeColors?,
        previous: (kind: TranscriptRowKind, styleVersion: Int, content: RowContentLayout)?
    ) -> (CGFloat, RowContentLayout) {
        let sameStyle = previous?.styleVersion == style.version
        let sameKind = sameStyle && previous?.kind == kind
        switch kind {
        case .markdownBlock(let block, let position):
            let top = position.spacingAbove(style)
            let bottom = position.spacingBelow(style)
            switch block.shown {
            case .code(let language, let code):
                let prevCode = sameStyle ? previous?.content.codeLayout : nil
                let display = CodeLayout.displayName(language)
                let layout: CodeLayout
                if let prevCode, prevCode.code == code,
                    prevCode.label.string == display,
                    prevCode.colors?.code == codeColors?.code, prevCode.colorsAreDark == codeColors?.isDark
                {
                    layout = prevCode.resized(toWidth: width)
                } else {
                    layout = CodeLayout.make(
                        code: code, language: language, colors: codeColors, width: width, style: style,
                        previous: prevCode)
                }
                return (
                    top + layout.size.height + bottom,
                    .code(layout, frame: CGRect(origin: CGPoint(x: 0, y: top), size: layout.size))
                )
            case .table(let table):
                let prevTable: TableLayout?
                if sameStyle, case .table(let existing, _) = previous?.content {
                    prevTable = existing
                } else {
                    prevTable = nil
                }
                let layout: TableLayout
                if let prevTable, prevTable.source == table {
                    layout = prevTable.resized(toWidth: width)
                } else {
                    layout = TableLayout.make(table, width: width, style: style, previous: prevTable)
                }
                return (
                    top + layout.size.height + bottom,
                    .table(layout, frame: CGRect(origin: CGPoint(x: 0, y: top), size: layout.size))
                )
            default:
                if sameKind, case .text(let prevText, _, let prevDecs) = previous?.content {
                    let layout = prevText.resized(toWidth: width)
                    return (
                        top + layout.size.height + bottom,
                        .text(layout, origin: CGPoint(x: 0, y: top), decorations: prevDecs)
                    )
                }
                let prevPrepared: PreparedText? =
                    if sameStyle, case .text(let prevText, _, _) = previous?.content {
                        prevText.prepared
                    } else {
                        nil
                    }
                let (layout, decorations) = proseWithDecorations(
                    [block], width: width, style: style, previous: prevPrepared)
                return (
                    top + layout.size.height + bottom,
                    .text(layout, origin: CGPoint(x: 0, y: top), decorations: decorations)
                )
            }
        case .userMessage(let blocks):
            let inner = max(1, width - 2 * style.bubbleHorizontalPadding)
            let layout: TextLayout
            let decorations: MarkdownTextDecorations
            if sameKind, case .bubble(let prevText, _, _, let prevDecs) = previous?.content {
                layout = prevText.resized(toWidth: inner)
                decorations = prevDecs
            } else {
                let prevPrepared: PreparedText? =
                    if sameStyle, case .bubble(let prevText, _, _, _) = previous?.content {
                        prevText.prepared
                    } else {
                        nil
                    }
                (layout, decorations) = proseWithDecorations(
                    blocks, width: inner, style: style, alignsRTLToWidth: false, previous: prevPrepared)
            }
            let bubbleWidth = min(width, ceil(layout.size.width) + 2 * style.bubbleHorizontalPadding)
            let bubble = CGRect(
                x: width - bubbleWidth, y: style.messageVerticalInset, width: bubbleWidth,
                height: layout.size.height + 2 * style.bubbleVerticalPadding)
            return (
                bubble.height + 2 * style.messageVerticalInset,
                .bubble(
                    layout, frame: bubble,
                    textOrigin: CGPoint(
                        x: bubble.minX + style.bubbleHorizontalPadding, y: bubble.minY + style.bubbleVerticalPadding),
                    decorations: decorations)
            )
        case .pendingMessage:
            return (HeightEstimator.estimate(kind, width: width, style: style), .empty)
        case .thought(let blocks):
            let layout: TextLayout
            let decorations: MarkdownTextDecorations
            if sameKind, case .text(let prevText, _, let prevDecs) = previous?.content {
                layout = prevText.resized(toWidth: width)
                decorations = prevDecs
            } else {
                let prevPrepared: PreparedText? =
                    if sameStyle, case .text(let prevText, _, _) = previous?.content {
                        prevText.prepared
                    } else {
                        nil
                    }
                (layout, decorations) = proseWithDecorations(
                    blocks, width: width, style: style, color: .secondary, previous: prevPrepared)
            }
            return (layout.size.height + 8, .text(layout, origin: CGPoint(x: 0, y: 4), decorations: decorations))
        case .activity(let summary):
            let layout: TextLayout
            if sameKind, case .text(let prevText, _, _) = previous?.content {
                layout = prevText.resized(toWidth: width)
            } else {
                layout = plain(summary, role: .callout, color: .secondary, width: width, style: style)
            }
            return (layout.size.height + 8, .text(layout, origin: CGPoint(x: 0, y: 4)))
        case .turnHeader(let header):
            let layout: TextLayout
            if sameKind, case .header(let prevText, _, _) = previous?.content {
                layout = prevText.resized(toWidth: width)
            } else {
                let chevron = header.isRunning ? "" : (header.isExpanded ? "  ⌄" : "  ›")
                layout = plain(header.title + chevron, role: .callout, color: .secondary, width: width, style: style)
            }
            let dividerY = 6 + layout.size.height + 8
            return (dividerY + 1 + 2, .header(layout, origin: CGPoint(x: 0, y: 6), dividerY: dividerY))
        case .turnActions(let turnID, let hasReply):
            return (
                TranscriptAccessoryKind.defaultSize + 6,
                .actions(turnID: turnID, hasReply: hasReply, origin: CGPoint(x: -4, y: 2))
            )
        case .working(let phrase):
            let layout: TextLayout
            if sameKind, case .text(let prevText, _, _) = previous?.content {
                layout = prevText.resized(toWidth: width)
            } else {
                layout = plain("✦  " + phrase, role: .callout, color: .secondary, width: width, style: style)
            }
            return (layout.size.height + 16, .text(layout, origin: CGPoint(x: 0, y: 8)))
        case .notice(let title, let text):
            let inner = max(1, width - 24)
            let layout: TextLayout
            if sameKind, case .notice(let prevText, _, _) = previous?.content {
                layout = prevText.resized(toWidth: inner)
            } else {
                var styled = AttributedTextBuilder.plain(title, role: .callout, color: .primary, bold: true, style: style)
                if let text, !text.isEmpty {
                    styled.append("\n" + text, font: style.font(.callout), style: TextRunStyle(color: .secondary))
                }
                layout = TextLayoutEngine.layout(styled, width: inner, options: TextLayoutOptions(lineSpacing: style.lineSpacing))
            }
            let frame = CGRect(x: 0, y: 6, width: width, height: layout.size.height + 24)
            return (frame.height + 12, .notice(layout, frame: frame, textOrigin: CGPoint(x: 12, y: 18)))
        case .imageAttachments(let attachments, let isUser):
            let layout = TranscriptImageAttachment.layoutFrames(
                count: attachments.count, isUser: isUser, width: width)
            let contentMode: DisplayImageContentMode = attachments.count == 1 ? .aspectFit : .aspectFill
            let slots = zip(attachments, layout.frames).map { attachment, frame in
                DisplayImageSlot(
                    id: attachment.id,
                    frame: frame,
                    source: .key(attachment.imageKey),
                    contentMode: contentMode,
                    placeholderColor: .surfaceBackground,
                    cornerRadius: 12,
                    borderWidth: 1,
                    borderColor: .surfaceBorder,
                    dynamicRange: .constrainedHigh)
            }
            return (layout.height, .imageAttachments(slots))
        }
    }

    static func prose(
        _ blocks: [MarkdownBlock], width: CGFloat, style: TranscriptStyle, color: TextColor = .primary,
        alignsRTLToWidth: Bool = true, previous: PreparedText? = nil
    ) -> TextLayout {
        proseWithDecorations(
            blocks, width: width, style: style, color: color, alignsRTLToWidth: alignsRTLToWidth, previous: previous
        ).layout
    }

    static func proseWithDecorations(
        _ blocks: [MarkdownBlock], width: CGFloat, style: TranscriptStyle, color: TextColor = .primary,
        alignsRTLToWidth: Bool = true, previous: PreparedText? = nil
    ) -> (layout: TextLayout, decorations: MarkdownTextDecorations) {
        let built = AttributedTextBuilder.buildWithDecorations(blocks, style: style, color: color)
        let layout = TextLayoutEngine.layout(
            built.text, width: width,
            options: TextLayoutOptions(lineSpacing: style.lineSpacing, alignsRTLToWidth: alignsRTLToWidth),
            previous: previous)
        return (layout, built.decorations)
    }

    private static func plain(
        _ text: String, role: TranscriptStyle.FontRole, color: TextColor, width: CGFloat, style: TranscriptStyle
    ) -> TextLayout {
        TextLayoutEngine.layout(
            AttributedTextBuilder.plain(text, role: role, color: color, style: style), width: width,
            options: TextLayoutOptions(lineSpacing: style.lineSpacing))
    }
}

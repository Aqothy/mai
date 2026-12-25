import AquaDisplay
import AquaText
import CoreGraphics
import Foundation
import SwiftWords

/// A row's height before its layout lands, from its kind and precomputed text
/// size (`TranscriptRow.metrics`) at the column width — strictly O(1), never
/// scanning text on the main thread.
nonisolated enum HeightEstimator {
    static func estimate(_ row: TranscriptRow, width: CGFloat, style: TranscriptStyle) -> CGFloat {
        estimate(row.kind, metrics: row.metrics, width: width, style: style)
    }

    static func estimate(
        _ kind: TranscriptRowKind, metrics: TextMetrics? = nil, width: CGFloat, style: TranscriptStyle
    ) -> CGFloat {
        let body = style.font(.body)
        let lineHeight = body.lineHeight + style.lineSpacing
        let characterWidth = body.pointSize * 0.52
        let perLine = Double(max(12, width / characterWidth))
        let metrics = metrics ?? TextMetrics(kind)
        let height: CGFloat
        switch kind {
        case .markdownBlock(let block, let position):
            let spacing = position.spacingAbove(style) + position.spacingBelow(style)
            switch block {
            case .code, .html, .math:
                height = spacing + CodeLayout.height(lines: metrics.lines, style: style)
            case .table(let table):
                let rows = CGFloat(table.rows.count + 1)
                height =
                    spacing + style.tableToolbarHeight
                    + rows * (lineHeight + 2 * style.tableCellVerticalPadding + 1)
            default:
                height = spacing + CGFloat(metrics.wrappedLines(perLine: perLine)) * lineHeight
            }
        case .userMessage:
            let inner = Double(max(12, (width - 2 * style.bubbleHorizontalPadding) / characterWidth))
            height =
                2 * style.messageVerticalInset + 2 * style.bubbleVerticalPadding
                + blockGaps(metrics, style) + CGFloat(metrics.wrappedLines(perLine: inner)) * lineHeight
        case .thought:
            height = 8 + blockGaps(metrics, style) + CGFloat(metrics.wrappedLines(perLine: perLine)) * lineHeight
        case .pendingMessage:
            height = 2 * style.messageVerticalInset + CGFloat(1 + Double(metrics.bytes) / perLine) * lineHeight
        case .notice:
            height = 36 + CGFloat(1 + Double(metrics.bytes) / perLine) * lineHeight
        case .activity:
            height = 8 + style.font(.callout).lineHeight
        case .working:
            height = 16 + style.font(.callout).lineHeight
        case .turnHeader:
            height = 17 + style.font(.callout).lineHeight
        case .turnActions:
            height = TranscriptAccessoryKind.defaultSize + 6
        case .imageAttachments(let attachments, let isUser):
            height = TranscriptImageAttachment.layoutFrames(
                count: attachments.count, isUser: isUser, width: width
            ).height
        }
        return max(1, ceil(height))
    }

    private static func blockGaps(_ metrics: TextMetrics, _ style: TranscriptStyle) -> CGFloat {
        CGFloat(max(0, metrics.blocks - 1)) * style.blockSpacing
    }
}

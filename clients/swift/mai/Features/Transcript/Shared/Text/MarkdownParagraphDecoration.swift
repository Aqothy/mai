import AquaText
import CoreGraphics
import Foundation

/// Markdown-specific paragraph decorations (quote bars, horizontal rules, and
/// GFM task list checkboxes) drawn in `mai` on top of `AquaText` line geometry.
nonisolated struct MarkdownParagraphDecoration: Equatable, Sendable {
    struct TaskMarker: Equatable, Sendable {
        var x: CGFloat
        var checked: Bool
    }

    var quoteBars: [CGFloat] = []
    var isRule: Bool = false
    var taskMarker: TaskMarker?

    var isEmpty: Bool { quoteBars.isEmpty && !isRule && taskMarker == nil }
}

nonisolated struct MarkdownTextDecorations: Equatable, Sendable {
    struct Rendered: Equatable, Sendable {
        enum Kind: Equatable, Sendable {
            case quoteBar
            case rule
            case taskUnchecked
            case taskChecked
        }

        let kind: Kind
        let rect: CGRect
    }

    var byParagraph: [Int: MarkdownParagraphDecoration] = [:]
    var quoteBarWidth: CGFloat = 3

    static let empty = MarkdownTextDecorations()
    var isEmpty: Bool { byParagraph.isEmpty }

    func renderedDecorations(for layout: TextLayout, lineAt index: Int) -> [Rendered] {
        guard !byParagraph.isEmpty else { return [] }
        let line = layout.lines[index]
        guard let dec = byParagraph[line.paragraphIndex] else { return [] }
        var result: [Rendered] = []
        if !dec.quoteBars.isEmpty {
            let prevBars =
                index > 0
                ? (byParagraph[layout.lines[index - 1].paragraphIndex]?.quoteBars ?? []) : []
            for bar in dec.quoteBars {
                let gap = prevBars.contains(bar) ? line.gapAbove : 0
                result.append(
                    Rendered(
                        kind: .quoteBar,
                        rect: CGRect(
                            x: bar, y: line.top - gap, width: quoteBarWidth, height: line.height + gap)))
            }
        }
        if line.isParagraphStart, let task = dec.taskMarker {
            let size = min(14, max(11, (line.height * 0.68).rounded()))
            result.append(
                Rendered(
                    kind: task.checked ? .taskChecked : .taskUnchecked,
                    rect: CGRect(
                        x: task.x, y: line.top + ((line.height - size) / 2).rounded(), width: size,
                        height: size)))
        }
        if dec.isRule {
            let indent =
                layout.prepared.paragraphs.indices.contains(line.paragraphIndex)
                ? layout.prepared.paragraphs[line.paragraphIndex].styled.firstLineIndent : 0
            result.append(
                Rendered(
                    kind: .rule,
                    rect: CGRect(
                        x: indent, y: (line.top + line.height / 2).rounded(.down),
                        width: max(0, layout.availableWidth - indent), height: 1)))
        }
        return result
    }

    func allRendered(for layout: TextLayout) -> [Rendered] {
        guard !byParagraph.isEmpty else { return [] }
        return layout.lines.indices.flatMap { renderedDecorations(for: layout, lineAt: $0) }
    }

    func draw(
        for layout: TextLayout, at origin: CGPoint, clip: CGRect, palette: TranscriptPalette,
        in context: CGContext
    ) {
        guard !byParagraph.isEmpty else { return }
        let local = clip.offsetBy(dx: -origin.x, dy: -origin.y)
        let visibleIndices = layout.lineIndices(overlapping: local.minY, local.maxY)
        guard !visibleIndices.isEmpty else { return }

        context.saveGState()
        context.translateBy(x: origin.x, y: origin.y)
        for lineIndex in visibleIndices {
            for dec in renderedDecorations(for: layout, lineAt: lineIndex) where dec.rect.intersects(local) {
                switch dec.kind {
                case .quoteBar:
                    context.setFillColor(palette.tertiary)
                    context.fill(dec.rect)
                case .rule:
                    context.setFillColor(palette.separator)
                    context.fill(dec.rect)
                case .taskUnchecked:
                    let box = dec.rect.insetBy(dx: 0.75, dy: 0.75)
                    context.setStrokeColor(palette.secondary)
                    context.setLineWidth(1.25)
                    context.addPath(CGPath(roundedRect: box, cornerWidth: 3, cornerHeight: 3, transform: nil))
                    context.strokePath()
                case .taskChecked:
                    let box = dec.rect.insetBy(dx: 0.75, dy: 0.75)
                    let boxPath = CGPath(roundedRect: box, cornerWidth: 3, cornerHeight: 3, transform: nil)
                    context.setFillColor(palette.inlineCodeBackground)
                    context.addPath(boxPath)
                    context.fillPath()
                    context.setStrokeColor(palette.primary)
                    context.setLineWidth(1.25)
                    context.addPath(boxPath)
                    context.strokePath()
                    context.setLineWidth(1.6)
                    context.setLineCap(.round)
                    context.setLineJoin(.round)
                    let r = dec.rect
                    context.beginPath()
                    context.move(to: CGPoint(x: r.minX + r.width * 0.25, y: r.minY + r.height * 0.52))
                    context.addLine(to: CGPoint(x: r.minX + r.width * 0.43, y: r.minY + r.height * 0.70))
                    context.addLine(to: CGPoint(x: r.minX + r.width * 0.75, y: r.minY + r.height * 0.30))
                    context.strokePath()
                }
            }
        }
        context.restoreGState()
    }

    static func unchangedHeight(
        before: TextLayout, beforeDecorations: MarkdownTextDecorations,
        after: TextLayout, afterDecorations: MarkdownTextDecorations
    ) -> CGFloat {
        let base = TextDiff.unchangedHeight(before, after)
        guard !beforeDecorations.isEmpty || !afterDecorations.isEmpty else { return base }
        if beforeDecorations.quoteBarWidth != afterDecorations.quoteBarWidth { return 0 }
        let shared = min(before.lines.count, after.lines.count)
        let margin: CGFloat = 2
        var limit = base
        for index in 0..<shared {
            let old = before.lines[index]
            let new = after.lines[index]
            if min(old.top, new.top) >= limit { break }
            let oldDec = beforeDecorations.byParagraph[old.paragraphIndex]
            let newDec = afterDecorations.byParagraph[new.paragraphIndex]
            if oldDec != newDec || (oldDec?.isRule == true && before.availableWidth != after.availableWidth) {
                limit = min(limit, max(0, min(old.top, new.top) - max(margin, max(old.gapAbove, new.gapAbove))))
                break
            }
        }
        if before.lines.count != after.lines.count {
            let extra = shared < before.lines.count ? before.lines[shared] : after.lines[shared]
            limit = min(limit, max(0, extra.top - max(margin, extra.gapAbove)))
        }
        return limit
    }
}

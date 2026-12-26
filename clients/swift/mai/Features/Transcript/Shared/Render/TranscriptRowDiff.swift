import AquaText
import CoreGraphics
import Foundation

nonisolated enum TranscriptRowDiff {
    static func unchangedHeight(_ old: RowContentLayout, _ new: RowContentLayout) -> CGFloat {
        switch (old, new) {
        case (
            .text(let before, let oldOrigin, let oldDecs),
            .text(let after, let newOrigin, let newDecs)
        ) where oldOrigin == newOrigin:
            return oldOrigin.y
                + MarkdownTextDecorations.unchangedHeight(
                    before: before, beforeDecorations: oldDecs, after: after, afterDecorations: newDecs)
        case (.code(let before, let oldFrame), .code(let after, let newFrame))
        where oldFrame.origin == newFrame.origin
            && before.bodyOrigin == after.bodyOrigin
            && (oldFrame.width == newFrame.width
                || (before.bodyOrigin.x + before.bodySize.width <= min(oldFrame.width, newFrame.width)
                    && before.bodyOrigin.x + before.label.size.width <= min(oldFrame.width, newFrame.width)))
            && before.colorsAreDark == after.colorsAreDark && before.headerHeight == after.headerHeight
            && before.labelTop == after.labelTop && TextDiff.unchangedHeight(before.label, after.label) == .infinity:
            let bodyY = oldFrame.minY + before.bodyOrigin.y + before.unchangedBodyHeight(comparedTo: after)
            return oldFrame.height == newFrame.height ? bodyY : min(bodyY, min(oldFrame.maxY, newFrame.maxY))
        case (.codeBody(let before), .codeBody(let after))
        where before.bodyOrigin == after.bodyOrigin && before.colorsAreDark == after.colorsAreDark:
            return before.unchangedBodyHeight(comparedTo: after)
        case (.table(let before, let oldFrame), .table(let after, let newFrame))
        where oldFrame.origin == newFrame.origin
            && (oldFrame.width == newFrame.width || before.gridSize.width <= min(oldFrame.width, newFrame.width))
            && before.toolbarHeight == after.toolbarHeight:
            return oldFrame.minY + before.toolbarHeight + unchangedTableHeight(before, after)
        case (.tableBody(let before), .tableBody(let after)):
            return unchangedTableHeight(before, after)
        default:
            return 0
        }
    }

    private static func unchangedTableHeight(_ before: TableLayout, _ after: TableLayout) -> CGFloat {
        guard before.gridSize.width == after.gridSize.width else { return 0 }
        var lowest = CGFloat.infinity
        let shared = min(before.cells.count, after.cells.count)
        for index in 0..<shared {
            let old = before.cells[index]
            let new = after.cells[index]
            if old.row != new.row || old.column != new.column || old.origin != new.origin || old.box != new.box
                || TextDiff.unchangedHeight(old.layout, new.layout) != .infinity
            {
                lowest = min(lowest, min(old.box.minY, new.box.minY))
                break
            }
        }
        if lowest == .infinity {
            if shared < before.cells.count { lowest = min(lowest, before.cells[shared].box.minY) }
            if shared < after.cells.count { lowest = min(lowest, after.cells[shared].box.minY) }
        }
        let sharedDividers = min(before.dividers.count, after.dividers.count)
        var dividerDiff = sharedDividers
        for index in 0..<sharedDividers where before.dividers[index] != after.dividers[index] {
            dividerDiff = index
            break
        }
        if dividerDiff < sharedDividers || before.dividers.count != after.dividers.count {
            for index in dividerDiff..<before.dividers.count { lowest = min(lowest, before.dividers[index].minY - 1) }
            for index in dividerDiff..<after.dividers.count { lowest = min(lowest, after.dividers[index].minY - 1) }
        }
        if before.gridSize.height != after.gridSize.height {
            lowest = min(lowest, min(before.gridSize.height, after.gridSize.height))
        }
        return lowest == .infinity ? .infinity : max(0, lowest)
    }
}

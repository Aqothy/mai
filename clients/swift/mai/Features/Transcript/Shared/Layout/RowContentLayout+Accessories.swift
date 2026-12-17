import AquaDisplay
import AquaText
import CoreGraphics
import Foundation

nonisolated extension RowContentLayout {
    func overlaySlots() -> [DisplayOverlaySlot] {
        let size = TranscriptAccessoryKind.defaultSize
        switch self {
        case .code(let code, let frame):
            let lineCenter = frame.minY + code.labelTop + code.label.size.height / 2
            let kind = TranscriptAccessoryKind.copy(code.code, label: "Copy code")
            return [
                DisplayOverlaySlot(
                    id: "copy-code",
                    reuseIdentifier: kind.reuseIdentifier,
                    frame: CGRect(
                        x: frame.maxX - code.bodyOrigin.x + 4 - size, y: (lineCenter - size / 2).rounded(),
                        width: size, height: size),
                    payload: kind)
            ]
        case .table(let table, let frame):
            let kind = TranscriptAccessoryKind.copy(selectableString, label: "Copy table")
            return [
                DisplayOverlaySlot(
                    id: "copy-table",
                    reuseIdentifier: kind.reuseIdentifier,
                    frame: CGRect(
                        x: frame.maxX - size, y: frame.minY + ((table.toolbarHeight - size) / 2).rounded(),
                        width: size, height: size),
                    payload: kind)
            ]
        case .actions(let turnID, let hasReply, let origin):
            var slots: [DisplayOverlaySlot] = []
            var x = origin.x
            if hasReply {
                let copyKind = TranscriptAccessoryKind.lazyCopy(id: turnID, label: "Copy reply")
                slots.append(
                    DisplayOverlaySlot(
                        id: "copy-reply-\(turnID)",
                        reuseIdentifier: copyKind.reuseIdentifier,
                        frame: CGRect(x: x, y: origin.y, width: size, height: size),
                        payload: copyKind))
                x += size + 4
            }
            let menuKind = TranscriptAccessoryKind.menu(
                id: turnID, symbol: "arrow.triangle.branch", label: "Fork from this turn")
            slots.append(
                DisplayOverlaySlot(
                    id: "fork-\(turnID)",
                    reuseIdentifier: menuKind.reuseIdentifier,
                    frame: CGRect(x: x, y: origin.y, width: size, height: size),
                    payload: menuKind))
            return slots
        default:
            return []
        }
    }
}

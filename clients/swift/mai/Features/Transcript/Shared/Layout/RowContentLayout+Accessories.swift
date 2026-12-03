import AquaDisplay
import AquaText
import CoreGraphics
import Foundation

nonisolated extension RowContentLayout {
    func accessories() -> [CanvasAccessory] {
        let size = CanvasAccessory.defaultSize
        switch self {
        case .code(let code, let frame):
            let lineCenter = frame.minY + code.labelTop + code.label.size.height / 2
            return [
                CanvasAccessory(
                    kind: .copy(text: code.code, label: "Copy code"),
                    frame: CGRect(
                        x: frame.maxX - code.bodyOrigin.x + 4 - size, y: (lineCenter - size / 2).rounded(),
                        width: size, height: size))
            ]
        case .table(let table, let frame):
            return [
                CanvasAccessory(
                    kind: .copy(text: selectableString, label: "Copy table"),
                    frame: CGRect(
                        x: frame.maxX - size, y: frame.minY + ((table.toolbarHeight - size) / 2).rounded(),
                        width: size, height: size))
            ]
        case .actions(let turnID, let hasReply, let origin):
            var accessories: [CanvasAccessory] = []
            var x = origin.x
            if hasReply {
                accessories.append(
                    CanvasAccessory(
                        kind: .lazyCopy(id: turnID, label: "Copy reply"),
                        frame: CGRect(x: x, y: origin.y, width: size, height: size)))
                x += size + 4
            }
            accessories.append(
                CanvasAccessory(
                    kind: .menu(id: turnID, systemImage: "arrow.triangle.branch", label: "Fork from this turn"),
                    frame: CGRect(x: x, y: origin.y, width: size, height: size)))
            return accessories
        default:
            return []
        }
    }
}

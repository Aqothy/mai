import AquaDisplay
import CoreGraphics
import Foundation

#if os(macOS)
    import AppKit
#else
    import UIKit
#endif

nonisolated enum TranscriptAccessoryKind: Equatable, Sendable {
    case copy(String, label: String)
    case lazyCopy(id: String, label: String)
    case menu(id: String, symbol: String, label: String)

    static let defaultSize: CGFloat = 24

    var reuseIdentifier: String {
        switch self {
        case .copy, .lazyCopy: "transcript.copy"
        case .menu(_, let symbol, _): "transcript.menu.\(symbol)"
        }
    }
}

struct TranscriptMenu {
    struct Item {
        let title: String
        let systemImage: String?
        let action: (@MainActor () -> Void)?
        let children: [Item]

        init(
            title: String,
            systemImage: String? = nil,
            action: (@MainActor () -> Void)? = nil,
            children: [Item] = []
        ) {
            self.title = title
            self.systemImage = systemImage
            self.action = action
            self.children = children
        }
    }

    let items: [Item]
}

@MainActor
final class TranscriptOverlayProvider: DisplayOverlayProvider {
    var onResolveCopy: ((String) -> String)?
    var menuProvider: ((String) -> TranscriptMenu?)?

    func makeOverlayView(reuseIdentifier: String) -> DisplayPlatformView {
        #if os(macOS)
            TranscriptAccessoryButton()
        #else
            TranscriptAccessoryControl()
        #endif
    }

    func configureOverlayView(_ view: DisplayPlatformView, for slot: DisplayOverlaySlot) {
        guard let kind = slot.payload as? TranscriptAccessoryKind else { return }
        #if os(macOS)
            guard let button = view as? TranscriptAccessoryButton else { return }
            if case .menu = kind {
                button.isHidden = menuProvider == nil
            } else {
                button.isHidden = false
            }
            button.show(kind)
            button.onResolveCopy = { [weak self] id in self?.onResolveCopy?(id) ?? "" }
            button.onMenu = { [weak self] id, anchor in
                guard let menu = self?.menuProvider?(id) else { return }
                NSMenu(menu).popUp(
                    positioning: nil, at: NSPoint(x: 0, y: anchor.bounds.maxY + 2), in: anchor)
            }
        #else
            guard let control = view as? TranscriptAccessoryControl else { return }
            if case .menu = kind {
                control.isHidden = menuProvider == nil
            } else {
                control.isHidden = false
            }
            control.show(
                kind,
                resolveCopy: { [weak self] id in self?.onResolveCopy?(id) ?? "" },
                menuProvider: { [weak self] id in self?.menuProvider?(id) })
        #endif
    }

    func prepareOverlayViewForReuse(_ view: DisplayPlatformView, reuseIdentifier: String) {
        #if os(macOS)
            (view as? TranscriptAccessoryButton)?.resetForReuse()
        #else
            (view as? TranscriptAccessoryControl)?.resetForReuse()
        #endif
    }
}

#if os(macOS)
    @MainActor
    private final class TranscriptMenuActionTarget: NSObject {
        private let handler: @MainActor () -> Void

        init(_ handler: @escaping @MainActor () -> Void) {
            self.handler = handler
        }

        @objc func run(_ sender: Any?) {
            handler()
        }
    }

    @MainActor
    extension NSMenu {
        convenience init(_ menu: TranscriptMenu) {
            self.init()
            for item in menu.items { addItem(Self.item(item)) }
        }

        private static func item(_ item: TranscriptMenu.Item) -> NSMenuItem {
            let menuItem = NSMenuItem(title: item.title, action: nil, keyEquivalent: "")
            if let image = item.systemImage {
                menuItem.image = NSImage(systemSymbolName: image, accessibilityDescription: nil)
            }
            if let handler = item.action {
                let action = TranscriptMenuActionTarget(handler)
                menuItem.target = action
                menuItem.action = #selector(TranscriptMenuActionTarget.run(_:))
                menuItem.representedObject = action
            }
            if !item.children.isEmpty {
                let submenu = NSMenu()
                for child in item.children { submenu.addItem(Self.item(child)) }
                menuItem.submenu = submenu
            }
            return menuItem
        }
    }
#else
    @MainActor
    extension UIMenu {
        static func elements(of menu: TranscriptMenu) -> [UIMenuElement] {
            menu.items.map(element(_:))
        }

        private static func element(_ item: TranscriptMenu.Item) -> UIMenuElement {
            let image = item.systemImage.flatMap { UIImage(systemName: $0) }
            if !item.children.isEmpty {
                return UIMenu(
                    title: item.title, image: image, children: item.children.map(element(_:)))
            }
            let action = item.action
            return UIAction(title: item.title, image: image) { _ in action?() }
        }
    }
#endif

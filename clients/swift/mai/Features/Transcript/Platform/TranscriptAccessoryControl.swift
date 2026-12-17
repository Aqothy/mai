#if os(iOS)
    import UIKit

    final class TranscriptAccessoryControl: UIButton {
        private static var symbolCache: [String: UIImage] = [:]

        private static func symbolImage(_ name: String) -> UIImage? {
            if let cached = symbolCache[name] { return cached }
            guard let img = UIImage(systemName: name) else { return nil }
            symbolCache[name] = img
            return img
        }

        private(set) var accessory: TranscriptAccessoryKind?
        private var resolveCopy: ((String) -> String)?
        private var resetTask: Task<Void, Never>?
        private var shown: (symbol: String, label: String)?

        init() {
            super.init(frame: .zero)
            var configuration = UIButton.Configuration.plain()
            configuration.preferredSymbolConfigurationForImage = UIImage.SymbolConfiguration(
                textStyle: .caption1)
            configuration.baseForegroundColor = .secondaryLabel
            self.configuration = configuration
            addAction(UIAction { [weak self] _ in self?.press() }, for: .primaryActionTriggered)
        }

        @available(*, unavailable)
        required init?(coder: NSCoder) {
            fatalError("init(coder:) has not been implemented")
        }

        override func point(inside point: CGPoint, with event: UIEvent?) -> Bool {
            bounds.insetBy(dx: -8, dy: -8).contains(point)
        }

        func show(
            _ accessory: TranscriptAccessoryKind,
            resolveCopy: @escaping (String) -> String,
            menuProvider: @escaping (String) -> TranscriptMenu?
        ) {
            self.resolveCopy = resolveCopy
            guard accessory != self.accessory else { return }
            let wasCopy = Self.isCopyAction(self.accessory)
            self.accessory = accessory
            if resetTask == nil { showCopied(false) }
            if Self.isCopyAction(accessory), wasCopy { return }
            if case .menu(let id, _, _) = accessory {
                menu = UIMenu(children: [
                    UIDeferredMenuElement.uncached { completion in
                        completion(menuProvider(id).map(UIMenu.elements(of:)) ?? [])
                    }
                ])
                showsMenuAsPrimaryAction = true
            } else {
                menu = nil
                showsMenuAsPrimaryAction = false
            }
        }

        private static func isCopyAction(_ kind: TranscriptAccessoryKind?) -> Bool {
            switch kind {
            case .copy, .lazyCopy: true
            case .menu, nil: false
            }
        }

        func resetForReuse() {
            accessory = nil
            resolveCopy = nil
            resetTask?.cancel()
            resetTask = nil
            menu = nil
        }

        private func press() {
            guard let accessory else { return }
            switch accessory {
            case .copy(let value, _):
                guard !value.isEmpty else { return }
                copyToPasteboard(value)
            case .lazyCopy(let id, _):
                guard let value = resolveCopy?(id), !value.isEmpty else { return }
                copyToPasteboard(value)
            case .menu:
                return
            }
        }

        private func copyToPasteboard(_ text: String) {
            UIPasteboard.general.string = text
            showCopied(true)
            resetTask?.cancel()
            resetTask = Task { [weak self] in
                try? await Task.sleep(for: .seconds(1.5))
                guard !Task.isCancelled else { return }
                self?.resetTask = nil
                self?.showCopied(false)
            }
        }

        private func showCopied(_ copied: Bool) {
            let (symbol, label): (String, String) =
                switch accessory {
                case .copy(_, let label), .lazyCopy(_, let label):
                    copied ? ("checkmark", "Copied") : ("square.on.square", label)
                case .menu(_, let symbol, let label):
                    (symbol, label)
                case nil:
                    ("square.on.square", "")
                }
            guard shown?.symbol != symbol || shown?.label != label else { return }
            if shown?.symbol != symbol { configuration?.image = Self.symbolImage(symbol) }
            shown = (symbol, label)
            accessibilityLabel = label
        }
    }
#endif

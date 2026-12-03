#if os(macOS)
    import AppKit
    import AquaDisplay
    import AquaText
    import CoreGraphics
    import Foundation
    import Testing

    @testable import mai

    @MainActor
    struct TranscriptMacSelectionTests {
        private struct Fixture {
            let window: NSWindow
            let document: CanvasDocumentView
            let controller: TranscriptController

            func close() {
                window.contentView = nil
                window.close()
            }
        }

        private func make() -> Fixture {
            var configuration = TranscriptController.defaultConfiguration
            configuration.concurrency = 1
            let controller = TranscriptController(configuration: configuration)
            let scroll = NSScrollView(frame: NSRect(x: 0, y: 0, width: 600, height: 400))
            scroll.hasVerticalScroller = false
            scroll.automaticallyAdjustsContentInsets = false
            let document = CanvasDocumentView(controller: controller.canvas)
            scroll.documentView = document
            let window = NSWindow(
                contentRect: scroll.frame, styleMask: [.borderless], backing: .buffered, defer: false)
            window.isReleasedWhenClosed = false
            window.contentView = scroll
            let blocks: [MarkdownBlock] = [
                .paragraph([MarkdownInline(text: "Alpha one two three")]),
                .paragraph([MarkdownInline(text: "Beta four five six")]),
            ]
            let rows = blocks.indices.map { index in
                TranscriptRow(
                    id: "m#\(index)", sourceID: "m", kind: .markdownBlock(blocks[index], .of(index, in: blocks)),
                    messageID: "m", role: .assistant)
            }
            controller.setRows(rows, measuredHeights: ["m#0": 60, "m#1": 60])
            for (index, row) in controller.rows.enumerated() {
                let entry = RowLayoutBuilder.entry(
                    rowID: row.id, kind: row.kind, key: controller.canvas.currentKey(forItemAt: index),
                    style: controller.style)
                controller.canvas.storePreparedItem(entry)
            }
            controller.setHeights(
                Dictionary(uniqueKeysWithValues: controller.canvas.preparedItems.map { ($0.key, $0.value.height) }))
            controller.canvas.alignInitialIfPossible()
            document.layoutSubtreeIfNeeded()
            return Fixture(window: window, document: document, controller: controller)
        }

        private func point(_ fixture: Fixture, row index: Int, fraction: CGFloat) -> NSPoint {
            let controller = fixture.controller
            guard let entry = controller.canvas.preparedEntry(forItemAt: index),
                let selectable = entry.content as? any SelectablePreparedItem,
                let segment = selectable.textSegments.first, let line = segment.layout.lines.first
            else { return .zero }
            let columnX = max(0, ((fixture.document.bounds.width - controller.columnWidth) / 2).rounded(.down))
            let documentPoint = NSPoint(
                x: columnX + segment.origin.x + line.x + line.width * fraction,
                y: controller.canvas.layout.offset(at: index) + segment.origin.y + line.top + line.height / 2)
            return fixture.document.convert(documentPoint, to: nil)
        }

        private func event(_ type: NSEvent.EventType, _ window: NSWindow, at point: NSPoint, clicks: Int = 1) -> NSEvent {
            NSEvent.mouseEvent(
                with: type, location: point, modifierFlags: [], timestamp: ProcessInfo.processInfo.systemUptime,
                windowNumber: window.windowNumber, context: nil, eventNumber: 0, clickCount: clicks, pressure: 1)!
        }

        private func click(_ fixture: Fixture, down: NSEvent, then rest: [NSEvent]) {
            for event in rest { NSApp.postEvent(event, atStart: false) }
            fixture.document.mouseDown(with: down)
        }

        @Test func aDragSelectsAcrossRows() {
            let fixture = make()
            defer { fixture.close() }
            let start = point(fixture, row: 0, fraction: 0.3)
            let end = point(fixture, row: 1, fraction: 0.5)
            click(
                fixture, down: event(.leftMouseDown, fixture.window, at: start),
                then: [
                    event(.leftMouseDragged, fixture.window, at: end), event(.leftMouseUp, fixture.window, at: end),
                ])
            let text = fixture.controller.selectedText()
            #expect(text.contains("two three\nBeta"))
            #expect(fixture.controller.canvas.selectedRange(inItemAt: 0) != nil)
            #expect(fixture.controller.canvas.selectedRange(inItemAt: 1) != nil)
        }

        @Test func aDoubleClickSelectsAWordAndAClickClearsIt() {
            let fixture = make()
            defer { fixture.close() }
            let word = point(fixture, row: 1, fraction: 0.35)
            click(
                fixture, down: event(.leftMouseDown, fixture.window, at: word, clicks: 2),
                then: [event(.leftMouseUp, fixture.window, at: word, clicks: 2)])
            #expect(["four", "five"].contains(fixture.controller.selectedText()))

            click(
                fixture, down: event(.leftMouseDown, fixture.window, at: word),
                then: [event(.leftMouseUp, fixture.window, at: word)])
            #expect(fixture.controller.selection == nil)
        }

        @Test func aClickThatWobblesStillClearsTheSelection() {
            let fixture = make()
            defer { fixture.close() }
            let word = point(fixture, row: 1, fraction: 0.35)
            click(
                fixture, down: event(.leftMouseDown, fixture.window, at: word, clicks: 2),
                then: [event(.leftMouseUp, fixture.window, at: word, clicks: 2)])
            #expect(fixture.controller.selection != nil)
            guard let entry = fixture.controller.canvas.preparedEntry(forItemAt: 0),
                let selectable = entry.content as? any SelectablePreparedItem,
                let textLayout = selectable.textSegments.first?.layout,
                let line = textLayout.lines.first
            else { return }
            let carets = textLayout.caretOffsets(forLineAt: 0)
            let start = point(fixture, row: 0, fraction: 0)
            let x = start.x - line.x + (carets[2] + carets[3]) / 2
            let down = NSPoint(x: x - 0.75, y: start.y)
            let up = NSPoint(x: x + 0.75, y: start.y)
            click(
                fixture, down: event(.leftMouseDown, fixture.window, at: down),
                then: [event(.leftMouseDragged, fixture.window, at: up), event(.leftMouseUp, fixture.window, at: up)])
            #expect(fixture.controller.selection == nil)
        }

        @Test func clearingTheRowsUnmountsThem() {
            let fixture = make()
            defer { fixture.close() }
            func itemLayers() -> [CanvasItemLayer] {
                fixture.document.subviews.first?.layer?.sublayers?.compactMap { $0 as? CanvasItemLayer } ?? []
            }
            fixture.document.needsLayout = true
            fixture.document.layoutSubtreeIfNeeded()
            #expect(!itemLayers().isEmpty)
            fixture.controller.setRows([])
            fixture.document.layoutSubtreeIfNeeded()
            #expect(itemLayers().isEmpty)
        }

        @Test func rightClickUsesStrictHitTestAndOffersLinkActions() throws {
            let fixture = make()
            defer { fixture.close() }
            let url = try #require(URL(string: "https://example.com/docs"))
            let linkBlock = MarkdownBlock.paragraph([
                MarkdownInline(text: "Visit "),
                MarkdownInline(text: "docs", style: [], link: url),
                MarkdownInline(text: " now"),
            ])
            let rows = [
                TranscriptRow(
                    id: "m#0", sourceID: "m", kind: .markdownBlock(linkBlock, .single),
                    messageID: "m", role: .assistant),
                TranscriptRow(id: "actions|t", kind: .turnActions(turnID: "t", hasReply: true)),
            ]
            fixture.controller.setRows(rows, measuredHeights: ["m#0": 60, "actions|t": 40])
            for (index, row) in fixture.controller.rows.enumerated() {
                fixture.controller.canvas.storePreparedItem(
                    RowLayoutBuilder.entry(
                        rowID: row.id, kind: row.kind, key: fixture.controller.canvas.currentKey(forItemAt: index),
                        style: fixture.controller.style))
            }
            fixture.controller.setHeights(
                Dictionary(uniqueKeysWithValues: fixture.controller.canvas.preparedItems.map { ($0.key, $0.value.height) }))
            fixture.document.layoutSubtreeIfNeeded()

            let chromePoint = fixture.document.convert(
                NSPoint(x: 100, y: fixture.controller.canvas.layout.offset(at: 1) + 15), to: nil)
            let chromeMenu = fixture.document.menu(for: event(.rightMouseDown, fixture.window, at: chromePoint))
            #expect(chromeMenu == nil)
            #expect(fixture.controller.selection == nil)

            let linkPoint = point(fixture, row: 0, fraction: 0.52)
            let linkMenu = try #require(fixture.document.menu(for: event(.rightMouseDown, fixture.window, at: linkPoint)))
            let titles = linkMenu.items.map(\.title)
            #expect(titles.contains("Open Link"))
            #expect(titles.contains("Copy Link"))
            #expect(titles.contains("Copy"))
            #expect(titles.contains("Look Up"))

            fixture.controller.setSelection(
                CanvasSelection(
                    anchor: TextPosition(itemID: "m#0", offset: 0),
                    focus: TextPosition(itemID: "m#0", offset: 14)))
            let endPoint = point(fixture, row: 0, fraction: 0.99)
            _ = fixture.document.menu(for: event(.rightMouseDown, fixture.window, at: endPoint))
            #expect(fixture.controller.selectedText() == "Visit docs now")
        }

        @Test func selectionInfoServicesAndKeyboardNavigation() throws {
            let fixture = make()
            defer { fixture.close() }
            let legacyStringType = NSPasteboard.PasteboardType("NSStringPboardType")
            #expect(fixture.document.selectionAnchorRect.isNull)
            #expect(fixture.document.validRequestor(forSendType: legacyStringType, returnType: nil) == nil)

            let word = point(fixture, row: 0, fraction: 0.1)
            click(
                fixture, down: event(.leftMouseDown, fixture.window, at: word, clicks: 2),
                then: [event(.leftMouseUp, fixture.window, at: word, clicks: 2)])
            #expect(!fixture.document.selectionAnchorRect.isNull)
            #expect(fixture.document.validRequestor(forSendType: legacyStringType, returnType: nil) != nil)
            let pasteboard = NSPasteboard.withUniqueName()
            defer { pasteboard.releaseGlobally() }
            #expect(fixture.document.writeSelection(to: pasteboard, types: [legacyStringType]))
            #expect(pasteboard.string(forType: .string) == fixture.controller.selectedText())

            let esc = try #require(
                NSEvent.keyEvent(
                    with: .keyDown, location: .zero, modifierFlags: [],
                    timestamp: ProcessInfo.processInfo.systemUptime, windowNumber: fixture.window.windowNumber,
                    context: nil, characters: "\u{1B}", charactersIgnoringModifiers: "\u{1B}",
                    isARepeat: false, keyCode: 53))
            fixture.document.keyDown(with: esc)
            #expect(fixture.controller.selection == nil)
        }
    }
#endif

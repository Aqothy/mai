@testable import AquaDisplay
import Foundation
import SwiftWords
import Testing

@testable import mai

/// Copy reads like Chrome copying the same Markdown rendered as HTML: a blank line after a
/// paragraph, one line break after a heading, a list item, or code.
@MainActor
struct TranscriptCopyTextTests {
    private let reply = """
        # Title

        Intro paragraph.

        - tight one
        - tight two

        1. loose one

        2. loose two

        ```swift
        let x = 1
        ```

        Done.
        """

    private let copied =
        "Title\nIntro paragraph.\n\n•  tight one\n•  tight two\n1. loose one\n\n2. loose two\n\nlet x = 1\nDone."

    private func controller(_ rows: [TranscriptRow]) -> TranscriptController {
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        controller.setRows(rows, measuredHeights: Dictionary(uniqueKeysWithValues: rows.map { ($0.id, 40) }))
        return controller
    }

    @Test func aReplyCopiesWithBlankLinesBetweenParagraphs() throws {
        let message = TranscriptMessage(kind: .assistant, turnID: "t", ref: "a")
        let rows = message.rows(from: MarkdownParser.blocks(from: reply))
        let controller = controller(rows)
        controller.selectAll()
        #expect(controller.selectedText() == copied)

        // Part of a loose list keeps its blank line; selection offsets are unaffected.
        let list = try #require(rows.first { if case .markdownBlock(.list(let l), _) = $0.kind { !l.isTight } else { false } })
        let index = try #require(controller.canvas.index(forItemID: list.id))
        let length = try #require(controller.canvas.selectableLength(ofItemAt: index))
        controller.setSelection(
            DisplaySelection(
                anchor: TextPosition(itemID: list.id, offset: 3), focus: TextPosition(itemID: list.id, offset: length)))
        #expect(controller.selectedText() == "loose one\n\n2. loose two")
        #expect(controller.canvas.text(from: TextPosition(itemID: list.id, offset: 3), to: TextPosition(itemID: list.id, offset: length))
            == "loose one\n2. loose two")
    }

    @Test func anUnparsedReplyCopiesTheSameAsItsRows() {
        let message = TranscriptMessage(kind: .assistant, turnID: "t", ref: "a")
        let pending = TranscriptRow(
            id: message.pendingRowID, sourceID: message.id, kind: .pendingMessage(message, source: reply),
            messageID: message.id, role: .assistant)
        let controller = controller([pending])
        controller.selectAll()
        #expect(controller.selectedText() == copied)
    }

    @Test func aUserMessageSetsItsParagraphsApart() {
        let user = TranscriptRow(
            id: "user|t|u", sourceID: "t|u",
            kind: .userMessage([.paragraph([MarkdownInline(text: "First")]), .paragraph([MarkdownInline(text: "Second")])]),
            messageID: "t|u", role: .user)
        let code = TranscriptRow(
            id: "t|a#0", sourceID: "t|a", kind: .markdownBlock(.code(language: nil, code: "x"), .single),
            messageID: "t|a", role: .assistant)
        let controller = controller([user, code])
        controller.selectAll()
        #expect(controller.selectedText() == "First\n\nSecond\n\nx")
    }

    /// Rows around a reply that start or end with something other than a paragraph.
    private func rowsAroundAReply(_ reply: [TranscriptRow]) -> [TranscriptRow] {
        let user = TranscriptRow(
            id: "user|t|u", sourceID: "t|u",
            kind: .userMessage([.paragraph([MarkdownInline(text: "hi")]), .code(language: nil, code: "x")]),
            messageID: "t|u", role: .user)
        let next = TranscriptRow(
            id: "user|t2|u", sourceID: "t2|u", kind: .userMessage([.heading(level: 2, [MarkdownInline(text: "Next")])]),
            messageID: "t2|u", role: .user)
        return [user] + reply + [next]
    }

    @Test func aReplyCopiesTheSameBeforeAndAfterItIsParsed() {
        let message = TranscriptMessage(kind: .assistant, turnID: "t", ref: "a")
        let source = "# Title\n\nBody\n\n```\ncode\n```"
        let pending = TranscriptRow(
            id: message.pendingRowID, sourceID: message.id, kind: .pendingMessage(message, source: source),
            messageID: message.id, role: .assistant)
        let unparsed = controller(rowsAroundAReply([pending]))
        let parsed = controller(rowsAroundAReply(message.rows(from: MarkdownParser.blocks(from: source))))
        unparsed.selectAll()
        parsed.selectAll()
        // `<p>hi</p><pre>x</pre><h1>Title</h1><p>Body</p><pre>code</pre><h2>Next</h2>` in Chrome.
        #expect(parsed.selectedText() == "hi\n\nx\nTitle\nBody\n\ncode\nNext")
        #expect(unparsed.selectedText() == parsed.selectedText())
    }
}

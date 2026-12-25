@testable import AquaDisplay
import AquaText
import CoreGraphics
import Foundation
import SwiftWords
import Testing

@testable import mai

/// Rows the builder makes for what the daemon sends: messages between
/// agents with their sender and body, a failed turn's header, the plan.
struct TranscriptRowRegressionTests {
    @Test func interAgentEnvelopePlanAndFailedTurnHeaderRenderCorrectly() {
        let base = Date(timeIntervalSince1970: 1_800_000_000)
        let env = Envelope(
            answers: nil, body: "Please check build logs.", covers: nil, delivery: nil,
            from: "Reviewer", kind: MaidEnvelopeKind.message.rawValue, thread: nil)
        let envEntry = EntryView(
            annotations: nil, at: base, attachments: nil, delivery: nil, detailAvailable: nil,
            envelope: env, kind: MaidItemKind.envelope.rawValue, ref: "env-1", request: nil,
            status: nil, text: nil, title: nil, tool: nil)
        let failedTool = ThreadFixtures.entry(ref: "tool-1", kind: .toolCall, status: .failed, title: "Run tests")
        let answer = ThreadFixtures.entry(ref: "a-1", kind: .assistantMessage, text: "Done.")
        let turn = ThreadFixtures.turn(
            id: "t1", participant: "p", state: .completed, startedAt: base,
            settledAt: base.addingTimeInterval(12), entries: [envEntry, failedTool, answer])
        let plan = [
            PlanEntry(content: "Fix geometry", priority: nil, status: "completed"),
            PlanEntry(content: "Verify benchmarks", priority: nil, status: "pending"),
        ]
        let builder = TranscriptBuilder(
            blocks: { _, _ in nil }, expandedTurnIDs: [], workingPhrase: "Thinking", plan: plan)
        let rows = builder.rows(for: [TranscriptTurn(turn)])

        let envelopeRow = rows.first { $0.id == "notice|t1|env-1" }
        #expect(envelopeRow?.kind == .notice(title: "From Reviewer", text: "Please check build logs."))

        let headerRow = rows.first { $0.id == "header|t1" }
        if case .turnHeader(let header)? = headerRow?.kind {
            #expect(header.title == "Worked for 12s · failed")
        } else {
            Issue.record("expected failed turn header")
        }

        let planRow = rows.first { $0.id == "plan" }
        #expect(planRow?.kind == .notice(title: "Plan", text: "✓ Fix geometry\n○ Verify benchmarks"))
    }

    /// Markdown without a look of its own shows as text, and the text that Copy takes without a layout is the text on
    /// screen.
    @Test func htmlImagesAndFootnotesShowAsText() async {
        let style = await TranscriptStyle.current()
        let source = """
            Press <kbd>K</kbd>, see ![a cat](cat.png) and the note[^1].

            [^1]: From the *manual*.

                Second paragraph.

            <details>more</details>

            - item[^1]

              [^2]: Nested.

            | a[^1] | <br> |
            | --- | --- |
            """
        let blocks = MarkdownParser.blocks(from: source)
        let shown = [
            "Press <kbd>K</kbd>, see ![a cat](cat.png) and the note[1].", "[1] From the manual.\nSecond paragraph.",
            "<details>more</details>", "•  item[1]\n[2] Nested.", "a[1]\t<br>",
        ]
        #expect(blocks.count == shown.count)
        for (index, (block, text)) in zip(blocks, shown).enumerated() {
            let kind = TranscriptRowKind.markdownBlock(block, .of(index, in: blocks))
            let layout = RowLayoutBuilder.prepare(kind, width: 600, style: style).content
            #expect(RowSelectableText.string(for: kind, style: style) == text)
            #expect(RowSelectableText.utf16Length(for: kind) == text.utf16.count)
            #expect(layout.selectableString == text)
        }
        let first = AttributedTextBuilder.build([blocks[0]], style: style)
        #expect(first.runs.filter { $0.style.backgroundColor == .inlineCodeBackground }.count == 3)
    }

    /// `[WIP]: refactor` only defines a link, so it has no blocks, but the message still says something.
    @Test func aMessageThatOnlyDefinesLinksShowsAsWritten() async {
        let style = await TranscriptStyle.current()
        let source = "[WIP]: refactor"
        for kind in [TranscriptMessage.Kind.user, .assistant, .thought] {
            let message = TranscriptMessage(kind: kind, turnID: "t", ref: "a")
            let written = message.rows(from: [.paragraph([MarkdownInline(text: source)])])
            let pending = TranscriptPendingItem(row: message.pendingRow(source: source), message: message, source: source)
            #expect(pending.expand(context: DisplayContext()) as? [TranscriptRow] == written)
            #expect(RowSelectableText.renderedPendingString(message: message, source: source, style: style) == source)
            let streamed = await TranscriptStreamWorker().run(
                .init(
                    messageID: message.id, kind: kind, text: source, isFinished: true, width: 400, style: style,
                    codeColors: [:], isDark: nil))
            #expect(streamed.rows.map(\.kind) == written.map(\.kind))
        }
    }

    /// A model's output must not launch apps or open files.
    @Test func onlyWebAndMailLinksOpen() async throws {
        let blocks = MarkdownParser.blocks(
            from: "[a](javascript:alert(1)) [b](file:///etc) [c](foo/bar) [d]() [e](<https://e.com/a b>) <f@g.com>")
        let text = AttributedTextBuilder.build(blocks, style: await TranscriptStyle.current())
        #expect(text.links.map(\.absoluteString) == ["https://e.com/a%20b", "mailto:f@g.com"])
    }

    /// Live `.reasoning` deltas streamed via `ThreadStore.streamingText` must
    /// flow through `TranscriptController`'s stream pipeline instead of freezing
    /// after the first chunk.
    @Test func reasoningTextDeltasStreamLiveThroughTranscriptController() async throws {
        let base = Date(timeIntervalSince1970: 1_800_000_000)
        let summary = ThreadFixtures.summary(
            id: "synthetic-benchmark-reasoning", title: "Reasoning", cwd: "/tmp",
            agent: ("a", "A"), status: .running, createdAt: base, updatedAt: base)
        let turn = ThreadFixtures.turn(
            id: "t1", participant: summary.participants[0].id, state: .running,
            startedAt: base, settledAt: nil,
            entries: [ThreadFixtures.entry(ref: "r1", kind: .reasoning, text: "First", status: .inProgress)])
        let detail = ThreadFixtures.detail(summary: summary, turns: [turn])
        let store = ThreadStore(previewThreads: [summary], selectedThread: detail)
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        controller.canvas.setViewportWidth(532)
        controller.start(store: store, threadID: detail.id)

        // First delta creates ThreadStreamingText; second delta appends to it
        // without publishing a structural invalidation.
        let delta1 = ThreadEvent(
            delivery: nil, entry: nil, kind: MaidThreadEventKind.text.rawValue,
            participant: nil, plan: nil, request: nil, resolved: nil,
            seq: detail.seq + 1, summary: nil,
            text: TextAppend(entry: "r1", stream: "", text: " thought", turn: "t1"),
            thread: detail.id, turn: nil)
        let delta2 = ThreadEvent(
            delivery: nil, entry: nil, kind: MaidThreadEventKind.text.rawValue,
            participant: nil, plan: nil, request: nil, resolved: nil,
            seq: detail.seq + 2, summary: nil,
            text: TextAppend(entry: "r1", stream: "", text: " keeps streaming", turn: "t1"),
            thread: detail.id, turn: nil)
        store.applySyntheticBenchmarkEvent(delta1)
        try await Task.sleep(for: .milliseconds(20))
        store.applySyntheticBenchmarkEvent(delta2)

        // Tick frames until the stream releases and renders the live thought.
        for _ in 0..<40 {
            controller.frameDidTick()
            try await Task.sleep(for: .milliseconds(5))
            if controller.rows.contains(where: { row in
                if case .thought = row.kind,
                    let idx = controller.canvas.index(forItemID: row.id),
                    controller.canvas.selectableText(ofItemAt: idx)?.contains("keeps streaming") == true
                {
                    return true
                }
                return false
            }) {
                break
            }
        }
        let thoughtIndex = try #require(controller.rows.firstIndex {
            if case .thought = $0.kind { return true }
            return false
        })
        #expect(controller.canvas.selectableText(ofItemAt: thoughtIndex) == "First thought keeps streaming")
    }
}

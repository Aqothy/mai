#if DEBUG
    import CoreGraphics
    import Foundation
    import ImageIO
    import UniformTypeIdentifiers

    /// A deterministic, daemon-free transcript for benchmarking the production
    /// chat timeline (`ChatView` → `ChatTimeline`).
    ///
    ///     -ChatAutoBenchmark scroll -ChatBenchmarkSyntheticTurns 400
    ///
    /// Every turn is a finished agent turn: a user prompt, a thought, a few
    /// tool steps (folded behind the "Worked for" header exactly as in
    /// production), and a rich final answer. Final answers rotate through the
    /// heaviest fixtures — tables, fenced code, long Markdown, essays — so a
    /// sweep realizes the same row shapes that stutter in real chats.
    enum ChatSyntheticBenchmarkThread {
        nonisolated static let title = "Synthetic benchmark transcript"
        nonisolated static let threadID = "synthetic-benchmark-thread"

        static func thread(
            turnCount: Int, identity: String = threadID,
            uniqueAnswers: Bool = UserDefaults.standard.bool(forKey: "ChatBenchmarkUniqueAnswers")
        ) -> ThreadDetail {
            let prefix = identity == threadID ? "synthetic" : identity
            let base = Date(timeIntervalSince1970: 1_800_000_000)
            let summary = ThreadFixtures.summary(
                id: identity,
                title: title,
                cwd: "/Users/example/Project",
                agent: ("synthetic", "Synthetic"),
                createdAt: base,
                updatedAt: base
            )
            var turns: [TurnView] = []
            turns.reserveCapacity(turnCount)

            for turn in 0..<turnCount {
                let turnID = "\(prefix)-turn-\(turn)"
                let startedAt = base.addingTimeInterval(Double(turn) * 120)
                var entries = [
                    ThreadFixtures.entry(ref: "\(turnID)-user", kind: .userMessage, text: userPrompt(turn: turn)),
                    reasoningEntry(turnID: turnID, turn: turn),
                ]
                for step in 0..<3 {
                    entries.append(toolEntry(turnID: turnID, turn: turn, step: step))
                }
                var answer = assistantAnswer(turn: turn)
                if uniqueAnswers {
                    answer = unique(answer, tag: "\(prefix)-\(turn)")
                }
                entries.append(
                    ThreadFixtures.entry(ref: "\(turnID)-assistant", kind: .assistantMessage, text: answer)
                )
                turns.append(
                    ThreadFixtures.turn(
                        id: turnID,
                        participant: summary.participants[0].id,
                        startedAt: startedAt,
                        settledAt: startedAt.addingTimeInterval(42),
                        entries: entries
                    ))
            }
            return ThreadFixtures.detail(summary: summary, turns: turns)
        }

        /// A ~5 MB chat representing a long imported agent session: 40 finished
        /// turns with thoughts, tool steps, ~80 KB unique answers, and ~300 KB
        /// pasted prompts every 13th turn.
        static func largeThread(identity: String = "synthetic-benchmark-5mb") -> ThreadDetail {
            let base = Date(timeIntervalSince1970: 1_800_000_000)
            let summary = ThreadFixtures.summary(
                id: identity, title: title, cwd: "/Users/example/Project", agent: ("synthetic", "Synthetic"),
                createdAt: base, updatedAt: base)
            let fixtures = [
                ChatMarkdownFixtures.longMarkdown, ChatMarkdownFixtures.codeHeavy, ChatMarkdownFixtures.richBlocks,
                ChatMarkdownFixtures.essay(wordCount: 2_000), ChatMarkdownFixtures.componentCatalog,
            ]
            let turns = (0..<40).map { turn -> TurnView in
                let turnID = "\(identity)-turn-\(turn)"
                let startedAt = base.addingTimeInterval(Double(turn) * 120)
                var answer = ""
                var index = turn
                while answer.utf8.count < 80_000 {
                    answer += fixtures[index % fixtures.count] + "\n\n"
                    index += 1
                }
                var prompt = userPrompt(turn: turn)
                if turn % 13 == 5 {
                    let line = "[2026-11-23 22:00:00] INFO worker=3 processed batch_id=987654321 duration_ms=12"
                    prompt += "\n\n" + (0..<3_700).map { "\(line) seq=\($0)" }.joined(separator: "\n")
                }
                var entries = [
                    ThreadFixtures.entry(ref: "\(turnID)-user", kind: .userMessage, text: prompt),
                    ThreadFixtures.entry(
                        ref: "\(turnID)-thought", kind: .reasoning,
                        text: unique(ChatMarkdownFixtures.essay(wordCount: 400), tag: "\(identity)-thought-\(turn)")),
                ]
                for step in 0..<3 { entries.append(toolEntry(turnID: turnID, turn: turn, step: step)) }
                entries.append(
                    ThreadFixtures.entry(
                        ref: "\(turnID)-assistant", kind: .assistantMessage, text: unique(answer, tag: "\(identity)-\(turn)")))
                return ThreadFixtures.turn(
                    id: turnID, participant: summary.participants[0].id, startedAt: startedAt,
                    settledAt: startedAt.addingTimeInterval(42), entries: entries)
            }
            return ThreadFixtures.detail(summary: summary, turns: turns)
        }

        /// Single-fixture threads for Phase 2 Step 1 giant-block measurements
        /// (`-ChatAutoBenchmark giant`).
        static func giantFixtureThreads() -> [(name: String, detail: ThreadDetail)] {
            giantFixtureCatalog().map { ($0.name, $0.build()) }
        }

        private static func giantFixtureCatalog() -> [(name: String, build: () -> ThreadDetail)] {
            let base = Date(timeIntervalSince1970: 1_800_000_000)
            func makeThread(name: String, entries: [EntryView]) -> ThreadDetail {
                let id = "synthetic-benchmark-giant-\(name)"
                let summary = ThreadFixtures.summary(
                    id: id, title: "Giant \(name)", cwd: "/Users/example/Project",
                    agent: ("synthetic", "Synthetic"), createdAt: base, updatedAt: base)
                let turn = ThreadFixtures.turn(
                    id: "\(id)-turn-0", participant: summary.participants[0].id,
                    startedAt: base, settledAt: base.addingTimeInterval(5), entries: entries)
                return ThreadFixtures.detail(summary: summary, turns: [turn])
            }
            let paraUnit = "performance "
            return [
                (
                    "para-1mb",
                    {
                        let para1MB = String(repeating: paraUnit, count: 1_048_576 / paraUnit.utf8.count)
                        return makeThread(
                            name: "para-1mb",
                            entries: [
                                ThreadFixtures.entry(ref: "u", kind: .userMessage, text: "Show 1 MB paragraph."),
                                ThreadFixtures.entry(ref: "a", kind: .assistantMessage, text: para1MB),
                            ])
                    }
                ),
                (
                    "code-25k",
                    {
                        let code25k =
                            "```swift\n"
                            + (0..<25_000).map { "let value\($0) = compute(\($0), \"step\") // ok" }
                                .joined(separator: "\n")
                            + "\n```"
                        return makeThread(
                            name: "code-25k",
                            entries: [
                                ThreadFixtures.entry(ref: "u", kind: .userMessage, text: "Show 25,000-line code block."),
                                ThreadFixtures.entry(ref: "a", kind: .assistantMessage, text: code25k),
                            ])
                    }
                ),
                (
                    "code-1mb-line",
                    {
                        let code1MBLine =
                            "```json\n"
                            + String(repeating: #"{"k":"value","n":12345},"#, count: 1_048_576 / 24)
                            + "\n```"
                        return makeThread(
                            name: "code-1mb-line",
                            entries: [
                                ThreadFixtures.entry(ref: "u", kind: .userMessage, text: "Show 1 MB single code line."),
                                ThreadFixtures.entry(ref: "a", kind: .assistantMessage, text: code1MBLine),
                            ])
                    }
                ),
                (
                    "list-5000",
                    {
                        let list5000 = (0..<5_000).map { "- List item \($0) with details for rendering." }
                            .joined(separator: "\n")
                        return makeThread(
                            name: "list-5000",
                            entries: [
                                ThreadFixtures.entry(ref: "u", kind: .userMessage, text: "Show 5,000-item list."),
                                ThreadFixtures.entry(ref: "a", kind: .assistantMessage, text: list5000),
                            ])
                    }
                ),
                (
                    "list-item-1mb",
                    {
                        let listItem1MB = "- " + String(repeating: paraUnit, count: 1_048_576 / paraUnit.utf8.count)
                        return makeThread(
                            name: "list-item-1mb",
                            entries: [
                                ThreadFixtures.entry(ref: "u", kind: .userMessage, text: "Show 1 MB single list item."),
                                ThreadFixtures.entry(ref: "a", kind: .assistantMessage, text: listItem1MB),
                            ])
                    }
                ),
                (
                    "quote-500kb",
                    {
                        let quoteLine = "> Quoted analysis line with **bold** and `inline_code` for stress testing.\n"
                        let quote500KB = String(repeating: quoteLine, count: 500_000 / quoteLine.utf8.count)
                        return makeThread(
                            name: "quote-500kb",
                            entries: [
                                ThreadFixtures.entry(ref: "u", kind: .userMessage, text: "Show 500 KB blockquote."),
                                ThreadFixtures.entry(ref: "a", kind: .assistantMessage, text: quote500KB),
                            ])
                    }
                ),
                (
                    "user-500kb",
                    {
                        let logLine = "[2026-11-23 22:00:00] INFO worker=3 processed batch_id=987654321 duration_ms=12\n"
                        let user500KB = String(repeating: logLine, count: 500_000 / logLine.utf8.count)
                        return makeThread(
                            name: "user-500kb",
                            entries: [
                                ThreadFixtures.entry(ref: "u", kind: .userMessage, text: user500KB),
                            ])
                    }
                ),
            ]
        }

        /// A ~20 MB worst-case chat combining every extreme shape: 1 MB single
        /// paragraph, 1 MB single list item, 5,000-item list, 500 KB nested quote,
        /// 500 KB pasted user prompts, 500 KB reasoning traces, 50,000-line code
        /// dumps, 1 MB single horizontal JSON lines, BOM `U+FEFF`, and 80+ rich
        /// turns (`-ChatAutoBenchmark extreme`).
        static func extremeMegaThread(identity: String = "synthetic-benchmark-20mb") -> ThreadDetail {
            let base = Date(timeIntervalSince1970: 1_800_000_000)
            let summary = ThreadFixtures.summary(
                id: identity, title: "Extreme 20 MB benchmark transcript", cwd: "/Users/example/Project",
                agent: ("synthetic", "Synthetic"), createdAt: base, updatedAt: base)
            let paraUnit = "performance analysis across large documents "
            let para1MB = "\u{FEFF}" + String(repeating: paraUnit, count: 1_048_576 / paraUnit.utf8.count)
            let code50k =
                "```swift\n"
                + (0..<50_000).map { "let item\($0) = process(index: \($0), tag: \"extreme\") // ok" }
                    .joined(separator: "\n")
                + "\n```"
            let code1MBLine =
                "```json\n"
                + String(repeating: #"{"id":12345,"status":"ok","payload":"abcdefgh"},"#, count: 1_048_576 / 48)
                + "\n```"
            let list5000 = (0..<5_000).map { "- Item \($0): detailed benchmark note with `code\($0)`." }
                .joined(separator: "\n")
            let listItem1MB = "- " + String(repeating: paraUnit, count: 1_048_576 / paraUnit.utf8.count)
            let quoteLine = "> Nested architectural summary with **emphasis** and `symbol`.\n"
            let quote500KB = String(repeating: quoteLine, count: 500_000 / quoteLine.utf8.count)
            let logLine = "[2026-11-25 13:00:00] INFO worker=4 batch=42 latency_ms=1.2 status=ok\n"
            let user500KB = String(repeating: logLine, count: 500_000 / logLine.utf8.count)
            let thought500KB = String(repeating: "Reasoning step: verifying invariants and layout bounds.\n\n", count: 8_500)

            let extremePayloads: [(prompt: String, thought: String, answer: String)] = [
                ("Paste 500 KB logs:\n\n" + user500KB, thought500KB, para1MB),
                ("Dump 50,000-line code file", "Checking code layout virtualization.", code50k),
                ("Dump 1 MB minified JSON on one line", "Checking horizontal 2D virtualization.", code1MBLine),
                ("Show 5,000-item list and 1 MB single list item", thought500KB, list5000 + "\n\n" + listItem1MB),
                ("Show 500 KB blockquote", "Checking quote bar continuity.", quote500KB),
            ]

            var turns: [TurnView] = []
            turns.reserveCapacity(80)
            // Interleave 75 rich ~150 KB turns + the 5 mega-payload turns (~20 MB total).
            let fixtures = [
                ChatMarkdownFixtures.longMarkdown, ChatMarkdownFixtures.codeHeavy, ChatMarkdownFixtures.richBlocks,
                ChatMarkdownFixtures.essay(wordCount: 2_000), ChatMarkdownFixtures.componentCatalog,
            ]
            for turn in 0..<80 {
                let turnID = "\(identity)-turn-\(turn)"
                let startedAt = base.addingTimeInterval(Double(turn) * 120)
                let prompt: String
                let thought: String
                let answer: String
                if turn >= 75 {
                    let payload = extremePayloads[turn - 75]
                    prompt = payload.prompt
                    thought = payload.thought
                    answer = payload.answer
                } else {
                    prompt = turn.isMultiple(of: 15) ? user500KB : userPrompt(turn: turn)
                    thought = unique(ChatMarkdownFixtures.essay(wordCount: 300), tag: "\(identity)-t-\(turn)")
                    var built = ""
                    var idx = turn
                    while built.utf8.count < 140_000 {
                        built += fixtures[idx % fixtures.count] + "\n\n"
                        idx += 1
                    }
                    answer = unique(built, tag: "\(identity)-\(turn)")
                }
                var userEntry = ThreadFixtures.entry(ref: "\(turnID)-user", kind: .userMessage, text: prompt)
                var assistantEntry = ThreadFixtures.entry(ref: "\(turnID)-assistant", kind: .assistantMessage, text: answer)
                if turn.isMultiple(of: 4) || turn == 79 {
                    userEntry.attachments = syntheticImageAttachments(
                        count: turn == 79 ? 4 : (turn % 3) + 1, seed: turn * 7)
                    assistantEntry.attachments = syntheticImageAttachments(
                        count: turn == 79 ? 6 : ((turn / 4) % 4) + 1, seed: turn * 7 + 3)
                }
                let entries = [
                    userEntry,
                    ThreadFixtures.entry(ref: "\(turnID)-thought", kind: .reasoning, text: thought),
                    assistantEntry,
                ]
                turns.append(
                    ThreadFixtures.turn(
                        id: turnID, participant: summary.participants[0].id, startedAt: startedAt,
                        settledAt: startedAt.addingTimeInterval(42), entries: entries))
            }
            return ThreadFixtures.detail(summary: summary, turns: turns)
        }

        /// Reproduces the remaining scenarios that can still briefly blank on
        /// cold fast scrollbar scrubs: >32 KB unparsed `.pendingMessage` turns,
        /// giant >32-cell Markdown tables, rapid 80-turn cold jumps that exhaust
        /// the 4 ms sync deadline, and a 20 KB single non-ASCII code line.
        static func blankingStressThread(identity: String = "synthetic-benchmark-blanking") -> ThreadDetail {
            let base = Date(timeIntervalSince1970: 1_800_000_000)
            let summary = ThreadFixtures.summary(
                id: identity, title: "Blanking stress repro", cwd: "/Users/example/Project",
                agent: ("synthetic", "Synthetic"), createdAt: base, updatedAt: base)
            let giantTable: String = {
                var lines = [
                    "| Metric | Subsystem | Baseline | Current | Delta | Notes |",
                    "| --- | --- | ---: | ---: | ---: | --- |",
                ]
                for row in 0..<120 {
                    lines.append(
                        "| row_\(row) | layout_pass_\(row % 7) | \(120 + row) ms | \(18 + row % 11) ms | -\(80 + row % 15)% | verified cell \(row) |")
                }
                return lines.joined(separator: "\n")
            }()
            let giantNonASCIILine =
                "```json\n"
                + String(repeating: #"{"title":"日本語テスト","msg":"مرحبا بالعالم","tag":"👩🏽‍💻"},"#, count: 320)
                + "\n```"
            let fixtures = [
                ChatMarkdownFixtures.longMarkdown, ChatMarkdownFixtures.codeHeavy,
                ChatMarkdownFixtures.richBlocks, ChatMarkdownFixtures.componentCatalog,
            ]
            var turns: [TurnView] = []
            turns.reserveCapacity(95)
            for turn in 0..<95 {
                let turnID = "\(identity)-turn-\(turn)"
                let startedAt = base.addingTimeInterval(Double(turn) * 90)
                let prompt: String
                let answer: String
                if turn < 10 {
                    // Ten ~220 KB unparsed turns (> 32 KB sync parse limit).
                    prompt = "Blanking repro turn \(turn + 1): >32 KB unparsed message"
                    var built = "## Unparsed >32 KB Turn \(turn + 1)\n\n"
                    var idx = turn
                    while built.utf8.count < 220_000 {
                        built += fixtures[idx % fixtures.count] + "\n\n"
                        idx += 1
                    }
                    answer = unique(built, tag: "\(identity)-big-\(turn)")
                } else if turn == 10 {
                    prompt = "Blanking repro: 20 KB single non-ASCII code line"
                    answer = giantNonASCIILine
                } else if turn.isMultiple(of: 16) {
                    prompt = "Blanking repro: 120-row (720-cell) table (>32-cell sync limit)"
                    answer = "### Giant Table (Turn \(turn + 1))\n\n" + giantTable
                } else {
                    prompt = userPrompt(turn: turn)
                    answer = unique(assistantAnswer(turn: turn), tag: "\(identity)-fast-\(turn)")
                }
                let entries = [
                    ThreadFixtures.entry(ref: "\(turnID)-user", kind: .userMessage, text: prompt),
                    ThreadFixtures.entry(ref: "\(turnID)-assistant", kind: .assistantMessage, text: answer),
                ]
                turns.append(
                    ThreadFixtures.turn(
                        id: turnID, participant: summary.participants[0].id, startedAt: startedAt,
                        settledAt: startedAt.addingTimeInterval(20), entries: entries))
            }
            return ThreadFixtures.detail(summary: summary, turns: turns)
        }

        static let extremeStreaming10MBID = "synthetic-benchmark-10mb-stream"

        /// ~10 MB rich + extreme chat used as the starting state for continuous
        /// live streaming in `-ChatDevExtremeThreads YES`.
        static func extremeStreaming10MBThread(identity: String = extremeStreaming10MBID) -> ThreadDetail {
            let base = Date(timeIntervalSince1970: 1_800_000_000)
            let summary = ThreadFixtures.summary(
                id: identity, title: "Extreme 10 MB live-streaming", cwd: "/Users/example/Project",
                agent: ("synthetic", "Synthetic"), createdAt: base, updatedAt: base)
            let paraUnit = "streaming layout analysis across large documents "
            let para1MB = String(repeating: paraUnit, count: 1_048_576 / paraUnit.utf8.count)
            let code25k =
                "```swift\n"
                + (0..<25_000).map { "let item\($0) = process(index: \($0), tag: \"stream\") // ok" }
                    .joined(separator: "\n")
                + "\n```"
            let logLine = "[2026-11-26 13:00:00] INFO worker=4 batch=42 latency_ms=1.2 status=ok\n"
            let user500KB = String(repeating: logLine, count: 500_000 / logLine.utf8.count)
            let fixtures = [
                ChatMarkdownFixtures.longMarkdown, ChatMarkdownFixtures.codeHeavy, ChatMarkdownFixtures.richBlocks,
                ChatMarkdownFixtures.essay(wordCount: 2_000), ChatMarkdownFixtures.componentCatalog,
            ]
            var turns: [TurnView] = []
            turns.reserveCapacity(42)
            for turn in 0..<42 {
                let turnID = "\(identity)-turn-\(turn)"
                let startedAt = base.addingTimeInterval(Double(turn) * 120)
                let prompt: String
                let thought: String
                let answer: String
                if turn == 40 {
                    prompt = "Paste 500 KB logs:\n\n" + user500KB
                    thought = "Analyzing 500 KB logs before writing 1 MB summary."
                    answer = para1MB
                } else if turn == 41 {
                    prompt = "Dump 25,000-line code file"
                    thought = "Generating full module snapshot."
                    answer = code25k
                } else {
                    prompt = turn.isMultiple(of: 10) ? user500KB : userPrompt(turn: turn)
                    thought = unique(ChatMarkdownFixtures.essay(wordCount: 250), tag: "\(identity)-t-\(turn)")
                    var built = ""
                    var idx = turn
                    while built.utf8.count < 140_000 {
                        built += fixtures[idx % fixtures.count] + "\n\n"
                        idx += 1
                    }
                    answer = unique(built, tag: "\(identity)-\(turn)")
                }
                var userEntry = ThreadFixtures.entry(ref: "\(turnID)-user", kind: .userMessage, text: prompt)
                var assistantEntry = ThreadFixtures.entry(ref: "\(turnID)-assistant", kind: .assistantMessage, text: answer)
                if turn.isMultiple(of: 4) || turn == 79 {
                    userEntry.attachments = syntheticImageAttachments(
                        count: turn == 79 ? 4 : (turn % 3) + 1, seed: turn * 7)
                    assistantEntry.attachments = syntheticImageAttachments(
                        count: turn == 79 ? 6 : ((turn / 4) % 4) + 1, seed: turn * 7 + 3)
                }
                let entries = [
                    userEntry,
                    ThreadFixtures.entry(ref: "\(turnID)-thought", kind: .reasoning, text: thought),
                    assistantEntry,
                ]
                turns.append(
                    ThreadFixtures.turn(
                        id: turnID, participant: summary.participants[0].id, startedAt: startedAt,
                        settledAt: startedAt.addingTimeInterval(30), entries: entries))
            }
            return ThreadFixtures.detail(summary: summary, turns: turns)
        }

        static let ultimateTortureID = "synthetic-benchmark-torture"
        static let ultimateTortureStreamingID = "synthetic-benchmark-torture-stream"
        static let imageTortureID = "synthetic-benchmark-images"

        /// Single kitchen-sink worst-case chat combining every limit into one thread:
        /// - 1 MB single paragraph with BOM U+FEFF + 256 KB unspaced token
        /// - 50,000-line syntax-highlighted code block
        /// - 1 MB minified single-line JSON block (~7.7M pt wide, 2D sparse tiles)
        /// - 20 KB single non-ASCII code line (CJK + Arabic + ZWJ emoji)
        /// - 5,000-item list + 1 MB single list item + 500 KB nested quote with tasks/links
        /// - 500 KB pasted logs + 500 KB reasoning traces
        /// - 120-row (720-cell) giant Markdown tables (>32-cell sync limit)
        /// - Ten 220 KB cold unparsed turns (>32 KB sync parse limit)
        /// - Dense multilingual/BiDi/typography turns (Arabic, Hebrew, CJK, Thai,
        ///   Devanagari, Myanmar, Emoji ZWJ/flags/keycaps, SmartQuotes/Latin-Ext, 12:34, tabs)
        /// - 100+ total unique turns (~25 MB) with tools, thoughts, and accessories.
        static func ultimateTortureThread(
            identity: String = ultimateTortureID,
            title: String = "Ultimate Torture (All Limits, 25 MB)"
        ) -> ThreadDetail {
            let base = Date(timeIntervalSince1970: 1_800_000_000)
            let summary = ThreadFixtures.summary(
                id: identity, title: title, cwd: "/Users/example/Project",
                agent: ("synthetic", "Synthetic"), createdAt: base, updatedAt: base)
            func rep(_ unit: String, _ bytes: Int) -> String {
                String(repeating: unit, count: max(1, bytes / max(1, unit.utf8.count)))
            }

            let paraUnit = "performance analysis across large documents with AVToWaVe kerning "
            let para1MB = "\u{FEFF}" + rep(paraUnit, 1_048_576)
            let unspaced256KB = "https://example.com/" + rep("aB3x9Q_k", 262_144)
            let code50k =
                "```swift\n"
                + (0..<50_000).map { "let item\($0) = process(index: \($0), tag: \"torture\") // ok" }
                    .joined(separator: "\n")
                + "\n```"
            let code1MBLine =
                "```json\n"
                + rep(#"{"id":12345,"status":"ok","payload":"abcdefgh"},"#, 1_048_576)
                + "\n```"
            let code20kNonASCII =
                "```json\n"
                + String(repeating: #"{"title":"日本語テスト","msg":"مرحبا بالعالم","tag":"👩🏽‍💻"},"#, count: 320)
                + "\n```"
            let list5000 = (0..<5_000).map { "- Item \($0): detailed torture note with `code\($0)`." }
                .joined(separator: "\n")
            let listItem1MB = "- " + rep(paraUnit, 1_048_576)
            let quote500KB = rep(
                "> Nested summary with **bold**, *italic*, ~~strike~~, `symbol`, and [link](https://example.com).\n",
                500_000)
            let user500KB = rep(
                "[2026-11-28 00:00:00] INFO worker=4 batch=42 latency_ms=1.2 status=ok\n", 500_000)
            let thought500KB = String(
                repeating: "Reasoning step: verifying invariants and layout bounds.\n\n", count: 8_500)
            let giantTable: String = {
                var lines = [
                    "| Metric | Subsystem | Baseline | Current | Delta | Notes |",
                    "| --- | --- | ---: | ---: | ---: | --- |",
                ]
                for row in 0..<120 {
                    lines.append(
                        "| row_\(row) | pass_\(row % 7) | \(120 + row) ms | \(18 + row % 11) ms"
                            + " | -\(80 + row % 15)% | cell \(row) |")
                }
                return lines.joined(separator: "\n")
            }()

            let cjk = rep("高速なテキストレイアウトとスクロール描画のベンチマーク。日本語と中文混合段落の折り返し性能を測定します。", 28_000)
            let arabic = rep("هذا نص عربي طويل لاختبار سرعة وتطابق تخطيط النصوص المعقدة والكتابة من اليمين إلى اليسار مع أرقام 12345. ", 28_000)
            let hebrew = rep("זהו טקסט עברי ארוך לבדיקת ביצועי פריסת טקסט דו־כיווני וגלילה חלקה במסמכים גדולים מאוד. ", 20_000)
            let thai = rep("การทดสอบประสิทธิภาพการจัดวางข้อความภาษาไทยและการตัดคำอย่างแม่นยำในเอกสารขนาดใหญ่ ", 20_000)
            let devanagari = rep("यह एक लंबा हिंदी पाठ है जो जटिल लिपियों के लिए टेक्स्ट लेआउट और स्क्रॉलिंग प्रदर्शन का परीक्षण करता है। ", 20_000)
            let myanmar = rep("မြန်မာစာသား စမ်းသပ်ချက် နှင့် စာကြောင်းခွဲခြင်း စွမ်းဆောင်ရည် စစ်ဆေးခြင်း။ ", 20_000)
            let emoji = rep("Shipping fast 🚀👩🏽‍💻 with flags 🇨🇦🇯🇵 and skin tones 👍🏽✨ plus keycaps 1️⃣2️⃣ in prose! ", 20_000)
            let smartQuotes = rep("“The quick brown fox”—said the engineer—can’t beat 12:34 café naïve résumé über Straße! ", 28_000)
            let tabbedProse = (0..<80).map { "col0_\($0)\tcol1_\($0)\tcol2_\($0)\t12:34" }.joined(separator: "\n")
            let multilingualShowcase = """
                ## Multilingual, BiDi, Typography & Decorations

                > Nested quote with **bold**, *italic*, ~~strike~~, `inline_code`, 12:34, and [link](https://example.com).
                > - [x] Completed verification task
                > - [ ] Pending torture verification task

                | Script | Sample | Time | Link |
                | :--- | :---: | ---: | :--- |
                | Arabic | مرحبا بالعالم 12345 | 12:34 | https://example.com/ar |
                | Hebrew | שלום עולם 67890 | 09:45 | https://example.com/he |
                | CJK | 日本語・中文テスト | 23:59 | https://example.com/ja |
                | Emoji | 🚀👩🏽‍💻🇨🇦🇯🇵1️⃣2️⃣ | 120Hz | https://example.com/em |

                \(arabic.prefix(4_000))

                \(hebrew.prefix(3_000))

                \(cjk.prefix(4_000))

                \(thai.prefix(3_000))

                \(devanagari.prefix(3_000))

                \(emoji.prefix(3_000))

                \(smartQuotes.prefix(4_000))

                \(tabbedProse)
                """

            let fixtures = [
                ChatMarkdownFixtures.longMarkdown, ChatMarkdownFixtures.codeHeavy,
                ChatMarkdownFixtures.richBlocks, ChatMarkdownFixtures.essay(wordCount: 2_000),
                ChatMarkdownFixtures.componentCatalog,
            ]
            let scriptPayloads = [cjk, arabic, hebrew, thai, devanagari, myanmar, emoji, smartQuotes]

            let totalTurns = 100
            var turns: [TurnView] = []
            turns.reserveCapacity(totalTurns)
            for turn in 0..<totalTurns {
                let turnID = "\(identity)-turn-\(turn)"
                let startedAt = base.addingTimeInterval(Double(turn) * 90)
                var prompt = userPrompt(turn: turn)
                var thought = unique(ChatMarkdownFixtures.essay(wordCount: 250), tag: "\(identity)-t-\(turn)")
                var answer = ""
                var includeTools = turn.isMultiple(of: 4)

                switch turn {
                case 0..<10:
                    // Ten ~220 KB cold unparsed turns (>32 KB sync parse limit).
                    prompt = "Cold >32 KB unparsed turn \(turn + 1)"
                    var built = "## Unparsed >32 KB Turn \(turn + 1)\n\n"
                    var idx = turn
                    while built.utf8.count < 220_000 {
                        built += fixtures[idx % fixtures.count] + "\n\n"
                        idx += 1
                    }
                    answer = unique(built, tag: "\(identity)-big-\(turn)")
                case 10:
                    prompt = "20 KB single non-ASCII code line"
                    answer = code20kNonASCII
                case 11:
                    prompt = "256 KB unspaced URL/token emergency wrap"
                    answer = unspaced256KB
                case 92:
                    prompt = "Paste 500 KB logs:\n\n" + user500KB
                    thought = thought500KB
                    answer = para1MB
                case 93:
                    prompt = "Show 5,000-item list and 1 MB single list item"
                    thought = thought500KB
                    answer = list5000 + "\n\n" + listItem1MB
                case 94:
                    prompt = "Show 500 KB nested blockquote"
                    answer = quote500KB
                case 95:
                    prompt = "Dump 50,000-line code file"
                    answer = code50k
                case 96:
                    prompt = "Giant 120-row (720-cell) table (>32-cell sync limit)"
                    answer = "### Giant 720-Cell Table\n\n" + giantTable
                case 97:
                    prompt = "Dump 1 MB minified JSON on one horizontal line"
                    answer = code1MBLine
                case 98:
                    prompt = "Full multilingual + BiDi + emoji + smart quotes + tabs"
                    answer = scriptPayloads.joined(separator: "\n\n")
                case 99:
                    prompt = "Torture end screen: العربية 日本語 🚀 12:34"
                    answer = multilingualShowcase
                    includeTools = true
                default:
                    if turn.isMultiple(of: 15) { prompt = user500KB }
                    if turn.isMultiple(of: 17) {
                        answer = "### Giant Table (Turn \(turn + 1))\n\n" + giantTable
                    } else if turn.isMultiple(of: 9) {
                        answer = unique(scriptPayloads[turn % scriptPayloads.count], tag: "\(identity)-s-\(turn)")
                    } else {
                        var built = ""
                        var idx = turn
                        while built.utf8.count < 110_000 {
                            built += fixtures[idx % fixtures.count] + "\n\n"
                            idx += 1
                        }
                        answer = unique(built, tag: "\(identity)-\(turn)")
                    }
                }

                var userEntry = ThreadFixtures.entry(ref: "\(turnID)-user", kind: .userMessage, text: prompt)
                var assistantEntry = ThreadFixtures.entry(ref: "\(turnID)-assistant", kind: .assistantMessage, text: answer)
                if turn.isMultiple(of: 4) || turn == 99 {
                    userEntry.attachments = syntheticImageAttachments(
                        count: turn == 99 ? 4 : (turn % 3) + 1, seed: turn * 11)
                    assistantEntry.attachments = syntheticImageAttachments(
                        count: turn == 99 ? 6 : ((turn / 4) % 5) + 1, seed: turn * 11 + 5)
                }
                var entries = [
                    userEntry,
                    ThreadFixtures.entry(ref: "\(turnID)-thought", kind: .reasoning, text: thought),
                ]
                if includeTools {
                    for step in 0..<3 { entries.append(toolEntry(turnID: turnID, turn: turn, step: step)) }
                }
                entries.append(assistantEntry)
                turns.append(
                    ThreadFixtures.turn(
                        id: turnID, participant: summary.participants[0].id,
                        startedAt: startedAt, settledAt: startedAt.addingTimeInterval(30), entries: entries))
            }
            return ThreadFixtures.detail(summary: summary, turns: turns)
        }

        /// Dedicated image-heavy torture chat with 500+ varied-aspect-ratio, EXIF-rotated,
        /// and transparent PNG attachments across 120 turns (single photos + 2–6 image grids).
        static func imageTortureThread(
            identity: String = imageTortureID,
            title: String = "Image Feed Torture (500+ Images)"
        ) -> ThreadDetail {
            let base = Date(timeIntervalSince1970: 1_800_000_000)
            let summary = ThreadFixtures.summary(
                id: identity, title: title, cwd: "/Users/example/Project",
                agent: ("synthetic", "Synthetic"), createdAt: base, updatedAt: base)
            let gridCounts = [1, 2, 3, 4, 6]
            var turns: [TurnView] = []
            turns.reserveCapacity(120)
            for turn in 0..<120 {
                let turnID = "\(identity)-turn-\(turn)"
                let startedAt = base.addingTimeInterval(Double(turn) * 60)
                let userCount = gridCounts[turn % gridCounts.count]
                let assistantCount = gridCounts[(turn + 2) % gridCounts.count]
                var userEntry = ThreadFixtures.entry(
                    ref: "\(turnID)-user", kind: .userMessage,
                    text: turn.isMultiple(of: 5)
                        ? ""
                        : "Turn \(turn + 1): compare these \(userCount) reference image(s).")
                userEntry.attachments = syntheticImageAttachments(count: userCount, seed: turn * 13)
                var assistantEntry = ThreadFixtures.entry(
                    ref: "\(turnID)-assistant", kind: .assistantMessage,
                    text: "Rendered \(assistantCount) output preview(s) for turn \(turn + 1) (JPEG, EXIF-rotated, and alpha PNG).")
                assistantEntry.attachments = syntheticImageAttachments(
                    count: assistantCount, seed: turn * 13 + 7)
                turns.append(
                    ThreadFixtures.turn(
                        id: turnID, participant: summary.participants[0].id,
                        startedAt: startedAt, settledAt: startedAt.addingTimeInterval(15),
                        entries: [userEntry, assistantEntry]))
            }
            return ThreadFixtures.detail(summary: summary, turns: turns)
        }

        /// Lazy sidebar catalog for `-ChatDevExtremeThreads YES`: one unified
        /// kitchen-sink torture chat (plus a live-streaming variant and a dedicated
        /// 500+ image feed torture chat).
        static func devExtremeThreads() -> [(summary: ThreadSummary, build: () -> ThreadDetail)] {
            let base = Date(timeIntervalSince1970: 1_800_000_000)
            func summary(id: String, title: String, offset: TimeInterval) -> ThreadSummary {
                ThreadFixtures.summary(
                    id: id, title: title, cwd: "/Users/example/Project",
                    agent: ("synthetic", "Synthetic"),
                    createdAt: base.addingTimeInterval(offset),
                    updatedAt: base.addingTimeInterval(offset))
            }
            return [
                (
                    summary(id: ultimateTortureID, title: "Ultimate Torture (All Limits, 25 MB)", offset: 1_000),
                    { ultimateTortureThread() }
                ),
                (
                    summary(
                        id: ultimateTortureStreamingID,
                        title: "Ultimate Torture + Live Streaming",
                        offset: 900),
                    {
                        ultimateTortureThread(
                            identity: ultimateTortureStreamingID,
                            title: "Ultimate Torture + Live Streaming")
                    }
                ),
                (
                    summary(id: imageTortureID, title: "Image Feed Torture (500+ Images)", offset: 800),
                    { imageTortureThread() }
                ),
            ]
        }

        // MARK: Synthetic Image Pool

        private struct SyntheticImageAsset: Sendable {
            let base64: String
            let mimeType: String
            let ext: String
        }

        private static let syntheticImagePool: [SyntheticImageAsset] = {
            let specs: [(w: Int, h: Int, isPNG: Bool, orientation: Int?)] = [
                (1200, 900, false, nil),
                (900, 1200, false, nil),
                (1000, 1000, false, nil),
                (1600, 500, false, nil),
                (1200, 800, false, 6),  // EXIF 90-degree rotation
                (800, 800, true, nil),  // Transparent PNG
            ]
            return (0..<48).map { index in
                let spec = specs[index % specs.count]
                let data = makeProceduralImageData(
                    width: spec.w, height: spec.h, seed: UInt64(index + 1),
                    isPNG: spec.isPNG, orientation: spec.orientation)
                return SyntheticImageAsset(
                    base64: data.base64EncodedString(),
                    mimeType: spec.isPNG ? "image/png" : "image/jpeg",
                    ext: spec.isPNG ? "png" : "jpg")
            }
        }()

        private static func syntheticImageAttachments(count: Int, seed: Int) -> [Attachment] {
            let pool = syntheticImagePool
            return (0..<count).map { offset in
                let asset = pool[(seed + offset) % pool.count]
                return Attachment(
                    data: asset.base64,
                    kind: "image",
                    mimeType: asset.mimeType,
                    name: "mock-\(seed + offset).\(asset.ext)",
                    uri: nil)
            }
        }

        private static func makeProceduralImageData(
            width: Int, height: Int, seed: UInt64, isPNG: Bool, orientation: Int?
        ) -> Data {
            let cs = CGColorSpace(name: CGColorSpace.displayP3) ?? CGColorSpaceCreateDeviceRGB()
            let alpha: CGImageAlphaInfo = isPNG ? .premultipliedFirst : .noneSkipFirst
            guard
                let ctx = CGContext(
                    data: nil, width: width, height: height, bitsPerComponent: 8, bytesPerRow: 0,
                    space: cs, bitmapInfo: alpha.rawValue | CGBitmapInfo.byteOrder32Little.rawValue)
            else { return Data() }
            var rng = seed == 0 ? 1 : seed &* 0x9E37_79B9_7F4A_7C15
            func next() -> CGFloat {
                rng = rng &* 6364136223846793005 &+ 1
                return CGFloat((rng >> 32) & 0xFFFF) / 65535.0
            }
            if !isPNG {
                ctx.setFillColor(red: 0.12 + next() * 0.65, green: 0.12 + next() * 0.65, blue: 0.18 + next() * 0.65, alpha: 1)
                ctx.fill(CGRect(x: 0, y: 0, width: width, height: height))
            }
            for _ in 0..<24 {
                ctx.setFillColor(
                    red: next(), green: next(), blue: next(),
                    alpha: isPNG ? (0.45 + next() * 0.5) : (0.5 + next() * 0.5))
                let rw = CGFloat(width) * (0.12 + next() * 0.35)
                let rh = CGFloat(height) * (0.12 + next() * 0.35)
                ctx.fillEllipse(in: CGRect(x: next() * CGFloat(width) - rw * 0.3, y: next() * CGFloat(height) - rh * 0.3, width: rw, height: rh))
            }
            guard let image = ctx.makeImage() else { return Data() }
            let out = NSMutableData()
            let utType: UTType = isPNG ? .png : .jpeg
            guard let dest = CGImageDestinationCreateWithData(out, utType.identifier as CFString, 1, nil) else {
                return Data()
            }
            var props: [CFString: Any] = isPNG ? [:] : [kCGImageDestinationLossyCompressionQuality: 0.72]
            if let orientation { props[kCGImagePropertyOrientation] = orientation }
            CGImageDestinationAddImage(dest, image, props as CFDictionary)
            guard CGImageDestinationFinalize(dest) else { return Data() }
            return out as Data
        }

        // MARK: Content

        private static func userPrompt(turn: Int) -> String {
            "Turn \(turn + 1): explain the change, show the table of options, and "
                + "include the code we discussed for `module\(turn)`."
        }

        /// Rotates through the heaviest renderer shapes so every screenful of
        /// a sweep contains tables and fenced code.
        private static func assistantAnswer(turn: Int) -> String {
            switch turn % 6 {
            case 0: ChatMarkdownFixtures.richBlocks
            case 1: ChatMarkdownFixtures.codeHeavy
            case 2: ChatMarkdownFixtures.componentCatalog
            case 3: ChatMarkdownFixtures.essay(wordCount: 600)
            case 4: ChatMarkdownFixtures.longMarkdown
            default:
                "Short answer for turn \(turn + 1): the fix lands in "
                    + "`ThreadStore.applyThreadEvent` and keeps the timeline "
                    + "buffer uniquely referenced while text streams."
            }
        }

        /// `-ChatBenchmarkUniqueAnswers YES`: every line of an answer carries
        /// `tag`, so no block repeats across turns or chats, as in real chats
        /// (the rotating fixtures otherwise repeat six answers, which flatters
        /// anything keyed by content).
        ///
        /// Works on UTF-8 bytes, trimming spaces and tabs (the fixtures have
        /// no other blanks and no `\r`): by `Character` it took 0.65 s of the
        /// main thread to open the 20 MB dev chat on an iPhone 14.
        private static func unique(_ answer: String, tag: String) -> String {
            let text = Array(answer.utf8)
            let lineTag = Array(" \(tag)".utf8)
            let cellTag = Array("| \(tag)".utf8)
            func isBlank(_ byte: UInt8) -> Bool { byte == UInt8(ascii: " ") || byte == UInt8(ascii: "\t") }
            var out: [UInt8] = []
            out.reserveCapacity(text.count * 3 / 2)
            var start = 0
            while true {
                let end = text[start...].firstIndex(of: UInt8(ascii: "\n")) ?? text.count
                let line = text[start..<end]
                let first = line.firstIndex { !isBlank($0) } ?? end
                let trimmed = text[first..<(line.lastIndex { !isBlank($0) }.map { $0 + 1 } ?? first)]
                func consists(of allowed: String) -> Bool { trimmed.allSatisfy { allowed.utf8.contains($0) } }
                // Fences, rules and setext underlines keep their meaning.
                if trimmed.isEmpty || trimmed.starts(with: "```".utf8) || trimmed.starts(with: "~~~".utf8)
                    || consists(of: "-*_= ")
                {
                    out += line
                } else if trimmed.first == UInt8(ascii: "|") {
                    // A table's delimiter row stays; a cell row tags its first cell.
                    if consists(of: "|:- ") {
                        out += line
                    } else {
                        out += text[start..<first]
                        out += cellTag
                        out += text[(first + 1)..<end]
                    }
                } else {
                    out += line
                    out += lineTag
                }
                guard end < text.count else { break }
                out.append(UInt8(ascii: "\n"))
                start = end + 1
            }
            return String(decoding: out, as: UTF8.self)
        }

        private static func reasoningEntry(turnID: String, turn: Int) -> EntryView {
            let text =
                "Considering the request for turn \(turn + 1). The **table** "
                    + "needs every option, and the code sample should compile "
                    + "against `module\(turn)` without touching the rest."
            return ThreadFixtures.entry(ref: "\(turnID)-thought", kind: .reasoning, text: text)
        }

        private static func toolEntry(turnID: String, turn: Int, step: Int) -> EntryView {
            let summary = ToolCallSummary(
                action: nil,
                attachmentCount: nil,
                attachments: nil,
                background: nil,
                changeCount: nil,
                changes: nil,
                commandPreview: "swift build --target module\(turn) --step \(step)",
                cwd: "/Users/example/Project",
                durationMilliseconds: 1_200 + step * 300,
                errorPreview: nil,
                exitCode: 0,
                locationCount: nil,
                locations: nil,
                name: nil,
                namespace: nil,
                outputFormat: nil,
                outputPreview: "Build complete! (\(step + 1).\(turn % 10)s)",
                providerKind: nil,
                queryPreview: nil,
                truncated: false
            )
            return ThreadFixtures.entry(ref: "\(turnID)-tool-\(step)", kind: .commandExecution, tool: summary)
        }
    }
#endif

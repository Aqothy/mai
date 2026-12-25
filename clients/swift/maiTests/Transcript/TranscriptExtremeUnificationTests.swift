@testable import AquaDisplay
@testable import AquaText
import CoreGraphics
import Foundation
import QuartzCore
import SwiftWords
import Synchronization
import Testing

#if os(iOS)
    import UIKit
#endif

@testable import mai

/// Tests and fuzzers for the unified one-row-per-block virtual text body
/// (`REDESIGN.md §7 R2`): giant prose, lists, quotes, user messages, thoughts,
/// and code blocks render as one row per block with no slicing seams, whole-
/// block triple-click, exact copy, arithmetic resize, and O(viewport) drawing.
nonisolated struct TranscriptExtremeUnificationTests {
    private func makeStyle() async -> TranscriptStyle { await TranscriptStyle.current() }
    private func makeAppearance() async -> DisplayAppearance { await DisplayAppearance.resolveForTests }

    @Test func oneRowPerBlockForAllMessageKindsEvenWhenGiant() async {
        let style = await makeStyle()
        let unit = "performance analysis across large documents "
        let oneMB = String(repeating: unit, count: 1_048_576 / unit.utf8.count)
        let list5k = (0..<5_000).map { "- Item \($0) with detail text" }.joined(separator: "\n")
        let listItem1MB = "- " + oneMB
        let quote500KB = String(repeating: "> Quoted line with **bold** and `code`.\n", count: 12_000)
        let user500KB = String(repeating: "Line of pasted log text for user bubble.\n", count: 12_000)
        let thought500KB = String(repeating: "Reasoning paragraph with details.\n\n", count: 14_000)

        let cases: [(TranscriptMessage.Kind, String, Int)] = [
            (.assistant, oneMB, 1),
            (.assistant, list5k, 1),
            (.assistant, listItem1MB, 1),
            (.assistant, quote500KB, 1),
            (.user, user500KB, 1),
            (.thought, thought500KB, 1),
        ]

        for (kind, source, expectedRows) in cases {
            let message = TranscriptMessage(kind: kind, turnID: "t", ref: "r")
            let blocks = MarkdownParser.blocks(from: source)
            let rows = message.rows(from: blocks)
            #expect(rows.count == expectedRows, "expected one row per block for \(kind), got \(rows.count)")
            let row = rows[0]
            let layout = RowLayoutBuilder.prepare(row.kind, width: 520, style: style)
            let expectedUTF16 = RowSelectableText.utf16Length(for: row.kind)
            #expect(expectedUTF16 == layout.content.selectableLength)
            if kind == .user {
                if case .bubble = layout.content {} else {
                    Issue.record("expected single .bubble for giant user message")
                }
            }
            let resized = RowLayoutBuilder.prepare(
                row.kind, width: 380, style: style, previous: (row.kind, style.version, layout.content))
            #expect(resized.height >= layout.height)
        }
    }

    @MainActor @Test func tripleClickOnGiantSingleParagraphSelectsWholeBlock() {
        let unit = "lorem ipsum dolor sit amet "
        let giant = String(repeating: unit, count: 64_000 / unit.utf8.count)
        let rows = TranscriptMessage(kind: .assistant, turnID: "t", ref: "a")
            .rows(from: MarkdownParser.blocks(from: giant))
        #expect(rows.count == 1)
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        controller.setRows(rows)
        let para = controller.canvas.paragraphRange(around: TextPosition(itemID: rows[0].id, offset: 12_345))
        let expectedUTF16 = giant.trimmingCharacters(in: .whitespaces).utf16.count
        #expect(para?.anchor == TextPosition(itemID: rows[0].id, offset: 0))
        #expect(para?.focus == TextPosition(itemID: rows[0].id, offset: expectedUTF16))
    }

    @Test func streamingGiantParagraphMatchesSettledOneRowPerBlock() async {
        let style = await makeStyle()
        let worker = TranscriptStreamWorker()
        let unit = "streamed word sequence "
        let text = String(repeating: unit, count: 48_000 / unit.utf8.count)
        let result = await worker.run(
            TranscriptStreamWorker.Update(
                messageID: "t|a", text: text, isFinished: true, width: 520, style: style,
                codeColors: [:], isDark: false))
        let settled = TranscriptMessage(kind: .assistant, turnID: "t", ref: "a").rows(from: result.blocks)
        #expect(settled.count == 1)
        #expect(result.metrics.count == 1)
        #expect(result.rows.count == 1)
        #expect(result.rows[0].kind == settled[0].kind)
    }

    @Test func unifiedCodeHandles50kLinesAnd1MBSingleHorizontalLineInOViewport() async {
        let style = await makeStyle()
        let appearance = await makeAppearance()
        let verticalCode = (0..<50_000).map { "let line\($0) = compute(\($0)) // ok" }.joined(separator: "\n")
        let vertical = CodeLayout.make(code: verticalCode, language: "swift", colors: nil, width: 600, style: style)
        #expect(vertical.retainedBytes < 8_000_000)
        #expect(vertical.utf16Length == verticalCode.utf16.count)
        let allRects = vertical.selectionRects(for: 0..<vertical.utf16Length)
        #expect(allRects.count <= 5)
        #expect(!allRects.isEmpty)

        let midY = 25_000 * style.codeLineHeight
        let midSurface = DisplayRasterizer.rasterize(
            TranscriptPreparedRow(size: vertical.bodySize, content: .codeBody(vertical)),
            rect: CGRect(x: 0, y: midY, width: 600, height: 512), appearance: appearance, scale: 2,
            colorSpace: DisplayRasterizer.defaultColorSpace)
        #expect(midSurface != nil)

        let horizontalCode = String(repeating: #"{"k":"value","n":12345},"#, count: 1_048_576 / 24)
        let horizontal = CodeLayout.make(code: horizontalCode, language: "json", colors: nil, width: 600, style: style)
        #expect(horizontal.retainedBytes - horizontalCode.utf8.count < 8_192)
        #expect(horizontal.utf16Length == horizontalCode.utf16.count)
        let farSurface = DisplayRasterizer.rasterize(
            TranscriptPreparedRow(size: horizontal.bodySize, content: .codeBody(horizontal)),
            rect: CGRect(x: 500_000, y: 0, width: 768, height: style.codeLineHeight), appearance: appearance,
            scale: 2, colorSpace: DisplayRasterizer.defaultColorSpace)
        #expect(farSurface != nil)
        let probeOffset = 100_000
        let caret = horizontal.caretRect(for: probeOffset)
        #expect(caret != nil)
        if let caret {
            let hit = horizontal.offset(closestTo: CGPoint(x: caret.minX + 0.5, y: caret.midY))
            #expect(abs(hit - probeOffset) <= 1)
        }
    }

    @Test func bomUFEFFDoesNotDisableBiDiCheck() {
        #expect(!TextLayoutEngine.isBiDiCodeUnit(0xFEFF))
        #expect(TextLayoutEngine.isBiDiCodeUnit(0xFEFC))
    }

    @Test func codeRendersColorsAndInvalidatesDiffOnColorChange() async {
        let style = await makeStyle()
        let lines = (0..<600).map { "let value\($0) = compute(\($0))" }
        let code = lines.joined(separator: "\n")
        let plain = CodeLayout.make(code: code, language: "swift", colors: nil, width: 600, style: style)

        let keywordColor = TextColor.rgba(red: 0.7, green: 0.1, blue: 0.5, alpha: 1)
        let line10Start = plain.body.lines[10].range.lowerBound
        let run = CodeColors.Run(range: line10Start..<(line10Start + 3), color: keywordColor)
        let colored = CodeColors(code: code, runs: [run], isDark: false)
        let highlighted = CodeLayout.make(code: code, language: "swift", colors: colored, width: 600, style: style)

        #expect(highlighted.body.prepared.runs.contains { $0.style.color == keywordColor })
        #expect(plain.unchangedBodyHeight(comparedTo: highlighted) == 0)
        #expect(highlighted.unchangedBodyHeight(comparedTo: highlighted) == .infinity)
    }

    @MainActor @Test func positionVerticallyStepsInsideAndAcrossCode() {
        let style = TranscriptStyle.current()
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        controller.canvas.setViewportWidth(552)
        let code = (0..<600).map { "let item\($0) = \($0) // line" }.joined(separator: "\n")
        let rows: [TranscriptRow] = [
            TranscriptRow(
                id: "p0", sourceID: "m0",
                kind: .markdownBlock(.paragraph([MarkdownInline(text: "Before code block")]), .single),
                messageID: "m0", role: .assistant),
            TranscriptRow(
                id: "c0", sourceID: "m0",
                kind: .markdownBlock(.code(language: "swift", code: code), .single),
                messageID: "m0", role: .assistant),
            TranscriptRow(
                id: "p1", sourceID: "m0",
                kind: .markdownBlock(.paragraph([MarkdownInline(text: "After code block")]), .single),
                messageID: "m0", role: .assistant),
        ]
        let prepared = rows.map { RowLayoutBuilder.prepare($0.kind, width: 520, style: style) }
        controller.replaceRows(
            0..<0, with: rows,
            heights: Dictionary(uniqueKeysWithValues: zip(rows, prepared).map { ($0.id, $1.size.height) }))
        for (index, (row, content)) in zip(rows, prepared).enumerated() {
            controller.canvas.storePreparedItem(
                PreparedEntry(itemID: row.id, key: controller.canvas.currentKey(forItemAt: index), content: content))
        }

        let downIntoCode = controller.canvas.positionVertically(
            from: TextPosition(itemID: "p0", offset: 4), lineOffset: 1)
        #expect(downIntoCode?.itemID == "c0")

        let startInCode = TextPosition(itemID: "c0", offset: 4)
        let fiveDown = controller.canvas.positionVertically(from: startInCode, lineOffset: 5)
        #expect(fiveDown?.itemID == "c0")
        #expect((fiveDown?.offset ?? 0) > startInCode.offset)

        if let fiveDown {
            let backUp = controller.canvas.positionVertically(from: fiveDown, lineOffset: -5)
            #expect(backUp?.itemID == "c0")
            #expect(abs((backUp?.offset ?? -1) - startInCode.offset) <= 1)
        }

        let nearEnd = TextPosition(itemID: "c0", offset: code.utf16.count - 2)
        let pastEnd = controller.canvas.positionVertically(from: nearEnd, lineOffset: 1)
        #expect(pastEnd?.itemID == "p1")
    }

    @Test func codeHandlesNegativeClipCRLFBiDiAndBlankSelections() async {
        let style = await makeStyle()
        let appearance = await makeAppearance()

        let crlfCode = (0..<500).map { "line_\($0)_ascii_payload" }.joined(separator: "\r\n")
        let crlfBlock = CodeLayout.make(code: crlfCode, language: nil, colors: nil, width: 520, style: style)
        #expect(crlfBlock.body.lines.allSatisfy { $0.fastASCIIByteRange != nil })
        let negSurface = DisplayRasterizer.rasterize(
            TranscriptPreparedRow(size: crlfBlock.bodySize, content: .codeBody(crlfBlock)),
            rect: CGRect(x: -500, y: 0, width: 100, height: 100), appearance: appearance, scale: 2,
            colorSpace: DisplayRasterizer.defaultColorSpace)
        #expect(negSurface != nil)

        let mixedLines = (0..<500).map { i in i == 5 ? "prefix_ascii_مرحبا بالعالم" : "plain_\(i)" }
        let mixedBlock = CodeLayout.make(
            code: mixedLines.joined(separator: "\n"), language: nil, colors: nil, width: 520, style: style)
        #expect(mixedBlock.body.lines[5].fastASCIIByteRange == nil)
        let line5Range = mixedBlock.body.lines[5].range
        let rects = mixedBlock.selectionRects(for: line5Range)
        #expect(!rects.isEmpty)
        #expect(rects.allSatisfy { $0.width > 0 && $0.height > 0 })

        let blanks = String(repeating: "\n", count: 600)
        let blankBlock = CodeLayout.make(code: blanks, language: nil, colors: nil, width: 520, style: style)
        let blankRects = blankBlock.selectionRects(for: 0..<blankBlock.utf16Length)
        #expect(blankRects.contains { $0.height > 500 * style.codeLineHeight && $0.width > 0 })
    }

    @MainActor @Test func devExtremeThreadsCatalogBuildsUltimateTortureThread() {
        let catalog = ChatSyntheticBenchmarkThread.devExtremeThreads()
        #expect(catalog.count == 3)
        let torture = catalog.first(where: { $0.summary.id == ChatSyntheticBenchmarkThread.ultimateTortureID })?.build()
        #expect(torture != nil)
        #expect((torture?.turns.count ?? 0) == 100)
        let images = catalog.first(where: { $0.summary.id == ChatSyntheticBenchmarkThread.imageTortureID })?.build()
        #expect((images?.turns.count ?? 0) == 120)
    }

    #if os(iOS)
        /// A wide code block on iOS is a real scroll view, so the reader pans,
        /// flings, bounces and grabs its scroll bar natively, while every other
        /// touch, inside it or not, lands on the text input, so a long press
        /// inside it starts a selection.
        @MainActor @Test func iosWideCodeBlockIsANativeScrollViewWhoseTouchesReachTheText() throws {
            let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
            let window = UIWindow(windowScene: scene)
            window.frame = CGRect(x: 0, y: 0, width: 390, height: 700)
            let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
            let scrollView = DisplayScrollView(controller: controller.canvas)
            scrollView.frame = window.bounds
            window.addSubview(scrollView)
            window.isHidden = false
            defer {
                scrollView.removeFromSuperview()
                window.isHidden = true
            }
            scrollView.layoutIfNeeded()
            #expect(scrollView.textInputView.inputView?.frame == .zero)

            let code = (0..<12).map { "line \($0) " + String(repeating: "x", count: 400) }.joined(separator: "\n")
            let blocks = MarkdownParser.blocks(from: "Intro paragraph.\n\n```\n\(code)\n```")
            let rows = blocks.indices.map { index in
                TranscriptRow(
                    id: "m#\(index)", sourceID: "m", kind: .markdownBlock(blocks[index], .of(index, in: blocks)),
                    messageID: "m", role: .assistant, turnID: "t")
            }
            controller.setRows(rows)
            var heights: [String: CGFloat] = [:]
            for (index, row) in rows.enumerated() {
                let entry = RowLayoutBuilder.entry(
                    rowID: row.id, kind: row.kind, key: controller.canvas.currentKey(forItemAt: index),
                    style: controller.style)
                controller.canvas.storePreparedItem(entry)
                heights[row.id] = entry.height
            }
            controller.setHeights(heights)
            controller.canvas.alignInitialIfPossible()
            scrollView.layoutIfNeeded()

            let scroller = try #require(scrollView.scrollableRegionViews["m#1"])
            #expect(scroller.contentSize.width > scroller.bounds.width)
            #expect(scroller.panGestureRecognizer.view === scrollView.textInputView)
            let inBlock = scrollView.convert(CGPoint(x: scroller.frame.midX, y: scroller.frame.midY), from: scrollView.textInputView)
            #expect(scrollView.hitTest(inBlock, with: nil) === scrollView.textInputView)
            let onBar = scrollView.convert(CGPoint(x: scroller.frame.midX, y: scroller.frame.maxY - 4), from: scrollView.textInputView)
            #expect(scrollView.hitTest(onBar, with: nil) === scroller)
            let intro = controller.canvas.layout.frame(forItemAt: 0)
            #expect(intro.minY + intro.height <= scroller.frame.minY)
            let inIntro = scrollView.convert(
                CGPoint(x: scroller.frame.midX, y: intro.minY + intro.height / 2), from: scrollView.textInputView)
            #expect(scrollView.hitTest(inIntro, with: nil) === scrollView.textInputView)
        }
    #endif

    @Test(arguments: [0, 1]) func fuzzUnifiedVirtualTextInvariants(seed: UInt64) async {
        let style = await makeStyle()
        var rng = FuzzRNG(seed: 0xE77E_0000 ^ seed)
        let iterations = 8 * TranscriptFuzz.scale
        let tokens = [
            "alpha ", "beta\n", "gamma\t", "漢字 ", "مَرْحَبًا ", "👩🏽‍💻 ", "**bold** ", "`code` ",
            "[link](https://example.com) ", "\u{FEFF}",
        ]
        for iter in 0..<iterations {
            let kind: TranscriptMessage.Kind = [.assistant, .user, .thought][iter % 3]
            var md = ""
            let mode = rng.int(in: 0..<4)
            switch mode {
            case 0:
                while md.utf8.count < 24_000 { md += rng.pick(tokens) }
            case 1:
                md = "- " + String(repeating: rng.pick(tokens), count: 2_600) + "\n"
                for i in 0..<120 { md += "- item \(i) \(rng.pick(tokens))\n" }
            case 2:
                for i in 0..<400 { md += "> quote line \(i) \(rng.pick(tokens))\n" }
            default:
                md = "```txt\n"
                for i in 0..<400 {
                    md += "line_\(i)\t\(rng.pick(tokens))" + String(repeating: "x", count: 35) + "\n"
                }
                md += "```"
            }

            let message = TranscriptMessage(kind: kind, turnID: "t\(iter)", ref: "r\(iter)")
            let blocks = MarkdownParser.blocks(from: md)
            let rows = message.rows(from: blocks)
            #expect(!rows.isEmpty)
            let width = CGFloat([320, 520, 760][iter % 3])
            for idx in Set([0, rows.count / 2, rows.count - 1]) {
                let row = rows[idx]
                let layout = RowLayoutBuilder.prepare(row.kind, width: width, style: style)
                let expectedLen = RowSelectableText.utf16Length(for: row.kind)
                let expectedStr = RowSelectableText.string(for: row.kind, style: style)
                #expect(expectedLen == layout.content.selectableLength, "iter \(iter) row \(idx)")
                #expect(expectedStr == layout.content.selectableString, "iter \(iter) row \(idx)")
                if let len = expectedLen, len > 0 {
                    let midOffset = len / 2
                    if let caret = layout.content.caretRect(for: midOffset) {
                        #expect(caret.width > 0 && caret.height > 0)
                        let hit = layout.textOffset(closestTo: CGPoint(x: caret.minX, y: caret.midY))
                        #expect(hit != nil)
                    }
                }
            }
        }
    }
}

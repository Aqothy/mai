@testable import AquaDisplay
@testable import AquaText
import CoreGraphics
import Foundation
import SwiftWords
import Testing

@testable import mai

/// Selection as a text editor tests it: random transcripts of prose, code,
/// tables, user messages, thoughts and chrome, some rows laid out and some
/// not, and random selections, hit tests and word and character ranges,
/// each checked against a model of the transcript as one string.
@MainActor
struct TranscriptSelectionFuzzTests {
    private let style = TranscriptStyle.current()

    private func text(_ rng: inout FuzzRNG, _ length: Int, tokens: [String]) -> String {
        TranscriptFuzz.adversarialText(&rng, utf16Length: rng.int(in: 1..<length), newlines: rng.chance(30), tokens: tokens)
    }

    private func randomRows(_ rng: inout FuzzRNG, tokens: [String]) -> [TranscriptRow] {
        func text(_ rng: inout FuzzRNG, _ length: Int) -> String { self.text(&rng, length, tokens: tokens) }
        var rows: [TranscriptRow] = []
        for index in 0..<rng.int(in: 4..<24) {
            let kind: TranscriptRowKind
            switch rng.int(in: 0..<7) {
            case 0: kind = .markdownBlock(.paragraph([MarkdownInline(text: text(&rng, 600))]), .single)
            case 1: kind = .markdownBlock(.code(language: nil, code: text(&rng, 400)), .single)
            case 2:
                let cells = (0..<rng.int(in: 1..<4)).map { _ in [MarkdownInline(text: text(&rng, 20))] }
                kind = .markdownBlock(
                    .table(MarkdownTable(alignments: cells.map { _ in .leading }, header: cells, rows: [cells, cells])),
                    .single)
            case 3: kind = .userMessage(MarkdownParser.blocks(from: text(&rng, 300)))
            case 4: kind = .thought(MarkdownParser.blocks(from: text(&rng, 300)))
            case 5: kind = .activity(summary: "Read files")
            default: kind = .markdownBlock(.heading(level: 2, [MarkdownInline(text: text(&rng, 40))]), .single)
            }
            rows.append(TranscriptRow(id: "r\(index)", kind: kind, messageID: "m\(index % 3)", role: .assistant))
        }
        return rows
    }

    @Test(arguments: 0..<2)
    func selectionsHitTestsAndRangesMatchTheTranscriptAsOneText(seed: Int) async {
        await checkSelections(seed: 0x5E1E_C700 &+ UInt64(seed), tokens: TranscriptFuzz.adversarialTokens)
    }

    /// The same with every kind of character a model can emit mixed in
    /// (`unicodeEdgeTokens`).
    @Test(arguments: 0..<2)
    func selectionsHoldForEveryKindOfCharacter(seed: Int) async {
        await checkSelections(
            seed: 0x5E1E_C800 &+ UInt64(seed), tokens: TranscriptFuzz.adversarialTokens + TranscriptFuzz.unicodeEdgeTokens)
    }

    private func checkSelections(seed: UInt64, tokens: [String]) async {
        var rng = FuzzRNG(seed: seed)
        let style = self.style
        for iteration in 0..<(2 * TranscriptFuzz.scale) {
            let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
            let colWidth = CGFloat(rng.int(in: 200..<700))
            controller.canvas.setViewportWidth(colWidth + 32)
            let rows = randomRows(&rng, tokens: tokens)
            controller.setRows(rows)
            let chosen: [(index: Int, row: TranscriptRow, key: LayoutKey)] = controller.rows.enumerated().compactMap {
                rng.chance(70) ? ($0.offset, $0.element, controller.canvas.currentKey(forItemAt: $0.offset)) : nil
            }
            let laidOut = await Task.detached {
                chosen.map { ($0.row, RowLayoutBuilder.entry(rowID: $0.row.id, kind: $0.row.kind, key: $0.key, style: style)) }
            }.value
            var heights: [String: CGFloat] = [:]
            for (row, entry) in laidOut {
                controller.canvas.storePreparedItem(entry)
                heights[entry.itemID] = entry.height
                if row.kind.isSelectable, let prepared = entry.content as? TranscriptPreparedRow {
                    #expect(
                        prepared.selectableString == RowSelectableText.string(for: row.kind, style: style),
                        "seed \(seed) iteration \(iteration): \(entry.itemID) text differs without its layout")
                    #expect(
                        RowSelectableText.utf16Length(for: row.kind) == prepared.selectableLength,
                        "seed \(seed) iteration \(iteration): \(entry.itemID) utf16Length differs from layout")
                }
            }
            controller.setHeights(heights)
            let context = "seed \(seed) iteration \(iteration)"

            var model = ""
            var starts: [String: Int] = [:]
            var selectable: [(index: Int, text: String)] = []
            for index in controller.rows.indices {
                guard let rowText = controller.canvas.selectableText(ofItemAt: index) else { continue }
                if !selectable.isEmpty { model += "\n" }
                starts[controller.rows[index].id] = model.utf16.count
                model += rowText
                selectable.append((index, rowText))
            }
            guard !selectable.isEmpty else { continue }
            let modelUTF16 = Array(model.utf16)
            func global(_ position: TextPosition) -> Int { (starts[position.itemID] ?? 0) + position.offset }
            func randomPosition() -> TextPosition {
                let pick = selectable[rng.int(in: 0..<selectable.count)]
                let ns = pick.text as NSString
                var boundaries: [Int] = []
                boundaries.reserveCapacity(ns.length + 1)
                for offset in 0..<ns.length where TextLayoutEngine.startsCluster(ns, at: offset) {
                    boundaries.append(offset)
                }
                boundaries.append(ns.length)
                return TextPosition(itemID: controller.rows[pick.index].id, offset: rng.pick(boundaries))
            }

            for (rowIndex, _) in selectable {
                guard let entry = controller.canvas.preparedEntry(forItemID: controller.rows[rowIndex].id),
                    let prep = entry.content as? any SelectablePreparedItem
                else { continue }
                for segment in prep.textSegments {
                    let ns = segment.layout.string as NSString
                    let hasBiDi = (0..<ns.length).contains {
                        let unit = ns.character(at: $0)
                        return unit >= 0x0590 && TextLayoutEngine.isBiDiCodeUnit(unit)
                    }
                    guard !hasBiDi else { continue }
                    for (lineIndex, line) in segment.layout.lines.enumerated() where line.width > 1 {
                        let endX = segment.layout.caretOffsets(forLineAt: lineIndex).last ?? 0
                        #expect(
                            endX >= line.x + line.width - 1,
                            "\(context): line \(line.range) end caret \(endX) < \(line.x + line.width)")
                    }
                }
            }

            for step in 0..<40 {
                let a = randomPosition()
                let b = randomPosition()
                controller.setSelection(DisplaySelection(anchor: a, focus: b))
                let (low, high) = (min(global(a), global(b)), max(global(a), global(b)))
                let expected = String(decoding: modelUTF16[low..<high], as: UTF16.self)
                let (first, last) = global(a) <= global(b) ? (a, b) : (b, a)
                #expect(controller.canvas.text(from: first, to: last) == expected, "\(context) step \(step): text")
                #expect(controller.canvas.offset(from: a, to: b) == global(b) - global(a), "\(context) step \(step): offset")
                if let moved = controller.canvas.position(from: a, offset: global(b) - global(a)) {
                    #expect(global(moved) == global(b), "\(context) step \(step): position(from:offset:)")
                }
                let charRange = controller.canvas.characterRange(around: a)
                let wordRange = controller.canvas.wordRange(around: a)
                for (isChar, range) in [(false, wordRange), (true, charRange)] {
                    guard let range, let index = controller.canvas.index(forItemID: a.itemID),
                        let rowText = controller.canvas.selectableText(ofItemAt: index)
                    else { continue }
                    let ns = rowText as NSString
                    for offset in [range.anchor.offset, range.focus.offset] where offset < ns.length {
                        #expect(
                            TextLayoutEngine.startsCluster(ns, at: offset),
                            "\(context) step \(step): range edge \(offset) inside a cluster")
                    }
                    let clamped = min(a.offset, max(0, ns.length - 1))
                    #expect(range.anchor.offset <= clamped && clamped <= range.focus.offset)
                    if isChar, range.focus.offset - range.anchor.offset > 1 {
                        #expect(
                            !TextLayoutEngine.endsLine(ns.character(at: range.anchor.offset)),
                            "\(context) step \(step): characterRange crossed line terminator")
                    }
                }
                let ordered = global(a) <= global(b) ? (a, b) : (b, a)
                for rect in controller.canvas.selectionRects(from: ordered.0, to: ordered.1, scrollX: { _ in 0 }) {
                    #expect(rect.minX.isFinite && rect.width.isFinite && rect.height >= 0, "\(context): rect \(rect)")
                    #expect(rect.minY >= 0 && rect.maxY <= controller.canvas.layout.totalHeight + 1, "\(context): rect \(rect)")
                }
            }

            for _ in 0..<60 {
                let y = CGFloat(rng.int(in: 0..<max(1, Int(controller.canvas.layout.totalHeight))))
                let x = CGFloat(rng.int(in: -20..<Int(controller.columnWidth) + 40))
                guard let position = controller.canvas.textPosition(atDocumentPoint: CGPoint(x: x, y: y)),
                    let index = controller.canvas.index(forItemID: position.itemID),
                    let rowText = controller.canvas.selectableText(ofItemAt: index)
                else { continue }
                let ns = rowText as NSString
                #expect(position.offset >= 0 && position.offset <= ns.length, "\(context): hit out of range")
                if position.offset < ns.length, !TextLayoutEngine.startsCluster(ns, at: position.offset) {
                    let cluster = ns.rangeOfComposedCharacterSequence(at: position.offset)
                    let scalars = ns.substring(with: cluster).unicodeScalars.map { String($0.value, radix: 16) }
                    Issue.record("\(context): hit at \(position.offset) inside cluster \(cluster) \(scalars) of \(position.itemID)")
                }
            }
        }
    }
}

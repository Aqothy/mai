@testable import AquaDisplay
@testable import AquaText
import CoreGraphics
import Foundation
import QuartzCore
import Synchronization
import Testing
#if os(iOS)
    import UIKit
#endif

@testable import mai

/// PLAN 3.9: the controller owns the follow state, the reading place and
/// every viewport move. Cases from `ChatIOSNativeTranscriptTests`,
/// `ChatMacScrollPositionPreserverTests`, `ChatNativeTranscriptTests` and
/// `ChatVirtualTranscriptGeometryTests`, against a viewport with UIKit's
/// semantics (the Mac document has its own tests).
@MainActor
struct TranscriptControllerScrollTests {
    private func make(
        size: CGSize = CGSize(width: 300, height: 200)
    ) -> (TranscriptController, FakeTranscriptHost) {
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        let host = FakeTranscriptHost()
        host.size = size
        host.controller = controller
        controller.attach(host)
        return (controller, host)
    }

    private func rows(_ ids: [String], sources: [String]? = nil) -> [TranscriptRow] {
        zip(ids, sources ?? ids).map { id, source in
            TranscriptRow(id: id, sourceID: source, kind: .notice(title: id, text: nil))
        }
    }

    private func uniform(_ ids: [String], _ height: CGFloat) -> [String: CGFloat] {
        Dictionary(uniqueKeysWithValues: ids.map { ($0, height) })
    }

    private let tenRows = (0..<10).map { "row-\($0)" }

    // MARK: Rule 4: every geometry change keeps the reading place

    @Test func readingPositionHoldsThroughHeightChangeAboveAndPrepend() {
        let (controller, host) = make()
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        host.readerScroll(toTop: 350)

        // The first row grows above the viewport; the row being read keeps
        // its place on screen, in the same pass.
        controller.setHeights(["row-0": 200])
        #expect(host.viewportTop == 450)

        // An older page arrives above every row.
        controller.setRows(
            rows(["older-a", "older-b"] + tenRows),
            measuredHeights: ["older-a": 20, "older-b": 50])
        #expect(host.viewportTop == 520)
    }

    @Test func followingKeepsTheEndInViewWhileAReplyGrows() {
        let (controller, host) = make()
        controller.setRows(
            rows(["reply", "working", "end"]),
            measuredHeights: ["reply": 600, "working": 20, "end": 1])
        #expect(host.viewportTop == host.documentHeight - 200)
        for height in [CGFloat(630), 950, 780, 1100] {
            controller.setHeights(["reply": height])
            #expect(host.viewportTop == host.documentHeight - 200)
            #expect(controller.isEndVisible)
        }
    }

    /// A streaming reply's live row becomes its final blocks while the
    /// reader is inside it, and the working row below it leaves.
    @Test func aReaderInsideASettlingReplyKeepsTheirPlaceInIt() {
        let (controller, host) = make()
        controller.setRows(
            rows(["user", "message-m", "working", "end"], sources: ["user", "m", "working", "end"]),
            measuredHeights: ["user": 100, "message-m": 900, "working": 40, "end": 1])
        host.readerScroll(toTop: 600)

        controller.setRows(
            rows(["user", "m#0", "m#1", "end"], sources: ["user", "m", "m", "end"]),
            measuredHeights: ["user": 100, "m#0": 400, "m#1": 500, "end": 1])
        #expect(host.viewportTop == 600)
    }

    /// The work the reader was looking at folds behind its header when the
    /// turn finishes.
    @Test func aReaderInsideFoldedWorkLandsBelowTheHeader() {
        let (controller, host) = make()
        controller.setRows(
            rows(["user", "header", "work-a", "work-b", "reply"]),
            measuredHeights: ["user": 100, "header": 40, "work-a": 300, "work-b": 300, "reply": 900])
        host.readerScroll(toTop: 500)

        controller.setRows(
            rows(["user", "header", "reply"]),
            measuredHeights: ["user": 100, "header": 40, "reply": 900])
        #expect(host.viewportTop == 140)
    }

    @Test func remeasurementDuringReaderScrollingKeepsTheReadersNewPosition() {
        let ids = (0..<12).map { "row-\($0)" }
        let (controller, host) = make()
        controller.setRows(rows(ids), measuredHeights: uniform(ids, 100))
        host.readerScroll(toTop: 250)

        controller.setHeights(["row-0": 200])
        host.readerScroll(toTop: 700)
        #expect(host.viewportTop == 700)

        // Where the reader scrolled is the place later layout keeps.
        controller.setHeights(["row-0": 250])
        #expect(host.viewportTop == 750)
    }

    @Test func reflowPreservesTheReadingPositionEvenWhenTotalHeightIsUnchanged() {
        let (controller, host) = make()
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        host.readerScroll(toTop: 250)
        controller.setHeights(["row-0": 200, "row-1": 50, "row-2": 50])
        #expect(host.documentHeight == 1_000)
        #expect(host.viewportTop == 300)
    }

    // MARK: Rules 1 and 2: only the reader's moves are intent

    /// Offset changes the reader makes, by any input, are intent; the
    /// controller's own, and the platform's inside its setters, are not.
    @Test func onlyTheReadersOwnScrollsCountAsIntent() {
        let (controller, host) = make()
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        var moves: [ScrollFollowPolicy.ReaderScroll] = []
        controller.canvas.onReaderScroll = { moves.append($0) }

        host.readerScroll(toTop: 500)
        host.readerScroll(toTop: 300)
        host.readerScroll(toTop: 600)
        host.readerScroll(toTop: 800)
        #expect(moves == [.awayFromEnd, .awayFromEnd, .awayFromEnd, .reachedEnd])
        #expect(controller.isFollowing)

        controller.setHeights(["row-0": 200])
        #expect(host.viewportTop == 900)
        #expect(moves.count == 4)
    }

    /// A slow scroll moves less than the threshold each step; the steps add
    /// up until they count.
    @Test func smallStepsAccumulateUntilTheyCount() {
        let (controller, host) = make()
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        host.readerScroll(toTop: 799.7)
        #expect(controller.isFollowing)
        host.readerScroll(toTop: 799.4)
        #expect(!controller.isFollowing)
    }

    @Test func overscrollPastTheEndIsNoMove() {
        let (controller, host) = make()
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        var moves: [ScrollFollowPolicy.ReaderScroll] = []
        controller.canvas.onReaderScroll = { moves.append($0) }
        host.readerScroll(toTop: 860)
        host.readerScroll(toTop: 800)
        #expect(controller.isFollowing)
        #expect(moves.isEmpty)
    }

    // MARK: Rule 3: a viewport change is never the reader's

    @Test func resizingIsNotAReaderMove() {
        let (controller, host) = make()
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        host.readerScroll(toTop: 350)
        var moves: [ScrollFollowPolicy.ReaderScroll] = []
        controller.canvas.onReaderScroll = { moves.append($0) }

        host.resize(to: CGSize(width: 270, height: 150))
        #expect(host.viewportTop == 350)
        #expect(moves.isEmpty)
        #expect(!controller.isFollowing)
    }

    @Test func resizingWhileFollowingLandsOnTheEnd() {
        let (controller, host) = make()
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        host.resize(to: CGSize(width: 300, height: 150))
        #expect(host.viewportTop == 850)
        host.resize(to: CGSize(width: 300, height: 400))
        #expect(host.viewportTop == 600)
        #expect(controller.isFollowing)
    }

    /// A keyboard closing while the reader is at the end must not leave
    /// blank space below the last row.
    @Test func shrinkingInsetsPullTheViewportBackInsideTheContent() {
        let (controller, host) = make()
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        host.setInsets(top: 0, bottom: 300)
        host.readerScroll(toOffset: 1_100)
        host.setInsets(top: 0, bottom: 0)
        #expect(host.offset == 800)
        #expect(controller.isFollowing)
    }

    /// Opening the keyboard while within the 24 pt near-bottom zone pushes the
    /// chat up even if a tiny upward finger-lift wiggle stopped `isFollowing`;
    /// scrolled further up in history, the keyboard overlays without jumping.
    @Test func keyboardOpeningPinsNearBottomEvenAfterTinyLiftWiggle() {
        let (controller, host) = make()
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        // Tiny 2 pt upward wiggle inside the 24 pt near-bottom zone flips
        // `isFollowing` off while `isEndVisible` stays true.
        host.readerScroll(toTop: 798)
        #expect(!controller.isFollowing)
        #expect(controller.isEndVisible)
        host.setInsets(top: 0, bottom: 100)
        #expect(host.viewportTop == 900)

        // Reset insets and scroll well into history (> 24 pt away from end):
        // opening the keyboard must keep the reader's position instead of jumping.
        host.setInsets(top: 0, bottom: 0)
        host.readerScroll(toTop: 300)
        host.setInsets(top: 0, bottom: 100)
        #expect(host.viewportTop == 300)
    }

    /// R3 zero-blanks guarantee (`REDESIGN.md §7 R3`): `ensureVisibleRowsReady`
    /// prepares every visible row — small, giant, or large table — synchronously
    /// in the frame with no byte or cell caps, including rows under `topInset`.
    @Test func ensureVisibleRowsReadyPreparesAllVisibleRowsIncludingGiantsAndTables() {
        let controller = TranscriptController()
        let host = FakeTranscriptHost()
        host.size = CGSize(width: 400, height: 300)
        host.controller = controller
        controller.attach(host)

        let smallMessage = TranscriptMessage(kind: .assistant, turnID: "t", ref: "small")
        let giantMessage = TranscriptMessage(kind: .assistant, turnID: "t", ref: "giant")
        let smallPending = smallMessage.pendingRow(source: "Short reply paragraph.")
        let giantPending = giantMessage.pendingRow(source: String(repeating: "word ", count: 30_000))
        // Taller than the viewport once its prepared size applies, so scrolling to the top leaves the bottom.
        let tailText = String(repeating: "End of the thread. ", count: 200)
        let tail = TranscriptRow(
            id: "tail", sourceID: "tail", kind: .userMessage([.paragraph([MarkdownInline(text: tailText)])]))
        controller.setRows(
            [smallPending, giantPending, tail],
            measuredHeights: [smallPending.id: 40, giantPending.id: 100, "tail": 400])
        controller.canvas.storePreparedItem(
            RowLayoutBuilder.entry(
                rowID: tail.id, kind: tail.kind, key: controller.canvas.currentKey(forItemAt: 2),
                style: controller.style))
        controller.canvas.revealClockStart = ContinuousClock.now.advanced(by: .seconds(-5))
        controller.canvas.alignInitialIfPossible()
        #expect(!controller.isAwaitingInitialEnd)
        host.readerScroll(toTop: 0)

        controller.canvas.ensureVisibleItemsReady(in: CGRect(x: 0, y: 0, width: 400, height: 300))
        #expect(controller.rows.contains { $0.id == "\(smallMessage.id)#0" })
        #expect(controller.canvas.preparedEntry(forItemID: "\(smallMessage.id)#0") != nil)
        #expect(controller.rows.contains { $0.id == "\(giantMessage.id)#0" })
        #expect(controller.canvas.preparedEntry(forItemID: "\(giantMessage.id)#0") != nil)

        let header = (0..<4).map { [MarkdownInline(text: "H\($0)")] }
        let tableRows = (0..<40).map { r in (0..<4).map { c in [MarkdownInline(text: "r\(r)c\(c)")] } }
        let bigTable = TranscriptRow(
            id: "big-table", sourceID: "big-table",
            kind: .markdownBlock(
                .table(MarkdownTable(alignments: [.leading, .leading, .leading, .leading], header: header, rows: tableRows)),
                .single))
        let underNav = TranscriptRow(
            id: "under-nav", sourceID: "under-nav",
            kind: .markdownBlock(.paragraph([MarkdownInline(text: "Visible under nav bar")]), .single))
        host.setInsets(top: 60, bottom: 0)
        controller.setRows([underNav, bigTable], measuredHeights: ["under-nav": 40, "big-table": 400])
        host.readerScroll(toOffset: 0)
        controller.canvas.ensureVisibleItemsReady(in: CGRect(x: 0, y: 0, width: 400, height: 300))
        #expect(controller.canvas.preparedEntry(forItemID: "under-nav") != nil)
        #expect(controller.canvas.preparedEntry(forItemID: "big-table") != nil)
    }

    @Test func widthChangeRefitsVisibleRowsInFrameAndAnchorsReadingLine() {
        let controller = TranscriptController()
        let host = FakeTranscriptHost()
        host.size = CGSize(width: 760, height: 300)
        host.controller = controller
        controller.attach(host)

        let longText = (0..<200).map { "Sentence \($0) with enough words to wrap across narrow widths." }.joined(separator: " ")
        let row = TranscriptRow(
            id: "p0", sourceID: "m0",
            kind: .markdownBlock(.paragraph([MarkdownInline(text: longText)]), .single))
        let initialRow = RowLayoutBuilder.prepare(row.kind, width: controller.columnWidth, style: controller.style)
        controller.setRows([row], measuredHeights: [row.id: initialRow.size.height])
        let initialEntry = PreparedEntry(
            itemID: row.id, key: controller.canvas.currentKey(forItemAt: 0), content: initialRow)
        controller.canvas.storePreparedItem(initialEntry)
        controller.canvas.alignInitialIfPossible()
        #expect(!controller.isAwaitingInitialEnd)

        let midY = initialEntry.height * 0.45
        host.readerScroll(toTop: midY)
        #expect(!controller.isFollowing)
        let anchoredChar = (initialEntry.content as? any SelectablePreparedItem)?.textOffset(
            closestTo: CGPoint(x: 0, y: midY))

        host.resize(to: CGSize(width: 360, height: 300))
        let resizedEntry = controller.canvas.preparedEntry(forItemID: row.id)
        #expect(resizedEntry?.key.width == controller.canvas.layout.constraint(forViewportWidth: 360).width)
        #expect((resizedEntry?.height ?? 0) > initialEntry.height)
        if let anchoredChar,
            let expectedCaret = (resizedEntry?.content as? any SelectablePreparedItem)?.caretRect(for: anchoredChar)
        {
            #expect(abs(host.viewportTop - expectedCaret.minY) <= 1.5)
        }
    }

    // MARK: Rule 5: end visibility from the same pass

    @Test func endVisibilityIsCurrentAfterEveryPass() {
        let (controller, host) = make()
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        #expect(controller.isEndVisible)
        host.readerScroll(toTop: 300)
        #expect(!controller.isEndVisible)
        host.readerScroll(toTop: 780)
        #expect(controller.isEndVisible)
    }

    // MARK: Rule 6: expanding and collapsing

    @Test func expandingStopsFollowingWhenTheEndLeavesTheViewport() {
        let (controller, host) = make()
        controller.setRows(
            rows(["user", "header", "reply"]),
            measuredHeights: ["user": 100, "header": 50, "reply": 100])
        #expect(host.viewportTop == 50)
        controller.noteExpansion()
        controller.setRows(
            rows(["user", "header", "work", "reply"]),
            measuredHeights: ["work": 300])
        #expect(host.viewportTop == 50)
        #expect(!controller.isFollowing)
        controller.setHeights(["reply": 140])
        #expect(host.viewportTop == 50)
    }

    @Test func expandingResumesFollowingWhenTheEndStaysVisible() {
        let (controller, host) = make()
        controller.setRows(
            rows(["user", "header", "reply"]),
            measuredHeights: ["user": 100, "header": 50, "reply": 250])
        #expect(host.viewportTop == 200)
        controller.noteExpansion()
        controller.setRows(
            rows(["user", "header", "work", "reply"]),
            measuredHeights: ["work": 300])
        // The reader keeps reading the reply, which still ends the transcript.
        #expect(host.viewportTop == 500)
        #expect(controller.isFollowing)
    }

    // MARK: Rule 7: jumping to the end

    @Test func aJumpLandsOnTheEndAndFollows() {
        let (controller, host) = make()
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        host.readerScroll(toTop: 300)
        controller.jumpToEnd(animated: false)
        #expect(host.viewportTop == 800)
        #expect(controller.isFollowing)
        controller.setHeights(["row-9": 300])
        #expect(host.viewportTop == 1_000)
    }

    // MARK: Rule 9: opening

    @Test func theTranscriptStaysHiddenUntilItsFirstRowsLandOnTheEnd() {
        let (controller, host) = make()
        #expect(!host.isContentVisible)
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        #expect(host.viewportTop == 800)
        #expect(host.isContentVisible)
    }

    @Test func aViewportArrivingAfterTheRowsStillLandsOnTheEnd() {
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        let host = FakeTranscriptHost()
        host.controller = controller
        controller.attach(host)
        #expect(host.viewportTop == 800)
        #expect(host.isContentVisible)
    }

    @Test func aChatShownAgainKeepsItsPlace() {
        let (controller, host) = make()
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        host.readerScroll(toTop: 300)
        controller.detach(host)

        let again = FakeTranscriptHost()
        again.controller = controller
        controller.attach(again)
        #expect(again.viewportTop == 300)
        #expect(again.isContentVisible)
        #expect(!controller.isFollowing)
    }

    /// Re-attaching before first layout (`viewport == nil`) still restores the
    /// detached reading place once layout gives the host a size.
    @Test func reattachingBeforeLayoutStillRestoresDetachedPlace() {
        let (controller, host) = make()
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        host.readerScroll(toTop: 300)
        controller.detach(host)

        let again = FakeTranscriptHost()
        again.size = .zero
        again.controller = controller
        controller.attach(again)
        again.resize(to: CGSize(width: 300, height: 200))
        #expect(again.viewportTop == 300)
        #expect(!controller.isFollowing)
    }

    /// Streaming growth during an animated jump keeps stepping smoothly instead
    /// of snapping to the end and jumping back on the next tick.
    @Test func animatedJumpDoesNotSnapDuringGeometryGrowth() {
        let (controller, host) = make()
        host.animatesJumps = true
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        host.readerScroll(toTop: 100)
        controller.jumpToEnd(animated: true)
        #expect(controller.canvas.endJump != nil)
        let before = host.viewportTop
        controller.setHeights(["row-9": 150])
        #expect(host.viewportTop < before + 200)
    }

    @Test func aSelectionStopsFollowing() {
        let (controller, host) = make()
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        controller.setSelection(
            DisplaySelection(
                anchor: TextPosition(itemID: "row-8", offset: 0), focus: TextPosition(itemID: "row-9", offset: 1)))
        controller.setHeights(["row-9": 300])
        #expect(host.viewportTop == 800)
        #expect(!controller.isFollowing)
        controller.setSelection(nil)
        host.readerScroll(toTop: 1_000)
        #expect(controller.isFollowing)
    }

    // MARK: Rule 9: preserving scroll position across thread switches

    @Test func savedPlaceIsNilWhileFollowingOrBeforeInitialAlignment() {
        let (controller, host) = make()
        #expect(controller.savedPlace() == nil)
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        #expect(controller.isFollowing)
        #expect(controller.savedPlace() == nil)

        host.readerScroll(toTop: 340)
        let saved = controller.savedPlace()
        #expect(saved?.anchorID == "row-3")
        #expect(saved?.offsetIntoRow == 40)
    }

    @Test func restoringSavedPlaceLandsAtRowUnfollowedAndAnchorsOffscreenHeightChanges() throws {
        let (first, firstHost) = make()
        first.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        firstHost.readerScroll(toTop: 340)
        let saved = try #require(first.savedPlace())

        let second = TranscriptController(configuration: TranscriptController.testingConfiguration)
        let secondHost = FakeTranscriptHost()
        secondHost.size = CGSize(width: 300, height: 200)
        secondHost.controller = second
        second.restoreSavedPlace(saved)
        second.attach(secondHost)
        second.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))

        #expect(secondHost.isContentVisible)
        #expect(secondHost.viewportTop == 340)
        #expect(!second.isFollowing)
        #expect(!second.isEndVisible)

        // Background height measurement above the restored row must keep the
        // reader's visible row pinned in place.
        second.setHeights(["row-0": 220])
        #expect(secondHost.viewportTop == 460)
    }

    @Test func restoringSavedPlaceMatchesBySourceIDBeforeMessageIsParsed() {
        let saved = TranscriptSavedPlace(
            anchorID: "msg-1#2", offsetIntoRow: 30, source: "msg-1", offsetIntoSource: 230,
            expandedTurnIDs: [])
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        let host = FakeTranscriptHost()
        host.size = CGSize(width: 300, height: 200)
        host.controller = controller
        controller.restoreSavedPlace(saved)
        controller.attach(host)

        // Initially msg-1 is represented by its pending row sharing sourceID.
        controller.setRows(
            rows(["user-0", "msg-1#pending", "tail"], sources: ["user-0", "msg-1", "tail"]),
            measuredHeights: ["user-0": 200, "msg-1#pending": 500, "tail": 400])
        #expect(host.viewportTop == 430)
        #expect(!controller.isFollowing)
        #expect(!controller.isEndVisible)
    }

    @Test func restoringSavedPlaceFallsBackToEndWhenRowNoLongerExists() {
        let saved = TranscriptSavedPlace(
            anchorID: "deleted-row", offsetIntoRow: 20, source: "deleted-source", offsetIntoSource: 20,
            expandedTurnIDs: [])
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        let host = FakeTranscriptHost()
        host.size = CGSize(width: 300, height: 200)
        host.controller = controller
        controller.restoreSavedPlace(saved)
        controller.attach(host)
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))

        #expect(host.viewportTop == 800)
        #expect(controller.isFollowing)
        #expect(controller.isEndVisible)
    }

    @Test func jumpToEndBeforeInitialAlignmentOverridesPendingRestorePlace() {
        let saved = TranscriptSavedPlace(
            anchorID: "row-2", offsetIntoRow: 10, source: "row-2", offsetIntoSource: 10,
            expandedTurnIDs: [])
        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        let host = FakeTranscriptHost()
        host.size = CGSize(width: 300, height: 200)
        host.controller = controller
        controller.restoreSavedPlace(saved)
        controller.attach(host)
        controller.jumpToEnd(animated: false)
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))

        #expect(host.viewportTop == 800)
        #expect(controller.isFollowing)
        #expect(controller.isEndVisible)
    }

    @Test func threadStoreSessionPreservesAndClearsSavedPlaceAcrossSwitches() {
        let thread = ChatSyntheticBenchmarkThread.thread(turnCount: 10)
        let store = ThreadStore(previewThreads: [thread.summary], selectedThread: thread)

        // First open: scroll away from the end and detach.
        let first = TranscriptController(configuration: TranscriptController.testingConfiguration)
        let firstHost = FakeTranscriptHost()
        firstHost.size = CGSize(width: 300, height: 200)
        firstHost.controller = first
        first.attach(firstHost)
        first.start(store: store, threadID: thread.id)
        #expect(!first.rows.isEmpty)
        firstHost.readerScroll(toTop: 250)
        let expectedAnchor = first.savedPlace()
        #expect(expectedAnchor != nil)
        first.detach(firstHost)
        #expect(store.savedTranscriptPlace(for: thread.id) == expectedAnchor)

        // Reopen before initial alignment finishes and detach: must not erase
        // the saved place.
        let aborted = TranscriptController(configuration: TranscriptController.testingConfiguration)
        let abortedHost = FakeTranscriptHost()
        abortedHost.size = .zero
        abortedHost.controller = aborted
        aborted.attach(abortedHost)
        aborted.start(store: store, threadID: thread.id)
        aborted.detach(abortedHost)
        #expect(store.savedTranscriptPlace(for: thread.id) == expectedAnchor)

        // Reopen with a real viewport: restores the saved scroll position.
        let reopened = TranscriptController(configuration: TranscriptController.testingConfiguration)
        let reopenedHost = FakeTranscriptHost()
        reopenedHost.size = CGSize(width: 300, height: 200)
        reopenedHost.controller = reopened
        reopened.attach(reopenedHost)
        reopened.start(store: store, threadID: thread.id)
        #expect(!reopened.isFollowing)
        #expect(!reopened.isEndVisible)
        #expect(abs(reopenedHost.viewportTop - 250) < 1)

        // Jumping back to the end and detaching clears the saved place.
        reopened.jumpToEnd(animated: false)
        reopened.detach(reopenedHost)
        #expect(store.savedTranscriptPlace(for: thread.id) == nil)
    }

    @Test func restoringIntoUnderestimatedPendingMessageStaysInsideSourceAndWaitsForParse() {
        // offsetIntoSource (800) exceeds the estimated pending height (200);
        // target must remain strictly inside msg-1#pending, not skip onto tail.
        let saved = TranscriptSavedPlace(
            anchorID: "t|msg-1#2", offsetIntoRow: 50, source: "t|msg-1", offsetIntoSource: 800,
            expandedTurnIDs: [])
        let controller = TranscriptController()
        let host = FakeTranscriptHost()
        host.size = CGSize(width: 300, height: 200)
        host.controller = controller
        controller.restoreSavedPlace(saved)
        controller.attach(host)
        controller.setRows(
            [
                TranscriptRow(id: "user-0", sourceID: "user-0", kind: .notice(title: "u", text: nil)),
                TranscriptMessage(kind: .assistant, turnID: "t", ref: "msg-1").pendingRow(source: "hello"),
                TranscriptRow(id: "tail", sourceID: "tail", kind: .notice(title: "t", text: nil)),
            ],
            measuredHeights: ["user-0": 100, "t|msg-1#pending": 200, "tail": 400])

        #expect(host.viewportTop == 299)
        #expect(controller.isAwaitingInitialEnd)
        controller.canvas.alignInitialIfPossible()
        #expect(controller.isAwaitingInitialEnd)
    }

    @Test func restoringPlaceNowNearEndResumesFollowingInsteadOfWedging() throws {
        let (first, firstHost) = make(size: CGSize(width: 300, height: 200))
        first.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        // Scroll slightly above the bottom (endTop = 800, top = 740 -> 60 pt away).
        firstHost.readerScroll(toTop: 740)
        let saved = try #require(first.savedPlace())

        // Reopen in a taller viewport where row-7 + 40 is now at/past endTop (600).
        let second = TranscriptController(configuration: TranscriptController.testingConfiguration)
        let secondHost = FakeTranscriptHost()
        secondHost.size = CGSize(width: 300, height: 400)
        secondHost.controller = second
        second.restoreSavedPlace(saved)
        second.attach(secondHost)
        second.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))

        #expect(secondHost.viewportTop == 600)
        #expect(second.isEndVisible)
        #expect(second.isFollowing)
        // New content must continue to follow automatically.
        second.setHeights(["row-9": 300])
        #expect(secondHost.viewportTop == 800)
    }

    @Test func animatedJumpDuringInitialAlignmentDoesNotYankViewportAfterReveal() {
        let saved = TranscriptSavedPlace(
            anchorID: "row-1", offsetIntoRow: 20, source: "row-1", offsetIntoSource: 20,
            expandedTurnIDs: [])
        let controller = TranscriptController()
        let host = FakeTranscriptHost()
        host.animatesJumps = true
        host.size = CGSize(width: 300, height: 200)
        host.controller = controller
        controller.restoreSavedPlace(saved)
        controller.attach(host)
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        #expect(controller.isAwaitingInitialEnd)

        controller.jumpToEnd(animated: true)
        #expect(controller.canvas.endJump == nil)
        #expect(controller.canvas.pendingRestorePlace == nil)
        #expect(host.viewportTop == 800)
    }

    @Test func detachingWithNilViewportPreservesBaselineScrollPosition() {
        let (controller, host) = make()
        controller.setRows(rows(tenRows), measuredHeights: uniform(tenRows, 100))
        host.readerScroll(toTop: 340)

        // Simulate AppKit removing the document from its clip view before detach:
        // viewport becomes nil and viewportTop reads 0.
        host.size = .zero
        host.resetOffsetForDetachedClip()
        controller.detach(host)

        let saved = controller.savedPlace()
        #expect(saved?.anchorID == "row-3")
        #expect(saved?.offsetIntoRow == 40)
    }

    @Test func restoringIntoActiveStreamWaitsUntilStreamProducesRows() async throws {
        let turnID = "turn-live"
        let entryRef = "assistant-1"
        let messageID = "\(turnID)|\(entryRef)"
        let liveText = Array(repeating: "Paragraph text with enough content to span multiple blocks.", count: 8)
            .joined(separator: "\n\n")
        let summary = ThreadFixtures.summary(
            id: "live-thread", title: "Live", cwd: "/tmp", agent: ("a", "A"), status: .running,
            createdAt: .now, updatedAt: .now)
        let turn = ThreadFixtures.turn(
            id: turnID, participant: summary.participants[0].id, state: .running, startedAt: .now, settledAt: nil,
            entries: [
                ThreadFixtures.entry(ref: "user-1", kind: .userMessage, text: "Hello"),
                ThreadFixtures.entry(ref: entryRef, kind: .assistantMessage, text: liveText),
            ])
        let detail = ThreadFixtures.detail(summary: summary, turns: [turn])
        let store = ThreadStore(previewThreads: [summary], selectedThread: detail)
        let saved = TranscriptSavedPlace(
            anchorID: "\(messageID)#1", offsetIntoRow: 10, source: messageID, offsetIntoSource: 80,
            expandedTurnIDs: [])
        store.setSavedTranscriptPlace(saved, for: detail.id)

        let controller = TranscriptController()
        let host = FakeTranscriptHost()
        host.size = CGSize(width: 400, height: 200)
        host.controller = controller
        controller.attach(host)
        controller.start(store: store, threadID: detail.id)
        // A loaded test run can take longer than the 1 s readiness timeout,
        // which lands on the end; push it out so only the stream decides.
        controller.canvas.revealClockStart = ContinuousClock.now.advanced(by: .seconds(60))

        for (index, row) in controller.rows.enumerated() where row.sourceID != messageID {
            controller.canvas.storePreparedItem(
                RowLayoutBuilder.entry(
                    rowID: row.id, kind: row.kind, key: controller.canvas.currentKey(forItemAt: index),
                    style: controller.style))
        }
        controller.canvas.alignInitialIfPossible()
        #expect(controller.isAwaitingInitialEnd)

        controller.frameDidTick()
        for _ in 0..<250 where controller.isAwaitingInitialEnd {
            try await Task.sleep(for: .milliseconds(20))
        }
        #expect(!controller.isAwaitingInitialEnd)
        #expect(!controller.isFollowing)
        #expect(controller.rows.contains { $0.id == "\(messageID)#1" })
    }

    @Test func unscheduledPendingMessageEnteringViewportParsesAsynchronouslyWithoutSyncLayout() async throws {
        let controller = TranscriptController()
        let host = FakeTranscriptHost()
        host.size = CGSize(width: 400, height: 200)
        host.controller = controller
        controller.attach(host)

        let source = "First paragraph.\n\nSecond paragraph."
        let hiBlocks: [MarkdownBlock] = [.paragraph([MarkdownInline(text: "Hi")])]
        let tailBlocks: [MarkdownBlock] = [.paragraph([MarkdownInline(text: "Tail")])]
        let tallUser = TranscriptRow(id: "u0", sourceID: "u0", kind: .userMessage(hiBlocks), messageID: "u0", role: .user)
        let pendingMessage = TranscriptMessage(kind: .assistant, turnID: "t", ref: "m1")
        let pendingRow = pendingMessage.pendingRow(source: source)
        let tailRows = (0..<30).map {
            TranscriptRow(id: "t\($0)", sourceID: "t\($0)", kind: .userMessage(tailBlocks), messageID: "t\($0)", role: .user)
        }
        var initialHeights: [String: CGFloat] = ["u0": 3000, pendingRow.id: 60]
        for row in tailRows { initialHeights[row.id] = 44 }
        controller.setRows([tallUser, pendingRow] + tailRows, measuredHeights: initialHeights)
        for _ in 0..<50 where controller.isAwaitingInitialEnd {
            try await Task.sleep(for: .milliseconds(10))
        }
        host.readerScroll(toTop: 0)
        controller.setHeights(["u0": 40])
        #expect(controller.rows.contains { $0.id == pendingRow.id })

        controller.canvas.scheduleWork()

        for _ in 0..<50 where controller.rows.contains(where: { $0.id == pendingRow.id }) {
            try await Task.sleep(for: .milliseconds(20))
        }
        #expect(!controller.rows.contains { $0.id == pendingRow.id })
        #expect(controller.rows.contains { $0.id == "\(pendingMessage.id)#0" })
        #expect(controller.rows.contains { $0.id == "\(pendingMessage.id)#1" })
    }

    @Test func removingAndReaddingRowWithSameIDDropsStaleCachedLayout() {
        let controller = TranscriptController()
        let host = FakeTranscriptHost()
        host.size = CGSize(width: 400, height: 300)
        host.controller = controller
        controller.attach(host)

        let user = TranscriptRow(
            id: "u0", sourceID: "u0", kind: .userMessage([.paragraph([MarkdownInline(text: "Hi")])]),
            messageID: "u0", role: .user)
        let working1 = TranscriptRow(id: "working", kind: .working(phrase: "Pondering…"))
        controller.setRows([user, working1])
        let firstEntry = RowLayoutBuilder.entry(
            rowID: "working", kind: working1.kind, key: controller.canvas.currentKey(forItemAt: 1),
            style: controller.style)
        controller.canvas.storePreparedItem(firstEntry)
        #expect(controller.canvas.preparedEntry(forItemID: "working") != nil)

        controller.replaceRows(1..<2, with: [], heights: [:])
        #expect(controller.canvas.preparedEntry(forItemID: "working") == nil)

        let working2 = TranscriptRow(id: "working", kind: .working(phrase: "Tinkering with a much longer phrase…"))
        controller.replaceRows(1..<1, with: [working2], heights: [:])
        #expect(controller.canvas.preparedEntry(forItemID: "working") == nil)
        let secondEntry = RowLayoutBuilder.entry(
            rowID: "working", kind: working2.kind, key: controller.canvas.currentKey(forItemAt: 1),
            style: controller.style)
        controller.canvas.storePreparedItem(secondEntry)
        if let prepared = controller.canvas.preparedEntry(forItemAt: 1)?.content as? TranscriptPreparedRow,
            case .text(let textLayout, _, _) = prepared.content
        {
            #expect(textLayout.string.contains("Tinkering"))
        } else {
            Issue.record("expected text layout for working row")
        }
    }

    #if os(iOS)
        @Test func verticalDragStartingOnAccessoryButtonScrollsTranscript() {
            let controller = TranscriptController()
            let scrollView = DisplayScrollView(controller: controller.canvas)
            let button = UIButton()
            #expect(scrollView.touchesShouldCancel(in: button))
        }

        @Test func iosEditMenuPromotesCommentAndWindowDetachClearsSelection() throws {
            let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
            let scrollView = DisplayScrollView(controller: controller.canvas)
            let row = TranscriptRow(
                id: "r0", sourceID: "m",
                kind: .markdownBlock(.paragraph([MarkdownInline(text: "Hello world")]), .single),
                messageID: "m", role: .assistant)
            controller.setRows([row], measuredHeights: ["r0": 40])
            controller.setSelection(
                DisplaySelection(
                    anchor: TextPosition(itemID: "r0", offset: 0),
                    focus: TextPosition(itemID: "r0", offset: 5)))
            scrollView.menuActions = { _ in
                [DisplayMenuAction(title: "Comment…", systemImage: "text.bubble") {}]
            }

            let standardEdit = UIMenu(identifier: .standardEdit, children: [])
            let lookup = UIMenu(identifier: .lookup, children: [])
            let textRange = try #require(scrollView.textInputView.selectedTextRange)
            let menu = try #require(
                scrollView.textInputView.editMenu?(for: textRange, suggestedActions: [standardEdit, lookup]))
            #expect(menu.children.count == 3)
            #expect((menu.children[0] as? UIMenu)?.identifier == .standardEdit)
            #expect((menu.children[1] as? UIAction)?.title == "Comment…")
            #expect((menu.children[2] as? UIMenu)?.identifier == .lookup)

            scrollView.textInputView.willMove(toWindow: nil)
            #expect(controller.selection == nil)

            let r1 = TranscriptRow(
                id: "r1", sourceID: "m2",
                kind: .markdownBlock(.paragraph([MarkdownInline(text: "Second row")]), .single))
            controller.setRows([row, r1], measuredHeights: ["r0": 40, "r1": 40])
            let startOfR0 = scrollView.textInputView.beginningOfDocument
            let endOfR0 = try #require(scrollView.textInputView.position(from: startOfR0, offset: 11))
            let tokenizer = scrollView.textInputView.tokenizer
            #expect(tokenizer.isPosition(startOfR0, atBoundary: .word, inDirection: .storage(.backward)))
            #expect(!tokenizer.isPosition(startOfR0, atBoundary: .word, inDirection: .storage(.forward)))
            #expect(tokenizer.position(from: startOfR0, toBoundary: .word, inDirection: .storage(.backward)) == nil)
            #expect(tokenizer.position(from: endOfR0, toBoundary: .word, inDirection: .storage(.forward)) == nil)
        }
    #endif

    @Test func rememberedHeightsEliminateRevisitDriftAtMatchingWidth() throws {
        let first = TranscriptController(configuration: TranscriptController.testingConfiguration)
        let host = FakeTranscriptHost()
        host.size = CGSize(width: 600, height: 400)
        host.controller = first
        first.attach(host)
        let msg = TranscriptMessage(kind: .assistant, turnID: "t1", ref: "a1")
        let blocks: [MarkdownBlock] = [
            .paragraph([MarkdownInline(text: "Block one")]),
            .paragraph([MarkdownInline(text: "Block two")]),
        ]
        let parsedRows = msg.rows(from: blocks)
        first.setRows(parsedRows, measuredHeights: [parsedRows[0].id: 123, parsedRows[1].id: 234])
        let w = first.columnWidth
        let measured = [
            parsedRows[0].id: CGSize(width: w, height: 123),
            parsedRows[1].id: CGSize(width: w, height: 234),
        ]
        first.canvas.measuredItemSizes.merge(measured) { $1 }
        first.canvas.setSizes(measured)
        let snapshot = try #require(first.snapshotMeasuredHeights())
        #expect(snapshot.width == first.columnWidth)
        #expect(snapshot.itemSizes[parsedRows[0].id]?.height == 123)
        #expect(snapshot.itemSizes[parsedRows[1].id]?.height == 234)
        #expect(snapshot.groupSizes[msg.id]?.height == 357)

        let second = TranscriptController(configuration: TranscriptController.testingConfiguration)
        second.canvas.seedMeasuredSizes(snapshot)
        let secondHost = FakeTranscriptHost()
        secondHost.size = CGSize(width: 600, height: 400)
        secondHost.controller = second
        second.attach(secondHost)
        second.setRows([msg.pendingRow(source: "Block one\n\nBlock two")])
        #expect(second.canvas.layout.totalHeight == 357)

        second.replaceRows(0..<1, with: parsedRows, heights: [:])
        #expect(second.canvas.layout.frame(forItemAt: 0).height == 123)
        #expect(second.canvas.layout.frame(forItemAt: 1).height == 234)

        let third = TranscriptController(configuration: TranscriptController.testingConfiguration)
        third.canvas.seedMeasuredSizes(snapshot)
        let thirdHost = FakeTranscriptHost()
        thirdHost.size = CGSize(width: 400, height: 400)
        thirdHost.controller = third
        third.attach(thirdHost)
        third.setRows([msg.pendingRow(source: "Block one\n\nBlock two")])
        #expect(third.canvas.layout.totalHeight != 357)

        let replacedRow = TranscriptRow(
            id: parsedRows[0].id, sourceID: msg.id,
            kind: .markdownBlock(
                .paragraph([MarkdownInline(text: String(repeating: "Expanded content ", count: 80))]), .single))
        first.replaceRows(0..<1, with: [replacedRow], heights: [:])
        #expect(first.snapshotMeasuredHeights()?.itemSizes[parsedRows[0].id] == nil)
        #expect(first.canvas.layout.frame(forItemAt: 0).height != 123)
    }

    @Test func detachSavesMeasuredHeightsOffMainAndCancelsStaleSnapshots() async throws {
        let thread = ChatSyntheticBenchmarkThread.thread(turnCount: 4)
        let store = ThreadStore(previewThreads: [thread.summary], selectedThread: thread)

        let controller = TranscriptController(configuration: TranscriptController.testingConfiguration)
        let host = FakeTranscriptHost()
        host.size = CGSize(width: 600, height: 400)
        host.controller = controller
        controller.attach(host)
        controller.start(store: store, threadID: thread.id)
        let firstRowID = try #require(controller.rows.first?.id)
        let measured = [firstRowID: CGSize(width: controller.columnWidth, height: 142)]
        controller.canvas.measuredItemSizes.merge(measured) { $1 }
        controller.canvas.setSizes(measured)

        controller.detach(host)
        for _ in 0..<100 where store.transcriptMeasuredHeights(for: thread.id) == nil {
            try await Task.sleep(for: .milliseconds(5))
        }
        let persisted = try #require(store.transcriptMeasuredHeights(for: thread.id))
        #expect(persisted.itemSizes[firstRowID]?.height == 142)

        let gate = DispatchSemaphore(value: 0)
        let stale = DisplayMeasuredSizes(
            width: persisted.width, themeVersion: persisted.themeVersion,
            itemSizes: [firstRowID: CGSize(width: persisted.width, height: 99)], groupSizes: [:])
        let newer = DisplayMeasuredSizes(
            width: persisted.width, themeVersion: persisted.themeVersion,
            itemSizes: [firstRowID: CGSize(width: persisted.width, height: 288)], groupSizes: [:])
        store.saveTranscriptMeasuredHeights(for: thread.id) {
            gate.wait()
            return stale
        }
        store.saveTranscriptMeasuredHeights(for: thread.id) { newer }
        gate.signal()
        for _ in 0..<100 where store.transcriptMeasuredHeights(for: thread.id)?.itemSizes[firstRowID]?.height != 288 {
            try await Task.sleep(for: .milliseconds(5))
        }
        // The stale save, now unblocked, must not land over the newer one.
        try await Task.sleep(for: .milliseconds(30))
        #expect(store.transcriptMeasuredHeights(for: thread.id)?.itemSizes[firstRowID]?.height == 288)
    }
}

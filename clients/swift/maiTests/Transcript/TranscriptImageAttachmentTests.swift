import AquaDisplay
import CoreGraphics
import Foundation
import ImageIO
import Synchronization
import Testing
import UniformTypeIdentifiers

@testable import mai

@MainActor
struct TranscriptImageAttachmentTests {
    private static func makePNGData(width: Int, height: Int) throws -> Data {
        let cs = CGColorSpace(name: CGColorSpace.sRGB) ?? CGColorSpaceCreateDeviceRGB()
        let ctx = try #require(
            CGContext(
                data: nil, width: width, height: height, bitsPerComponent: 8, bytesPerRow: 0,
                space: cs,
                bitmapInfo: CGImageAlphaInfo.noneSkipFirst.rawValue
                    | CGBitmapInfo.byteOrder32Little.rawValue))
        ctx.setFillColor(red: 0.2, green: 0.6, blue: 0.9, alpha: 1)
        ctx.fill(CGRect(x: 0, y: 0, width: width, height: height))
        let img = try #require(ctx.makeImage())
        let data = NSMutableData()
        let dest = try #require(
            CGImageDestinationCreateWithData(data, UTType.png.identifier as CFString, 1, nil))
        CGImageDestinationAddImage(dest, img, nil)
        #expect(CGImageDestinationFinalize(dest))
        return data as Data
    }

    @Test func builderEmitsImageAttachmentRowsWithUniqueIDsZeroBandsAndZeroCLS() throws {
        let pngBase64 = try Self.makePNGData(width: 120, height: 90).base64EncodedString()
        var remoteAttachment = Attachment(
            data: nil, kind: "image", mimeType: "image/png", name: "first.png", uri: nil)
        remoteAttachment.id = "att-1"
        let inlineAttachment = Attachment(
            data: pngBase64, kind: "image", mimeType: "image/png", name: "inline.png", uri: nil)
        var userEntry = ThreadFixtures.entry(ref: "u1", kind: .userMessage, text: "Check these screenshots")
        // Duplicate fetched attachment ID in the same entry must produce unique slot IDs.
        userEntry.attachments = [remoteAttachment, remoteAttachment, inlineAttachment]
        let turn = TranscriptTurn(ThreadFixtures.turn(id: "t1", state: .completed, entries: [userEntry]))
        let builder = TranscriptBuilder(
            blocks: { _, _ in nil }, expandedTurnIDs: [], workingPhrase: "Thinking")
        let rows = builder.rows(for: [turn])

        let imageRow = try #require(rows.first {
            if case .imageAttachments = $0.kind { return true }
            return false
        })
        let style = TranscriptStyle.current()
        let estimated = HeightEstimator.estimate(imageRow, width: 600, style: style)
        let prepared = RowLayoutBuilder.prepare(imageRow.kind, width: 600, style: style)

        #expect(estimated == prepared.size.height)
        #expect(prepared.paintedBounds(in: prepared.size) == .zero)
        let slots = prepared.imageSlots()
        #expect(slots.count == 3)
        #expect(Set(slots.map(\.id)).count == 3)
        let descriptor = imageRow.accessibilityDescriptor(context: DisplayContext(appearance: .fallback))
        #expect(descriptor?.role == DisplayAccessibilityDescriptor.Role.image)
    }

    @Test func transcriptImageProviderCachesSmallImages() async throws {
        let smallBase64 = try Self.makePNGData(width: 160, height: 120).base64EncodedString()
        var remoteAttachment = Attachment(
            data: nil, kind: "image", mimeType: "image/png", name: "remote.png", uri: nil)
        remoteAttachment.id = "att-42"
        let inlineAttachment = Attachment(
            data: smallBase64, kind: "image", mimeType: "image/png", name: "local.png", uri: nil)
        let extracted = TranscriptImageAttachment.extract(from: [remoteAttachment, inlineAttachment])
        let provider = TranscriptImageProvider()
        provider.replaceInlinePayloads(extracted.inlinePayloads)
        let fetchCount = Mutex(0)
        provider.setAttachmentFetcher { id in
            #expect(id == "att-42")
            fetchCount.withLock { $0 += 1 }
            return smallBase64
        }

        // Request larger than the image's natural 160x120 size must still cache-hit on scroll-back.
        let remoteReq = DisplayImageRequest(
            key: extracted.items[0].imageKey,
            targetPixelSize: CGSize(width: 960, height: 720),
            scale: 2,
            contentMode: .aspectFit,
            dynamicRange: .constrainedHigh)
        #expect(provider.cachedImage(for: remoteReq) == nil)
        let remoteImg = try #require(await provider.loadImage(for: remoteReq, priority: .visible))
        #expect(remoteImg.width == 160)
        #expect(remoteImg.height == 120)
        #expect(provider.cachedImage(for: remoteReq) === remoteImg)
        #expect(fetchCount.withLock { $0 } == 1)

        let inlineReq = DisplayImageRequest(
            key: extracted.items[1].imageKey,
            targetPixelSize: CGSize(width: 960, height: 720),
            scale: 2,
            contentMode: .aspectFit,
            dynamicRange: .constrainedHigh)
        let inlineImg = try #require(await provider.loadImage(for: inlineReq, priority: .visible))
        #expect(inlineImg.width == 160)
        #expect(inlineImg.height == 120)
        #expect(provider.cachedImage(for: inlineReq) === inlineImg)
    }

    @Test func syntheticImageTortureThreadIncludesDecodableImageAttachments() async throws {
        let imageFeed = ChatSyntheticBenchmarkThread.imageTortureThread()
        let imageCount = imageFeed.turns.reduce(0) { sum, turn in
            sum + turn.entries.reduce(0) { entrySum, entry in
                entrySum + TranscriptImageAttachment.extract(from: entry.attachments).items.count
            }
        }
        #expect(imageCount >= 500)
        #expect(
            ChatSyntheticBenchmarkThread.devExtremeThreads()
                .map(\.summary.id)
                .contains(ChatSyntheticBenchmarkThread.imageTortureID))

        let firstEntry = try #require(imageFeed.turns.first?.entries.first)
        let extracted = TranscriptImageAttachment.extract(from: firstEntry.attachments)
        let firstItem = try #require(extracted.items.first)
        let provider = TranscriptImageProvider()
        provider.replaceInlinePayloads(extracted.inlinePayloads)
        let req = DisplayImageRequest(
            key: firstItem.imageKey,
            targetPixelSize: CGSize(width: 300, height: 300),
            scale: 2,
            contentMode: .aspectFill)
        let decoded = try #require(await provider.loadImage(for: req, priority: .visible))
        #expect(decoded.width >= 300 || decoded.height >= 300)
    }
}

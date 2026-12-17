import AquaDisplay
import CoreGraphics
import CryptoKit
import Foundation
import Synchronization

/// Where a transcript image's bytes come from: inline base64, or the daemon, which leaves
/// message attachment data out of thread snapshots and events.
nonisolated enum ChatTranscriptImageSource: Hashable {
    case inline(String)
    case fetched(attachmentID: String)
}

/// Presentation-only interpretation of provider attachments. ACP image blocks carry raw base64,
/// while data URLs are accepted defensively for providers that surface that representation instead.
nonisolated enum ChatMessageAttachmentPresentation {
    static func isImage(_ attachment: Attachment) -> Bool {
        attachment.kind.lowercased() == "image"
            || attachment.mimeType?.lowercased().hasPrefix("image/") == true
    }

    static func displayName(_ attachment: Attachment) -> String {
        if let title = attachment.title, !title.isEmpty {
            return title
        }
        if let name = attachment.name, !name.isEmpty {
            return name
        }
        return attachment.kind.isEmpty ? "Attachment" : attachment.kind
    }

    static func imageSource(for attachment: Attachment) -> ChatTranscriptImageSource? {
        if let payload = inlineImagePayload(from: attachment) {
            return .inline(payload)
        }
        if let id = attachment.id, !id.isEmpty {
            return .fetched(attachmentID: id)
        }
        return nil
    }

    static func inlineImagePayload(from attachment: Attachment) -> String? {
        if let data = attachment.data, !data.isEmpty {
            return base64Payload(from: data, acceptsRawBase64: true)
        }
        if let uri = attachment.uri, !uri.isEmpty {
            return base64Payload(from: uri, acceptsRawBase64: false)
        }
        return nil
    }

    private static func base64Payload(
        from value: String,
        acceptsRawBase64: Bool
    ) -> String? {
        guard value.prefix(5).lowercased() == "data:" else {
            return acceptsRawBase64 ? value : nil
        }
        guard
            let comma = value.firstIndex(of: ","),
            value.distance(from: value.startIndex, to: comma) <= 256,
            value[..<comma].lowercased().contains(";base64")
        else {
            return nil
        }
        let payload = value[value.index(after: comma)...]
        return payload.isEmpty ? nil : String(payload)
    }
}

/// Lightweight transcript-side descriptor for one image attachment rendered through
/// `AquaDisplay`'s GPU-composited image slots.
nonisolated struct TranscriptImageAttachment: Hashable, Sendable {
    private enum Layout {
        static let verticalInset: CGFloat = 6
        static let singleMaxWidth: CGFloat = 480
        static let singleMaxHeight: CGFloat = 360
        static let singleMinHeight: CGFloat = 120
        static let singleAspectRatioHeightOverWidth: CGFloat = 3.0 / 4.0
        static let gridSpacing: CGFloat = 8
        static let gridMaxWidth: CGFloat = 520
        static let gridMinColumnWidth: CGFloat = 140
        static let gridMinCellSize: CGFloat = 80
        static let gridMinColumns = 2
    }

    private static let fingerprintSampleBytes = 4_096
    private static let hexDigits: [UInt8] = Array("0123456789abcdef".utf8)

    let id: String
    let name: String
    let imageKey: DisplayImageKey

    static func extract(from attachments: [Attachment]?) -> (
        items: [TranscriptImageAttachment], inlinePayloads: [DisplayImageKey: String]
    ) {
        guard let attachments, !attachments.isEmpty else { return ([], [:]) }
        var items: [TranscriptImageAttachment] = []
        var payloads: [DisplayImageKey: String] = [:]
        for (index, attachment) in attachments.enumerated() {
            guard ChatMessageAttachmentPresentation.isImage(attachment),
                let source = ChatMessageAttachmentPresentation.imageSource(for: attachment)
            else { continue }
            let name = ChatMessageAttachmentPresentation.displayName(attachment)
            switch source {
            case .fetched(let attachmentID):
                let key = DisplayImageKey("attachment:\(attachmentID)")
                items.append(
                    TranscriptImageAttachment(
                        id: "attachment-\(index)-\(attachmentID)", name: name, imageKey: key))
            case .inline(let payload):
                let hex = fingerprintHex(of: payload)
                let key = DisplayImageKey("inline:\(hex):\(payload.utf8.count)")
                payloads[key] = payload
                items.append(
                    TranscriptImageAttachment(
                        id: "inline-\(index)-\(hex)", name: name, imageKey: key))
            }
        }
        return (items, payloads)
    }

    /// Computes exact image slot frames and total row height for `attachments` at `width`.
    /// Shared by `HeightEstimator` and `RowLayoutBuilder` so image attachment rows have zero CLS.
    static func layoutFrames(
        count: Int, isUser: Bool, width: CGFloat
    ) -> (height: CGFloat, frames: [CGRect]) {
        guard count > 0, width > 0 else { return (1, []) }
        if count == 1 {
            let slotWidth = min(width, Layout.singleMaxWidth)
            let slotHeight = min(
                Layout.singleMaxHeight,
                max(
                    Layout.singleMinHeight,
                    (slotWidth * Layout.singleAspectRatioHeightOverWidth).rounded(.up)))
            let x = isUser ? max(0, width - slotWidth) : 0
            return (
                Layout.verticalInset * 2 + slotHeight,
                [CGRect(x: x, y: Layout.verticalInset, width: slotWidth, height: slotHeight)]
            )
        }
        let gridWidth = min(width, Layout.gridMaxWidth)
        let columns = max(
            Layout.gridMinColumns,
            min(
                count,
                Int(floor((gridWidth + Layout.gridSpacing) / (Layout.gridMinColumnWidth + Layout.gridSpacing)))))
        let cellSize = max(
            Layout.gridMinCellSize,
            floor((gridWidth - CGFloat(columns - 1) * Layout.gridSpacing) / CGFloat(columns)))
        let totalGridWidth =
            CGFloat(columns) * cellSize + CGFloat(columns - 1) * Layout.gridSpacing
        let originX = isUser ? max(0, width - totalGridWidth) : 0
        var frames: [CGRect] = []
        frames.reserveCapacity(count)
        for index in 0..<count {
            let row = index / columns
            let col = index % columns
            let x = originX + CGFloat(col) * (cellSize + Layout.gridSpacing)
            let y = Layout.verticalInset + CGFloat(row) * (cellSize + Layout.gridSpacing)
            frames.append(CGRect(x: x, y: y, width: cellSize, height: cellSize))
        }
        let rowCount = (count + columns - 1) / columns
        let gridHeight =
            CGFloat(rowCount) * cellSize + CGFloat(max(0, rowCount - 1)) * Layout.gridSpacing
        return (Layout.verticalInset * 2 + gridHeight, frames)
    }

    // Zero-copy bounded SHA-256 fingerprint (full payload <= 12 KB; head + mid + tail slices above)
    // so main-thread entry extraction stays O(1) even for multi-megabyte base64 inline attachments.
    private static func fingerprintHex(of payload: String) -> String {
        var hasher = SHA256()
        var length = UInt64(payload.utf8.count).littleEndian
        withUnsafeBytes(of: &length) { hasher.update(bufferPointer: $0) }
        let hashedContiguously: Bool =
            payload.utf8.withContiguousStorageIfAvailable { bytes in
                updateHasher(&hasher, with: bytes)
                return true
            } ?? false
        if !hashedContiguously {
            let copy = Array(payload.utf8)
            copy.withUnsafeBufferPointer { updateHasher(&hasher, with: $0) }
        }
        let digest = hasher.finalize()
        var ascii: [UInt8] = []
        ascii.reserveCapacity(32)
        for byte in digest.prefix(16) {
            ascii.append(hexDigits[Int(byte >> 4)])
            ascii.append(hexDigits[Int(byte & 0x0F)])
        }
        return String(decoding: ascii, as: UTF8.self)
    }

    private static func updateHasher(_ hasher: inout SHA256, with bytes: UnsafeBufferPointer<UInt8>) {
        let count = bytes.count
        let sample = fingerprintSampleBytes
        if count <= sample * 3 {
            hasher.update(bufferPointer: UnsafeRawBufferPointer(bytes))
            return
        }
        guard let base = bytes.baseAddress else { return }
        hasher.update(bufferPointer: UnsafeRawBufferPointer(start: base, count: sample))
        let midOffset = (count - sample) / 2
        hasher.update(bufferPointer: UnsafeRawBufferPointer(start: base + midOffset, count: sample))
        hasher.update(bufferPointer: UnsafeRawBufferPointer(start: base + count - sample, count: sample))
    }
}

/// `AquaDisplay.DisplayImageProvider` adapter for `mai` chat transcripts.
///
/// Bridges inline base64 payloads and daemon-fetched attachments into `AquaDisplay`'s off-main
/// `DisplayImageDecoder` (producing zero-copy `IOSurface`-backed `CGImage`s) and byte-budgeted
/// `DisplayImageCache`. `AquaDisplay`'s image host schedules loads and prefetch.
nonisolated final class TranscriptImageProvider: DisplayImageProvider, @unchecked Sendable {
    static let defaultCacheMaxBytes = 128 * 1024 * 1024
    static let maximumImageBytes = 10 * 1024 * 1024
    // Allows MIME line wrapping while bounding allocation before base64 decoding runs.
    static let maximumEncodedCharacterCount =
        ((maximumImageBytes + 2) / 3 * 4) + (maximumImageBytes / 8)

    private struct State {
        var fetchAttachment: (@Sendable (String) async throws -> String?)?
        var inlinePayloads: [DisplayImageKey: String] = [:]
    }

    private let cache: DisplayImageCache
    private let state = Mutex(State())

    init(cacheMaxBytes: Int = defaultCacheMaxBytes) {
        cache = DisplayImageCache(maxBytes: cacheMaxBytes)
    }

    func setAttachmentFetcher(_ fetcher: (@Sendable (String) async throws -> String?)?) {
        state.withLock { $0.fetchAttachment = fetcher }
    }

    func registerInlinePayloads(_ payloads: [DisplayImageKey: String]) {
        guard !payloads.isEmpty else { return }
        state.withLock { st in
            for (key, payload) in payloads { st.inlinePayloads[key] = payload }
        }
    }

    func replaceInlinePayloads(_ payloads: [DisplayImageKey: String]) {
        state.withLock { $0.inlinePayloads = payloads }
    }

    @MainActor func cachedImage(for request: DisplayImageRequest) -> CGImage? {
        cache.image(for: request)
    }

    func loadImage(for request: DisplayImageRequest, priority: DisplayImagePriority) async -> CGImage? {
        if let hit = cache.image(for: request) { return hit }
        guard let payload = await resolveBase64Payload(for: request.key) else { return nil }
        guard !Task.isCancelled else { return nil }
        guard payload.utf8.count <= Self.maximumEncodedCharacterCount,
            let rawData = Data(base64Encoded: payload, options: .ignoreUnknownCharacters)
        else { return nil }
        guard !Task.isCancelled else { return nil }
        let options = DisplayImageDecoder.Options(maxDataBytes: Self.maximumImageBytes)
        guard let decoded = try? DisplayImageDecoder.decode(data: rawData, for: request, options: options) else {
            return nil
        }
        cache.insert(decoded, for: request)
        return decoded
    }

    private func resolveBase64Payload(for key: DisplayImageKey) async -> String? {
        let raw = key.rawValue
        if raw.hasPrefix("inline:") {
            return state.withLock { $0.inlinePayloads[key] }
        }
        guard raw.hasPrefix("attachment:") else { return nil }
        let attachmentID = String(raw.dropFirst("attachment:".count))
        let fetcher = state.withLock { $0.fetchAttachment }
        guard let fetcher, let payload = try? await fetcher(attachmentID) else { return nil }
        return payload
    }
}

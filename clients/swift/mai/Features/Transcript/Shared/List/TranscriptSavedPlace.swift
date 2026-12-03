import AquaDisplay
import CoreGraphics
import Foundation

/// Compact saved scroll position for a closed transcript: combines
/// `AquaCanvas`'s saved scroll anchor with the chat's expanded turn IDs.
nonisolated struct TranscriptSavedPlace: Equatable, Sendable {
    let place: CanvasSavedPlace
    let expandedTurnIDs: Set<String>

    var anchorID: String { place.anchorID }
    var offsetIntoRow: CGFloat { place.offsetIntoItem }
    var source: String { place.groupID }
    var offsetIntoSource: CGFloat { place.offsetIntoGroup }

    init(place: CanvasSavedPlace, expandedTurnIDs: Set<String>) {
        self.place = place
        self.expandedTurnIDs = expandedTurnIDs
    }

    init(
        anchorID: String, offsetIntoRow: CGFloat, source: String, offsetIntoSource: CGFloat,
        expandedTurnIDs: Set<String>
    ) {
        self.place = CanvasSavedPlace(
            anchorID: anchorID, offsetIntoItem: offsetIntoRow, groupID: source, offsetIntoGroup: offsetIntoSource)
        self.expandedTurnIDs = expandedTurnIDs
    }
}

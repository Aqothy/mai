import Observation

@Observable
final class ChatScrollState {
    // Back-deployment: avoid the isolated-deinit runtime bug (swiftlang/swift#88036).
    nonisolated deinit {}

    var isNearBottom = true
    private(set) var bottomScrollRequests = 0

    func requestScrollToBottom() { bottomScrollRequests += 1 }

    func reset() {
        isNearBottom = true
    }
}

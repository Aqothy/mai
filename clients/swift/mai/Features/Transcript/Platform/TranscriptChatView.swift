import AquaDisplay
import SwiftUI

/// A chat's transcript powered by `AquaCanvas`, on both macOS and iOS.
struct TranscriptChatView: View {
    let store: ThreadStore
    let threadID: String
    let scrollState: ChatScrollState
    let annotationModel: ChatAnnotationModel
    let forkAction: ChatForkAction?

    @State private var controller = TranscriptController()
    #if os(iOS)
        @State private var insets = EdgeInsets()
    #endif

    var body: some View {
        AquaCanvasView(
            controller: controller.canvas,
            menuActions: { context in
                let target = controller.selectionCommentTarget()
                return [
                    CanvasMenuAction(title: "Comment…", systemImage: "text.bubble") {
                        annotationModel.beginComment(
                            quote: context.selectedText, messageID: target.messageID, role: target.role)
                    }
                ]
            },
            accessoryMenu: forkAction.map { fork in { turnID in forkMenu(turnID: turnID, fork: fork) } },
            onResolveCopy: { turnID in controller.replyMarkdown(forTurnID: turnID) },
            onTapItem: { itemID, _ in controller.handleTap(itemID: itemID) },
            accessibilityLabel: "Transcript"
        )
        #if os(iOS)
            .viewportInsets(insets)
            .ignoresSafeArea(edges: .vertical)
            .onGeometryChange(for: EdgeInsets.self) { $0.safeAreaInsets } action: { insets = $0 }
        #endif
        .overlay(alignment: .top) {
            if store.isLoadingOlderTurns {
                ProgressView()
                    .controlSize(.small)
                    .padding(.top, 8)
                    .accessibilityLabel("Loading earlier messages")
                    .allowsHitTesting(false)
            }
        }
        .onAppear { controller.start(store: store, threadID: threadID) }
        .onChange(of: controller.isEndVisible, initial: true) { _, isEndVisible in
            if scrollState.isNearBottom != isEndVisible {
                scrollState.isNearBottom = isEndVisible
            }
        }
        .onChange(of: scrollState.bottomScrollRequest) { _, request in
            controller.jumpToEnd(animated: request.animated)
        }
    }

    private func forkMenu(turnID: String, fork: ChatForkAction) -> CanvasMenu {
        let prompt = store.selectedThread?.turns.first { $0.id == turnID }?.entries
            .first { $0.itemKind == .userMessage }
            .map { ChatMessage(turnID: turnID, entry: $0) }
        var items = [
            CanvasMenu.Item(title: "Fork from Here", systemImage: "arrow.triangle.branch") {
                fork(.through(turnID: turnID))
            }
        ]
        if let prompt {
            items.append(
                CanvasMenu.Item(title: "Edit Prompt in New Chat", systemImage: "pencil") {
                    fork(.before(turnID: turnID), editing: prompt)
                })
        }
        if !fork.otherAgents.isEmpty {
            items.append(
                CanvasMenu.Item(
                    title: "Continue in", systemImage: "arrow.forward.circle",
                    children: fork.otherAgents.map { agent in
                        CanvasMenu.Item(title: agent.title) { fork(.through(turnID: turnID), into: agent.id) }
                    }))
        }
        return CanvasMenu(items: items)
    }
}

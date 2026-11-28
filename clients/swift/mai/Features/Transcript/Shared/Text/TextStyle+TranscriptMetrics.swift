import AquaCanvas
import CoreGraphics

nonisolated extension TextStyle {
    static let bubbleCornerRadius: CGFloat = 18
    static let codeCornerRadius: CGFloat = 18
    static let noticeCornerRadius: CGFloat = 12

    var messageVerticalInset: CGFloat { 10 }
    var bubbleHorizontalPadding: CGFloat { 14 }
    var bubbleVerticalPadding: CGFloat { 10 }

    var codeHorizontalInset: CGFloat { 16 }
    var codeBottomInset: CGFloat { 16 }
    var codeHeaderTopInset: CGFloat { 14 }
    var codeHeaderBottomInset: CGFloat { 10 }
    var codeHeaderHeight: CGFloat {
        codeHeaderTopInset + font(.callout).lineHeight + codeHeaderBottomInset
    }

    var tableMinimumColumnWidth: CGFloat { 96 }
    var tableMaximumColumnWidth: CGFloat { 280 }
    var tableColumnSpacing: CGFloat { 24 }
    var tableCellVerticalPadding: CGFloat { 12 }
    var tableToolbarHeight: CGFloat { 44 }
}

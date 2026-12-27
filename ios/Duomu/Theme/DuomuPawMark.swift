import SwiftUI

/// Original Duomu B1 five-piece geometric paw mark matching `web/icon.svg` and `web/icon-dark.svg`.
/// Upper-right toe uses `#E35D42` brand coral accent; remaining toes and main pad use `mainColor`.
public struct DuomuPawMark: View {
    public var mainColor: Color
    public var accentColor: Color
    public var size: CGFloat

    public init(
        mainColor: Color = Color(hex: 0x111317),
        accentColor: Color = Color(hex: 0xE35D42),
        size: CGFloat = 24
    ) {
        self.mainColor = mainColor
        self.accentColor = accentColor
        self.size = size
    }

    public var body: some View {
        // Pass all three parameters because the widget uses a different default size and color.
        WidgetPawMark(
            mainColor: mainColor,
            accentColor: accentColor,
            size: size
        )
    }
}

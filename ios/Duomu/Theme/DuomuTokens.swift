import SwiftUI

/// Semantic color tokens aligned 1:1 with `DuomuTokens.kt` and `docs/design/DESIGN_SYSTEM.md`.
public struct DuomuPalette: Sendable {
    public let bg: Color
    public let bg2: Color
    public let bg3: Color
    public let line: Color
    public let line2: Color
    public let fg: Color
    public let fg2: Color
    public let fg3: Color
    public let fg4: Color
    public let accent: Color
    public let onAccent: Color
    public let attn: Color
    public let attnSoft: Color
    public let ok: Color
    public let info: Color
    public let danger: Color
    public let onDanger: Color
    public let brandAccent: Color
    public let pawMain: Color

    public static let light = DuomuPalette(
        bg: Color(hex: 0xFFFFFF),
        bg2: Color(hex: 0xF7F7F6),
        bg3: Color(hex: 0xEFEFED),
        line: Color(hex: 0xE9E9E6),
        line2: Color(hex: 0xDCDCD8),
        fg: Color(hex: 0x111111),
        fg2: Color(hex: 0x474A52),
        fg3: Color(hex: 0x5C6069),
        fg4: Color(hex: 0x80848C),
        accent: Color(hex: 0x111111),
        onAccent: Color(hex: 0xFFFFFF),
        attn: Color(hex: 0xA1490A),
        attnSoft: Color(hex: 0xFBF3E8),
        ok: Color(hex: 0x13773A),
        info: Color(hex: 0x1D4ED8),
        danger: Color(hex: 0xB42318),
        onDanger: Color(hex: 0xFFFFFF),
        brandAccent: Color(hex: 0xE35D42),
        pawMain: Color(hex: 0x111317)
    )

    public static let dark = DuomuPalette(
        bg: Color(hex: 0x0B0B0C),
        bg2: Color(hex: 0x131315),
        bg3: Color(hex: 0x1C1C1F),
        line: Color(hex: 0x232326),
        line2: Color(hex: 0x313135),
        fg: Color(hex: 0xECECEE),
        fg2: Color(hex: 0xB8BAC0),
        fg3: Color(hex: 0x8E9299),
        fg4: Color(hex: 0x64676E),
        accent: Color(hex: 0xF2F2F0),
        onAccent: Color(hex: 0x0B0B0C),
        attn: Color(hex: 0xF0A24A),
        attnSoft: Color(hex: 0x21190F),
        ok: Color(hex: 0x4ADE80),
        info: Color(hex: 0x6EA8FE),
        danger: Color(hex: 0xF26D6D),
        onDanger: Color(hex: 0x0B0B0C),
        brandAccent: Color(hex: 0xE35D42),
        pawMain: Color(hex: 0xFFFFFF)
    )

    public static func forScheme(_ scheme: ColorScheme) -> DuomuPalette {
        scheme == .dark ? .dark : .light
    }
}

public extension Color {
    init(hex: UInt32, alpha: Double = 1.0) {
        let r = Double((hex >> 16) & 0xFF) / 255.0
        let g = Double((hex >> 8) & 0xFF) / 255.0
        let b = Double(hex & 0xFF) / 255.0
        self.init(.sRGB, red: r, green: g, blue: b, opacity: alpha)
    }
}

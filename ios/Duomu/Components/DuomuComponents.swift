import SwiftUI
import SafariServices

struct DuomuCard<Content: View>: View {
    @Environment(\.colorScheme) private var colorScheme
    let content: Content

    init(@ViewBuilder content: () -> Content) {
        self.content = content()
    }

    var body: some View {
        let palette = DuomuPalette.forScheme(colorScheme)
        content
            .background(palette.bg)
            .clipShape(RoundedRectangle(cornerRadius: 14, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: 14, style: .continuous)
                    .stroke(palette.line, lineWidth: 1)
            )
    }
}

@MainActor
func disclosureIndicator(_ palette: DuomuPalette, font: Font) -> some View {
    Image(systemName: "chevron.right")
        .font(font)
        .foregroundStyle(palette.fg4)
}

struct DuomuDivider: View {
    @Environment(\.colorScheme) private var colorScheme

    var body: some View {
        let palette = DuomuPalette.forScheme(colorScheme)
        Rectangle()
            .fill(palette.line)
            .frame(height: 1)
    }
}

struct StatusPill: View {
    let label: String
    let tone: Color
    var pulsing: Bool = false

    @State private var pulseOpacity: Double = 1.0

    var body: some View {
        HStack(spacing: 5) {
            Circle()
                .fill(tone)
                .frame(width: 6, height: 6)
                .opacity(pulsing ? pulseOpacity : 1.0)
                .onAppear {
                    guard pulsing else { return }
                    withAnimation(.easeInOut(duration: 0.8).repeatForever(autoreverses: true)) {
                        pulseOpacity = 0.35
                    }
                }
            Text(label)
                .font(.caption.weight(.semibold))
                .monospacedDigit()
                .foregroundStyle(tone)
                .lineLimit(1)
        }
        .padding(.horizontal, 8)
        .padding(.vertical, 4)
        .background(tone.opacity(0.12), in: Capsule())
    }
}

struct DuomuActionButton: View {
    @Environment(\.colorScheme) private var colorScheme
    let title: String
    var primary: Bool = false
    var enabled: Bool = true
    let action: () -> Void

    var body: some View {
        let palette = DuomuPalette.forScheme(colorScheme)
        let bg = primary ? palette.accent : palette.bg
        let fg = primary ? palette.onAccent : palette.fg
        let border = primary ? palette.accent : palette.line2

        Button(action: action) {
            Text(title)
                .font(.subheadline.weight(.medium))
                .foregroundStyle(enabled ? fg : palette.fg4)
                .padding(.horizontal, 12)
                .padding(.vertical, 7)
                .frame(minHeight: 34)
                .background(enabled ? bg : palette.bg3, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
                .overlay(
                    RoundedRectangle(cornerRadius: 8, style: .continuous)
                        .stroke(enabled ? border : palette.line, lineWidth: 1)
                )
        }
        .buttonStyle(.plain)
        .disabled(!enabled)
    }
}

struct SafariWebView: UIViewControllerRepresentable {
    let url: URL

    func makeUIViewController(context: Context) -> SFSafariViewController {
        let config = SFSafariViewController.Configuration()
        config.entersReaderIfAvailable = false
        let vc = SFSafariViewController(url: url, configuration: config)
        vc.dismissButtonStyle = .done
        return vc
    }

    func updateUIViewController(_ uiViewController: SFSafariViewController, context: Context) {}
}

enum RelativeTimeFormatter {
    static func format(_ date: Date, relativeTo now: Date = Date()) -> String {
        let seconds = Int(now.timeIntervalSince(date))
        if seconds < 60 {
            return String(localized: "time.just_now", defaultValue: "刚刚")
        }
        let minutes = seconds / 60
        if minutes < 60 {
            return String(format: String(localized: "time.minutes_ago", defaultValue: "%d 分钟前"), minutes)
        }
        let hours = minutes / 60
        if hours < 24 {
            return String(format: String(localized: "time.hours_ago", defaultValue: "%d 小时前"), hours)
        }
        let days = hours / 24
        return String(format: String(localized: "time.days_ago", defaultValue: "%d 天前"), days)
    }
}

struct FlowLayout: Layout {
    var spacing: CGFloat = 8

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        let maxWidth = proposal.width ?? .infinity
        var rowWidth: CGFloat = 0
        var rowHeight: CGFloat = 0
        var totalHeight: CGFloat = 0
        var maxUsedWidth: CGFloat = 0

        for view in subviews {
            let size = view.sizeThatFits(.unspecified)
            if rowWidth > 0 && rowWidth + spacing + size.width > maxWidth {
                totalHeight += rowHeight + spacing
                maxUsedWidth = max(maxUsedWidth, rowWidth)
                rowWidth = size.width
                rowHeight = size.height
            } else {
                rowWidth = rowWidth == 0 ? size.width : rowWidth + spacing + size.width
                rowHeight = max(rowHeight, size.height)
            }
        }
        totalHeight += rowHeight
        maxUsedWidth = max(maxUsedWidth, rowWidth)
        return CGSize(width: min(maxWidth, maxUsedWidth), height: totalHeight)
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        var x = bounds.minX
        var y = bounds.minY
        var rowHeight: CGFloat = 0

        for view in subviews {
            let size = view.sizeThatFits(.unspecified)
            if x > bounds.minX && x + size.width > bounds.maxX {
                x = bounds.minX
                y += rowHeight + spacing
                rowHeight = 0
            }
            view.place(at: CGPoint(x: x, y: y), proposal: ProposedViewSize(size))
            x += size.width + spacing
            rowHeight = max(rowHeight, size.height)
        }
    }
}

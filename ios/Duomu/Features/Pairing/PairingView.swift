import SwiftUI
import UIKit
import DuomuCore

struct PairingView: View {
    @EnvironmentObject private var appState: AppState
    @Environment(\.colorScheme) private var colorScheme

    enum InputMode: String, CaseIterable {
        case link
        case manual
    }

    @State private var inputMode: InputMode = .link
    @State private var pairingLink: String = ""
    @State private var hubOrigin: String = ""
    @State private var pairingCode: String = ""
    @State private var deviceName: String = UIDevice.current.name
    @State private var isBusy: Bool = false
    @State private var errorMessage: String?
    @State private var showQRScanner: Bool = false

    var body: some View {
        let palette = DuomuPalette.forScheme(colorScheme)
        ScrollView {
            VStack(spacing: 16) {
                heroSection(palette: palette)

                if let banner = appState.pairingBannerMessage {
                    HStack(spacing: 8) {
                        Image(systemName: "exclamationmark.triangle.fill")
                            .foregroundStyle(palette.attn)
                        Text(banner)
                            .font(.footnote)
                            .foregroundStyle(palette.attn)
                            .frame(maxWidth: .infinity, alignment: .leading)
                    }
                    .padding(12)
                    .background(palette.attnSoft, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                }

                pairingCard(palette: palette)
                demoEntryCard(palette: palette)

                Text(String(localized: "pairing.footer", defaultValue: "Duomu · 自托管开发助手伴侣"))
                    .font(.caption2)
                    .foregroundStyle(palette.fg4)
                    .padding(.top, 4)
                    .padding(.bottom, 12)
            }
            .padding(.horizontal, 16)
            .padding(.top, 24)
        }
        .background(palette.bg2.ignoresSafeArea())
        .sheet(isPresented: $showQRScanner) {
            QRScannerView { scanned in
                showQRScanner = false
                handleScannedPayload(scanned)
            }
        }
    }

    private func heroSection(palette: DuomuPalette) -> some View {
        VStack(spacing: 10) {
            ZStack {
                RoundedRectangle(cornerRadius: 16, style: .continuous)
                    .fill(Color(hex: 0x111317))
                    .frame(width: 68, height: 68)
                    .shadow(color: Color.black.opacity(0.14), radius: 10, y: 4)
                DuomuPawMark(mainColor: .white, accentColor: palette.brandAccent, size: 42)
            }

            Text(String(localized: "pairing.title", defaultValue: "配对 Duomu"))
                .font(.title2.weight(.bold))
                .foregroundStyle(palette.fg)

            Text(String(
                localized: "pairing.subtitle",
                defaultValue: "连接你的自托管 Hub，在 iPhone 首页、桌面小组件与灵动岛实时处理 Duomu 提报的决策与任务进度。"
            ))
            .font(.subheadline)
            .foregroundStyle(palette.fg3)
            .multilineTextAlignment(.center)
            .padding(.horizontal, 8)
        }
        .padding(.bottom, 4)
    }

    private func pairingCard(palette: DuomuPalette) -> some View {
        DuomuCard {
            VStack(alignment: .leading, spacing: 14) {
                Button {
                    showQRScanner = true
                } label: {
                    HStack(spacing: 8) {
                        Image(systemName: "qrcode.viewfinder")
                            .font(.body.weight(.semibold))
                        Text(String(localized: "pairing.scan_qr", defaultValue: "扫描 Hub 二维码配对"))
                            .font(.body.weight(.semibold))
                    }
                    .foregroundStyle(palette.onAccent)
                    .frame(maxWidth: .infinity)
                    .frame(height: 46)
                    .background(palette.accent, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                }
                .buttonStyle(.plain)
                .disabled(isBusy)

                HStack(spacing: 8) {
                    Rectangle().fill(palette.line).frame(height: 1)
                    Text(String(localized: "pairing.or_manual", defaultValue: "或输入配对信息"))
                        .font(.caption)
                        .foregroundStyle(palette.fg4)
                    Rectangle().fill(palette.line).frame(height: 1)
                }

                Picker("", selection: $inputMode) {
                    Text(String(localized: "pairing.mode.link", defaultValue: "粘贴配对链接")).tag(InputMode.link)
                    Text(String(localized: "pairing.mode.manual", defaultValue: "手动输入地址")).tag(InputMode.manual)
                }
                .pickerStyle(.segmented)
                .disabled(isBusy)

                if inputMode == .link {
                    VStack(alignment: .leading, spacing: 6) {
                        Text(String(localized: "pairing.field.link", defaultValue: "配对地址"))
                            .font(.caption.weight(.medium))
                            .foregroundStyle(palette.fg3)
                        TextField(
                            "https://hub.example.org/?pair=CODE",
                            text: $pairingLink
                        )
                        .font(.system(.callout, design: .monospaced))
                        .textInputAutocapitalization(.never)
                        .autocorrectionDisabled()
                        .keyboardType(.URL)
                        .padding(10)
                        .background(palette.bg2, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
                        .overlay(RoundedRectangle(cornerRadius: 8, style: .continuous).stroke(palette.line2, lineWidth: 1))
                        .disabled(isBusy)
                    }
                } else {
                    VStack(alignment: .leading, spacing: 10) {
                        VStack(alignment: .leading, spacing: 6) {
                            Text(String(localized: "pairing.field.hub_url", defaultValue: "Hub 地址（HTTPS）"))
                                .font(.caption.weight(.medium))
                                .foregroundStyle(palette.fg3)
                            TextField("https://hub.example.org", text: $hubOrigin)
                                .font(.system(.callout, design: .monospaced))
                                .textInputAutocapitalization(.never)
                                .autocorrectionDisabled()
                                .keyboardType(.URL)
                                .padding(10)
                                .background(palette.bg2, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
                                .overlay(RoundedRectangle(cornerRadius: 8, style: .continuous).stroke(palette.line2, lineWidth: 1))
                                .disabled(isBusy)
                        }
                        VStack(alignment: .leading, spacing: 6) {
                            Text(String(localized: "pairing.field.code", defaultValue: "配对码"))
                                .font(.caption.weight(.medium))
                                .foregroundStyle(palette.fg3)
                            TextField("XXXX-XXXX", text: $pairingCode)
                                .font(.system(.callout, design: .monospaced))
                                .textInputAutocapitalization(.characters)
                                .autocorrectionDisabled()
                                .padding(10)
                                .background(palette.bg2, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
                                .overlay(RoundedRectangle(cornerRadius: 8, style: .continuous).stroke(palette.line2, lineWidth: 1))
                                .disabled(isBusy)
                        }
                    }
                }

                VStack(alignment: .leading, spacing: 6) {
                    Text(String(localized: "pairing.field.device_name", defaultValue: "设备名称"))
                        .font(.caption.weight(.medium))
                        .foregroundStyle(palette.fg3)
                    TextField(UIDevice.current.name, text: $deviceName)
                        .font(.callout)
                        .padding(10)
                        .background(palette.bg2, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
                        .overlay(RoundedRectangle(cornerRadius: 8, style: .continuous).stroke(palette.line2, lineWidth: 1))
                        .disabled(isBusy)
                }

                if let errorMessage {
                    Text(errorMessage)
                        .font(.footnote)
                        .foregroundStyle(palette.attn)
                }

                Button {
                    submitPairing()
                } label: {
                    HStack(spacing: 8) {
                        if isBusy {
                            ProgressView()
                                .tint(palette.fg)
                        }
                        Text(isBusy
                             ? String(localized: "pairing.submitting", defaultValue: "正在配对…")
                             : String(localized: "pairing.submit", defaultValue: "开始配对"))
                        .font(.body.weight(.semibold))
                    }
                    .foregroundStyle(canSubmit ? palette.fg : palette.fg4)
                    .frame(maxWidth: .infinity)
                    .frame(height: 44)
                    .background(canSubmit ? palette.bg : palette.bg3, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                    .overlay(RoundedRectangle(cornerRadius: 10, style: .continuous).stroke(palette.line2, lineWidth: 1))
                }
                .buttonStyle(.plain)
                .disabled(!canSubmit || isBusy)

                HStack(alignment: .top, spacing: 6) {
                    Image(systemName: "lock.shield")
                        .font(.caption)
                        .foregroundStyle(palette.fg3)
                        .padding(.top, 1)
                    Text(String(
                        localized: "pairing.trust_note",
                        defaultValue: "凭证仅保存在本机 Keychain，不进入 iCloud 备份。可在 Duomu 网页端「设备 → 连接」获取二维码或配对链接。"
                    ))
                    .font(.caption)
                    .foregroundStyle(palette.fg3)
                }
            }
            .padding(16)
        }
    }

    private func demoEntryCard(palette: DuomuPalette) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                Text(String(localized: "pairing.demo.title", defaultValue: "还没有部署 Hub？先试试演示模式"))
                    .font(.subheadline.weight(.semibold))
                    .foregroundStyle(palette.fg)
                Spacer()
                StatusPill(label: String(localized: "demo.badge", defaultValue: "模拟数据"), tone: palette.attn)
            }
            Text(String(
                localized: "pairing.demo.desc",
                defaultValue: "无需服务器或账号，离线体验全部原生能力：待确认决策、自由回复、委派 Duomu、灵动岛实况与桌面小组件。"
            ))
            .font(.caption)
            .foregroundStyle(palette.fg2)

            Button {
                Task { await appState.enterDemoMode() }
            } label: {
                Text(String(localized: "pairing.demo.enter", defaultValue: "进入免配置演示模式"))
                    .font(.subheadline.weight(.semibold))
                    .foregroundStyle(palette.attn)
                    .frame(maxWidth: .infinity)
                    .frame(height: 40)
                    .background(palette.attnSoft, in: RoundedRectangle(cornerRadius: 9, style: .continuous))
                    .overlay(RoundedRectangle(cornerRadius: 9, style: .continuous).stroke(palette.attn.opacity(0.28), lineWidth: 1))
            }
            .buttonStyle(.plain)
            .disabled(isBusy)
        }
        .padding(14)
        .background(palette.bg, in: RoundedRectangle(cornerRadius: 14, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 14, style: .continuous)
                .stroke(palette.attn.opacity(0.24), lineWidth: 1)
        )
    }

    private var canSubmit: Bool {
        guard !deviceName.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else { return false }
        switch inputMode {
        case .link:
            return !pairingLink.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        case .manual:
            return !hubOrigin.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty &&
                !pairingCode.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        }
    }

    private func handleScannedPayload(_ scanned: String) {
        pairingLink = scanned
        inputMode = .link
        errorMessage = nil
        submitPairing()
    }

    private func submitPairing() {
        errorMessage = nil
        let parsed: ParsedPairingInput
        do {
            switch inputMode {
            case .link:
                parsed = try HubOrigin.parsePairingLink(pairingLink)
            case .manual:
                parsed = try HubOrigin.parseManual(origin: hubOrigin, code: pairingCode)
            }
        } catch {
            errorMessage = String(
                localized: "pairing.error.invalid_link",
                defaultValue: "请提供有效的 HTTPS Hub 地址与配对码（例如 https://hub.example.org/?pair=CODE）。"
            )
            return
        }

        isBusy = true
        let name = deviceName.trimmingCharacters(in: .whitespacesAndNewlines)
        Task {
            defer { isBusy = false }
            do {
                try await appState.pair(origin: parsed.origin, code: parsed.code, deviceName: name)
                pairingLink = ""
                pairingCode = ""
            } catch let error as HubClientError {
                switch error {
                case .httpStatus(let code) where (400...499).contains(code):
                    errorMessage = String(localized: "pairing.error.rejected", defaultValue: "配对码无效或已过期，请在 Hub 重新生成后再试。")
                default:
                    errorMessage = String(localized: "pairing.error.unavailable", defaultValue: "无法连接 Hub，请检查网络、HTTPS 证书或地址是否正确。")
                }
            } catch {
                errorMessage = String(localized: "pairing.error.failed", defaultValue: "配对失败，请稍后重试。")
            }
        }
    }
}

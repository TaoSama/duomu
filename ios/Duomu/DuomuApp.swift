import SwiftUI
import BackgroundTasks
import DuomuCore

@main
struct DuomuApp: App {
    @UIApplicationDelegateAdaptor(AppDelegate.self) private var appDelegate
    @StateObject private var appState = AppState()
    @Environment(\.scenePhase) private var scenePhase

    nonisolated static var bgRefreshTaskIdentifier: String {
        "\(DuomuRuntimeConfig.mainBundleID).refresh"
    }

    var body: some Scene {
        WindowGroup {
            RootContainerView()
                .environmentObject(appState)
                .preferredColorScheme(resolvedColorScheme)
                .onOpenURL { url in
                    appState.handleIncomingURL(url)
                }
                .onChange(of: scenePhase, initial: true) { _, newPhase in
                    appState.handleScenePhase(newPhase)
                    if newPhase == .background {
                        Self.scheduleBackgroundRefresh()
                    }
                }
        }
        .backgroundTask(.appRefresh(Self.bgRefreshTaskIdentifier)) {
            Self.scheduleBackgroundRefresh()
            _ = await appState.performBackgroundRefresh()
        }
    }

    private var resolvedColorScheme: ColorScheme? {
        switch appState.preferences.themeMode {
        case .system: return nil
        case .light: return .light
        case .dark: return .dark
        }
    }

    nonisolated private static func scheduleBackgroundRefresh() {
        let request = BGAppRefreshTaskRequest(identifier: bgRefreshTaskIdentifier)
        request.earliestBeginDate = Date(timeIntervalSinceNow: 15 * 60)
        try? BGTaskScheduler.shared.submit(request)
    }
}

private struct RootContainerView: View {
    @EnvironmentObject private var appState: AppState
    @Environment(\.colorScheme) private var colorScheme

    var body: some View {
        let palette = DuomuPalette.forScheme(colorScheme)
        ZStack(alignment: .bottom) {
            Group {
                if appState.isAuthenticated {
                    DashboardView()
                } else {
                    PairingView()
                }
            }
            .background(palette.bg2.ignoresSafeArea())

            if let toast = appState.toastMessage {
                Text(toast)
                    .font(.subheadline.weight(.medium))
                    .foregroundStyle(palette.bg)
                    .padding(.horizontal, 16)
                    .padding(.vertical, 11)
                    .background(palette.fg, in: RoundedRectangle(cornerRadius: 12, style: .continuous))
                    .shadow(color: Color.black.opacity(0.2), radius: 10, y: 4)
                    .padding(.horizontal, 20)
                    .padding(.bottom, 16)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            }
        }
        .animation(.easeInOut(duration: 0.2), value: appState.toastMessage)
        .sheet(isPresented: Binding(
            get: { appState.activeWebURL != nil },
            set: { if !$0 { appState.activeWebURL = nil } }
        )) {
            if let url = appState.activeWebURL {
                SafariWebView(url: url)
                    .ignoresSafeArea()
            }
        }
        .alert(
            String(localized: "web.login_tip.title", defaultValue: "首次打开网页端"),
            isPresented: Binding(
                get: { appState.pendingWebRouteAwaitingTip != nil },
                set: { if !$0 { appState.pendingWebRouteAwaitingTip = nil } }
            )
        ) {
            Button(String(localized: "common.cancel", defaultValue: "取消"), role: .cancel) {
                appState.pendingWebRouteAwaitingTip = nil
            }
            Button(String(localized: "web.login_tip.continue", defaultValue: "继续打开")) {
                appState.confirmBrowserLoginTipAndOpenWeb()
            }
        } message: {
            Text(String(
                localized: "web.login_tip.message",
                defaultValue: "App 原生配对使用独立令牌，首次打开网页终端需在浏览器中单独完成一次 Hub 登录或配对，之后将自动复用 Safari 会话。"
            ))
        }
    }
}

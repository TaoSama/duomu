# Duomu Android

Duomu 的 Android 伴侣面向小米 HyperOS 3.0（Android 16，API 36）。App 首页汇总待处理事项、正在运行的任务、今天完成的任务、收件箱、电脑和定时。已看和最多三个选项的决策可在 App 内处理。会话确认与其他回复类型通过网页完成。桌面「待答信箱」和小米实时动态也可打开相应的 Duomu 页面。

## 构建

使用 JDK 21、Android SDK Platform 36 和 Build Tools 36.0.0。把 SDK 地址设为 `ANDROID_HOME`，或在本目录的 `local.properties` 设置 `sdk.dir`。从本目录运行 Gradle Wrapper。

```sh
./gradlew testDebugUnitTest lintDebug assembleDevDebug assembleProdRelease
```

| 变体 | 包名 | APK 目录 |
| --- | --- | --- |
| `devDebug` | `io.github.taosama.collie.dev` | `app/build/outputs/apk/dev/debug/` |
| `prodRelease` | `io.github.taosama.collie` | `app/build/outputs/apk/prod/release/` |

Dev 与正式版可同时安装，分别配对。生成可安装的正式版时，在构建进程提供 `ANDROID_KEYSTORE_PATH`、`ANDROID_KEYSTORE_PASSWORD`、`ANDROID_KEY_ALIAS` 和 `ANDROID_KEY_PASSWORD`。

## 配对与日常使用

1. 在已登录的 Hub 上打开「设备 → 连接」，复制「连接手机或平板」中的 HTTPS 配对链接。
2. 把链接粘贴到 App 的「配对地址」，确认设备名称后点「配对」。App 使用 Android Keystore 保护配对凭证。
3. 长按小米桌面空白处，从小部件选择「待答信箱」。可调整长宽或添加多张，并分别选择模块、筛选和显示密度。
4. 在 App 设置中允许系统通知并启用实时动态。若使用手机提醒，可在 Duomu 网页设置关闭网页推送以免重复响铃。设置底部的「运行自检」会显示通知通道和后台运行状态，并提供系统设置入口。
5. 浏览器需有同一个 Hub 的登录会话才能接续深链。可在 App 内解除配对，也可以在 Hub 的「设备」中撤销手机凭证。

任务交付直达需要支持 `#/collie?delivery=…` 的 Duomu PWA（新版网页打开后显示为 `#/duomu?delivery=…`，见 `docs/runbook/main-chat-route.md`）。较早的版本可从 Duomu 的任务面板打开交付。

App 默认开启「后台保活」（可在 App 设置中开关）。配对后启动的特殊用途前台服务通过「Duomu 运行状态」（`collie_keepalive`）常驻通知通道显示待确认、待回复、进行中、已完成四类计数，并在服务处于前台运行状态时保持后台 SSE 实时同步；SSE 连接期间按状态自适应补拉精简决策快照（前台可见且有待确认时每 3 秒、后台有待确认时每 8 秒、无待确认空闲时每 25 秒），App 从后台切回前台时也会立即单飞补拉一次决策，SSE 漏推或静默时也能尽快撤下已在别处处理的旧卡并更新计数。在系统设置中关闭「Duomu 运行状态」通道只会隐藏常驻计数通知，不会停掉保活服务与后台 SSE；若关闭 App 内的「后台保活」开关，或系统限制在后台冷启动前台服务导致服务未运行，才会回退为 App 可见时走 SSE、后台由 WorkManager 在联网时调度刷新（后台刷新时间由系统决定，下次回到前台会自动重试拉起保活服务）。在 App 设置底部的「运行自检」可检查通知权限、「Duomu 运行状态」与「Duomu 待确认提醒」通道可见性、电池/后台限制及上次退出原因。在小米 HyperOS 和 vivo OriginOS 上，从「运行自检 → 电池优化」打开 Duomu 的电池使用设置，点「允许后台使用」左侧的文字进入详情并选「无限制」，再回自检确认「已豁免」。vivo 的厂商后台耗电策略需要另行检查。可从「运行自检 → 厂商后台耗电」找到 Duomu，并按需要选择「允许后台耗电」。每项计数只跟自己的数据源：某个数据源缺失或过期时省略对应计数（不显示为 0），无法确认时不显示「空闲」，所有计数都无效时才显示「待同步」，断网显示「等待重连」；已看或选方案前会核对事项是否仍可处理，快照过期时会先自动刷新。

实时动态依次显示最新待处理事项、待回复会话、15 分钟独占窗内的新异常以及按项目分组的进行中任务。每项只在其数据源 7 分钟新鲜度窗内显示，例如任务或会话数据源暂时失败时，新鲜的待确认照常上岛，只省略缺失的计数。断网（含 SSE 读超时：Hub 宣告 10 秒心跳时按 15 秒探测死链，旧版 Hub 保持 25 秒余量）或没有新鲜事项时，直接撤回实时动态与原子岛卡片，不在岛面保留旧计数，由固定标题为「Duomu 正在后台同步」的常驻通知在正文提示「等待重连」或可用的计数。

## Android CI 与发布

Android 路径的变更触发单测、lint 和 Dev APK 构建，也可从 Actions 手动运行。发布使用独立的 `android-v*` 标签，版本名来自标签，版本号采用工作流运行编号。签名 APK 发布在对应 Android 标签，Hub 安装与自更新继续读取仓库的 Latest Release。

在 GitHub 的 `android-release` 环境配置以下 secrets。

| Secret | 用途 |
| --- | --- |
| `ANDROID_KEYSTORE_BASE64` | 正式签名 keystore 的 Base64 编码 |
| `ANDROID_KEYSTORE_PASSWORD` | Keystore 密码 |
| `ANDROID_KEY_ALIAS` | 签名密钥别名 |
| `ANDROID_KEY_PASSWORD` | 签名密钥密码 |

配置完整时，发布任务验证 APK 签名并附上 `SHA256SUMS`。缺少任一签名配置时，工作流保留可核验的 `duomu-android-unsigned.apk` 和校验和供下载。签名 APK 可在解压或下载后，用 `shasum -a 256 -c SHA256SUMS` 核对摘要。

## vivo OriginOS 原子岛（SuperX）适配

在 vivo OriginOS 6（Android 16）上，主「实时动态」通知会额外镜像为原子岛/超级岛卡片：有 1～3 个可区分待决策选项或「已看」时渲染最多 3 个直接提交按钮（template=8），选项超过 3 个或前导文案碰撞时改为渲染 1 个「打开决策」兜底按钮（template=8），其余活动渲染焦点文本卡（template=9）。直接提交按钮直接经 `DecisionNotificationActivity` 走与普通通知按钮完全相同的决策链路（安全锁屏态先由系统要求解锁再提交；解锁态直接核对 → 提交 Hub → 刷新快照 → 卡片更新/撤回，未确认或已关闭时跳转原决策）；「打开决策」按钮经 `RouteActivity` 直接跳转 Duomu 网页原决策，点击时不会提交。历史广播链路下的未确认或已关闭结果反馈并入「Duomu 待确认提醒」通道（3 分钟超时、锁屏脱敏、跨机处理同步后自动撤回未确认反馈，并清理旧 `collie_decision_feedback` 通道；受该系统通道开关影响，不受 App 内提醒开关关闭影响）。App 的界面、配对、同步与产品流程不变；非 vivo、OriginOS 6 以下或未启用自用包配置时，适配层自动休眠，全部走原有普通通知。

SuperX 的场景授权与卡片入口按**发送方 applicationId** 校验。自用包配置与场景码属于**构建期本地配置**，不写在源码里：Gradle 属性 `collie.vivo.selfusePackages` 提供逗号分隔的自用包名列表，构建时注入字符串资源供门控读取；`collie.vivo.applicationId` 可覆盖 applicationId（覆盖时 dev 变体不再追加 `.dev` 后缀，应用名显示为 Duomu）；`collie.vivo.superxScene` 可选覆盖 SuperX 场景码（省略时默认 `NAVIGATION`）。仓库默认构建（含正式包与 CI）不带自用包配置，适配层保持休眠，全部走原有普通通知。

构建自用包做本地验收时，在 `android/vivo-local.properties`（已被 `.gitignore` 忽略，不随提交传播）写入对应属性，并在构建时显式启用本地 profile：

```properties
collie.vivo.applicationId=<自用包 applicationId>
collie.vivo.selfusePackages=<自用包 applicationId>
# 可选：与上述自用包匹配的场景码；省略时默认 NAVIGATION
collie.vivo.superxScene=<SuperX 场景码>
```

```sh
# 需使用 JDK 21（见上文「构建」）
./gradlew assembleDevDebug -Pcollie.vivo.local
```

不加 `-Pcollie.vivo.local` 的普通构建（`assembleDevDebug`、`assembleProdRelease` 与 CI）始终使用 `io.github.taosama.collie(.dev)` 正式包名，与本地自用包 profile 完全隔离。也可以直接用 `-Pcollie.vivo.applicationId=… -Pcollie.vivo.selfusePackages=… -Pcollie.vivo.superxScene=…` 临时传入，无需本地文件。

APK 仍在 `app/build/outputs/apk/dev/debug/app-dev-debug.apk`。debug 签名与普通 dev 包同为本机 debug keystore，同包名覆盖安装可保留配对数据。

注意事项：

- 公开分发使用 Duomu 自有包名（`io.github.taosama.collie`）；本地自用包配置仅用于本机构建与验证，不随源码提交，不用于公开分发。
- 岛卡片内的图标与文案全部取自 Duomu 资源，始终显示 Duomu 品牌。
- 真机验收：`adb install -r` 后授予通知权限并配对 Hub；触发待决策事项，核对桌面原子岛胶囊、点胶囊展开的大卡与最多 3 个按钮、点直接提交按钮后 Hub 决策生效且岛卡随同步更新/撤回；另触发选项超过 3 个或同前缀待决策，核对显示单个「打开决策」按钮，点击后定位到原决策且在网页实际作答前保持待处理状态；`adb logcat -s DuomuSuperX:I DuomuSync:I` 可见支持探测、场景授权、发卡与限频保留日志，以及 SSE 断开、快照未应用和补拉纠正日志（日志含运行时包名，公开分享日志或截图前注意脱敏）。

## HyperOS 真机验收

评审通过后，连接 API 36 的小米真机，执行 `adb install -r app/build/outputs/apk/dev/debug/app-dev-debug.apk`。记录 ROM、Launcher 版本、桌面网格和通知权限设置。

- 添加两张待答信箱，给两张设不同模块或筛选。依次检查 4×1、4×2、4×4、2×2、2×4、1×4，覆盖浅色、深色、旋转与大字体。
- 用待你确认、会话确认、收件箱和任务交付验证 PWA 深链，覆盖浏览器已有会话与重新登录。用两个客户端重复确认同一条「已看」，另测快照过期、飞行模式及恢复联网后计数。
- 触发活跃任务与待确认，核对顶栏胶囊、点按浮卡、通知栏分卡、锁屏公开版和终态撤回。锁屏只应显示通用活动文案。用可信总量和未知总量分别核对进度样式。
- 复查熄屏待机、Doze、重启和进程回收后的同步。撤销设备凭证后，App 应回到配对，桌面旧数据和活动通知应撤回。

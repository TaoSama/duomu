# 手机界面（`web/app.css`、`web/app.js`）

## 什么算手机

单栏布局的条件是 `(max-width: 599.98px), (max-height: 500px) and (pointer: coarse)`：横着拿的手机宽 800 多，但只有 390 高，放两栏时对话区只剩一百来像素，键盘一弹就是 0。`narrow()` 和 `app.css` 里所有单栏规则用同一个查询，改一处要改全部。手机 5-Tab 导航在竖屏用底栏，横屏 `(min-width: 560px) and (max-width: 1000px) and (max-height: 500px) and (pointer: coarse)` 改为贴左 52px 图标导航轨（宽于 1000px 的触屏平板不进入这套手机横屏布局）。终端字号（`fitTerm`）只看宽度，不在此列。

横屏还要避开左右的刘海：`.side`、`.view`、底部弹层、看图和文件面板都加了 `env(safe-area-inset-left/right)`。粗指针设备按屏幕长边区分，长边不超过 1000 CSS px 时，每次展开或重新加载都收起侧栏。手动打开只在本次展开期间有效，分栏内旋转、键盘或浏览器工具栏改变高度不重置。宽度变化进入单栏（含横屏外屏）时提前收起，避免再次展开时闪现。展开时默认 268 CSS px，分隔线可触摸或鼠标拖动，双击还原。宽度限制为 222–360 CSS px，在保留侧栏最小宽度的前提下，扣除右安全区后尽量给主栏留 380 CSS px。这个区间把安全区留在各行的控件和内容旁，标题栏、页签和阅读区的背景铺到边缘。触屏分栏宽度与桌面宽度分开保存，折叠或旋转时只限制显示宽度。

iPhone 横屏收起 Safari 地址栏后，底部横条还在，`env(safe-area-inset-bottom)` 却从 21px 降到约 5px，只按它留白的底栏会被压住。`app-mobile-landscape.css` 在 iOS 手机横屏把 `--safe-b` 设为底部安全区与侧边安全区三分之一中的较大值（侧边值不随地址栏变化），主对话、会话（含日志视图）、外部会话、话题面板、侧边聊天的输入框，设置的操作栏、收件箱回复栏、弹窗底部按钮、终端按键行和文件引用行都用 `var(--safe-b, env(safe-area-inset-bottom))`，新增贴底的栏照此写；菜单、媒体查看器、知识库设置操作栏等仍只看 `env()`。终端按键行在触屏上带 `margin-bottom: -8px` 给下方输入框让位，终端模式没有输入框，要归零；底部留白按安全区减 8px、最少 8px 算，iPhone 横屏用足 `--safe-b`，键盘弹起时为 0。回归见 `scripts/test/landscape-home-indicator-browser.test.mjs`，本机用安全区覆盖模拟，不等于真机。

宽至少 600 CSS px 的非粗指针窗口也能用顶栏按钮收起或展开会话列表。桌面和屏幕长边超过 1000 CSS px 的触屏设备共用侧栏收起偏好，旋转或缩小窗口不改变这一点。桌面再次展开时按窗口宽度恢复侧栏，并给主栏留出至少 420 CSS px（右侧面板并排时）。空间不足以同时显示两块右侧面板时，保留文件预览。工作台和独立文件阅读页沿用各自的桌面布局。

## 键盘

- 手机横屏弹键盘时，终端和日志的内容区可能比上下内边距之和还矮。绝对定位的内容会撑到按键行背后，因此在此状态下去掉上下内边距，日志输入栏按原顺序排成一行，长选项、附件、粘贴和引用分别在栏内滚动。收起终端标题并收紧日志按键和输入框，为正文留出一行。Safari 键盘不改变布局视口高度，不能只靠高度媒体查询。回归见 `scripts/test/landscape-home-indicator-browser.test.mjs`。

- 手机按 `interactive-widget=resizes-content` 缩小整个视口；宽至少 600 CSS px、高至少 501 CSS px 的粗指针设备（折叠屏展开态与触屏平板）由 `web/app-mobile-keyboard.js` 在非输入态将 `meta[name=viewport]` 切为 `interactive-widget=resizes-visual`，避免键盘把视口压到 500px 以下而误切手机横屏，并给 `<html>` 加 `.split-typing` 收起消息区上方占位；iOS 不认 `interactive-widget`，只缩 `visualViewport`，`innerHeight` 和 `dvh` 都不变。所以高度一律用 `setVH` 维护的 `--vh` / `--vtop`，底部弹层用 `margin-bottom: calc(100dvh - var(--vh) - var(--vtop))` 抬到键盘上面。
- 「键盘是否打开」由 `setVH` 判断并写成 `<html class="kb-open">`（iOS 按 `innerHeight - visualViewport.height > 120` 排除双指缩放，Android 按视口明显缩矮判断），用来去掉被键盘挡住的底部安全区留白，也用来控制横屏标题栏与竖屏辅助条的收起。
- 手机横屏（`(min-width: 560px) and (max-width: 1000px) and (max-height: 500px) and (pointer: coarse)`）输入时由 `html.kb-open` 配合聚焦状态收起标题栏（限定 560px 下限避免竖屏弹键盘误隐标题栏，Android 按返回收键盘后即使焦点还在标题栏也能恢复），不要只用 `:has(textarea:focus)` 或裸高度媒体查询。顶部派出的 Agent 条带在非输入态由主对话右上角菜单里的双端独立开关控制。
- 输入框低于 16px 时 iOS 聚焦会放大页面。全局规则用了 `:where()`，任何自带 `font` 简写的输入框（登录、记忆编辑）都会把它盖掉，要在 `(pointer: coarse)` 里单独补上。
- 触屏输入时直接点发送按钮，若交给原生 `click`，输入框 `blur` 会先触发键盘收起与视口高度恢复（`--vh` / `interactive-widget=resizes-content`），把底部发送栏往下推走并吞掉首击 `click`；收件箱 `focusout` 也会在 `relatedTarget === null` 时触发重绘。统一由 `web/app-mobile-send-tap.js` 仅接管单指主键短击（多指、笔副键、滑出按钮热区、长按、`contextmenu`、触鼠交错或窗口失焦均立即释放编辑器锁，同时按接触 `gestureId` 保留为单一待收尾取消态拦截其尾随 `touchend`/`click`，并在下一次同 `pointerId` 新接触按下时退役旧 `pointerId` 避免误拦复用 ID 的笔点击），在 `pointerup` 完成首击发送并显式 `blur()` 收键盘；IME 组合态先 `blur()`，由 `compositionend` 触发发送最终文本，多久落词都会发。落词前后的 `input` 顺序因浏览器而异，所以隔一个任务再读输入框。收键盘的重排发生在 `blur()` 里，慢机上很久，计时要从它返回后算起。等待的头 950ms 收件箱和今日页的回复区都不重绘（换掉输入框就收不到落词了），到时间必须放开，否则不落词的输入法会让新消息一直不显示；这段时间里同一编辑器的重复触控、键盘 `Enter` 与表单提交合并拦截。一直不落词时不自动发拼音，约 1 秒后再点就发框里的文字。重新聚焦输入框、点别处、切换会话或窗口失焦会取消等待，文字留在框里。未确认态按草稿身份键（含 GitHub 评论/派活模式、文档评论线程与模式、表单与输入槽标识）保存，收件箱轮询重建节点后仍生效，多模式草稿互不干扰；点击防重/防穿透按手势绑定，放行无指针的键盘 Enter/辅助技术激活且不被无关后续 `pointerdown`/近处触控释放破坏；收件箱 `lockDock` 仅按 `#inbox-detail` 作用域锁住触控与等待 IME 落词期间的轮询重绘，并在 `window` `blur`、`pagehide`、`visibilitychange`（隐藏）或节点脱离 DOM 时兜底释放。回归用 `COLLIE_TEST_PLAYWRIGHT=/path/to/playwright node --test scripts/test/mobile-send-first-tap-browser.test.mjs`。

## 停在底部

对话停在最新一条时，下面的东西变高（输入框长高、待确认托盘、附件）会把最新消息顶到输入框下面。`ResizeObserver` 盯着 `.viewer`、`#log`、`#screen`，高度变小且之前在底部就贴回底部。一帧里可能连着缩好几次，滚动事件还没来得及更新 `_atBottom`，所以同时按旧高度再判断一次。

## 长按

侧栏长按 500ms 弹菜单。手指抬起时 Chromium 会补发 `mousedown` 和 `click`，`mousedown` 会把刚弹出的菜单关掉，所以菜单弹出后要在 `touchend` 上 `preventDefault()`。行上还要 `user-select: none`，否则长按会选中文字。无头 Chromium 不发 `contextmenu`，真机 Android 可能会发，两条路都要能用。

键盘弹出后，`app.js` 的 `setVH()` 会把正在输入的框滚进可见范围，范围是页面正文、输入栏和弹窗（`.auto-body, .composer, dialog`）。新的滚动容器不在这三类里时要补上，否则输入框会留在键盘后面。回归用 `scripts/test/mobile-clipped-text-browser.test.mjs`。

## 返回

PWA 没有浏览器的返回按钮，靠系统返回手势走 `history`。从通知或链接直接打开某个会话时，历史只有一条，返回会直接退出 app。所以手机冷启动到深链时，先在下面垫一条 `#/`。

盖在页面上的面板（回复串抽屉、文件预览）也要在历史里占一步，否则返回手势会把下面那一页也带走。打开时 `layerStep` 用 `pushState` 压一条同 hash 的历史，`history.state` 里的 `run` / `file` 记着这一步开着哪些面板（只记还开着的）。返回时 `route()` 看到 hash 没变，就按 `history.state` 开关面板（`syncRun`、`syncFile`）：回到打开那一步之前就关掉，前进到那一步就重新打开。手动关闭回复串或书签阅读器时立即收起面板。如果当前是阅读器的打开步，而且 Navigation API 能定位同一文档的上一条顶层历史，则跳到该步，浏览器 Forward 仍可重开。没有 Navigation API 时，有上一步就用一次 `history.back()`，让顶层返回恢复前序面板并保留 Forward。若 iframe 吃掉这次回退，360ms 后在原地清除阅读器状态。当前属于其他面板层、处于 Leader 对话，或无法回退时也原地清除，之后回到携带该阅读器的历史项时不会重开。 文件预览在自己的打开步上关闭时收回预览的历史步。若关闭的是较低一层，则原地关闭并通过 `fileShut` 避免返回旧历史项时重开。

新的 `<dialog>` 不用自己记历史。手机和触屏平板上，`app-overlay-navigation.js` 给每个 `showModal()` 打开的弹窗占一步，返回时走 `dismissDialog()`，和 Esc 同一条关闭路径：`cancel` 被拦下（正在提交、有未保存内容）时弹窗留着，并重新占一步。已经有自己历史步或路由的弹窗（任务交付、速览、分享、消息菜单）在 `routed()` 里排除，新增这类弹窗时要一起登记。有没保存的内容时返回会先问，判断用 `app-mobile-sheet.js` 的 `hasUnsavedSheetEdits()`，和下滑收起是同一套：保存按钮要带 `data-sheet-save`（或是 `type="submit"`、`.primary`）。关掉也保留内容的弹窗登记在 `SHEET_KEEPS_EDITS`；自带确认的弹窗（`hasCustomSheetGuard()`）走它自己的关闭流程，不另外问。刷新后历史步还在、弹窗已经没了，所以层 ID 带着本次加载的标识和它占的步号，刷新后遇到旧 ID 就退掉那一步。手机上重绘或程序关掉弹层时不要自己 `history.back()`：用户的返回可能已经在路上，落地前看不到，两次后退会离开页面。这一步先留着（`spent`），下次返回落地时处理：弹层消失不到 500ms 就停在本页，更久就再退一步（第一条历史除外，再退会离开应用）。这 500ms 只算主线程有空的时间：页面卡住时返回在排队，`popstate` 的时间戳要到处理时才有，不能拿来比。只有用户刚点过页面，关闭才立即还掉这一步。`@` 和 `/` 补全不占历史步。不是 `<dialog>` 的浮层在打开和关闭处调用 `syncBackLayer(key, open, hide)`。关闭菜单用 `closeMenus()`，直接写 `menu.hidden = true` 会留下一个空步。弹窗占一步后，打开它会清掉前进记录，和打开新页面一样。回归用 `scripts/test/mobile-back-layers-browser.test.mjs`。

从任务面板进入 Leader 对话时，先收回手机任务列表和详情步，再压入不继承来源 `file` / `run` / `reader` / `delivery` / `overlays` 的干净对话项；重复打开当前对话则原地重建该项。来源面板会关闭，但来源历史项不变，Back 仍能恢复。Leader 对话内的文件、回复串、话题、交付和浮层改用 `replaceState` 更新当前项，连续打开后一次 Back 回到进入任务面板之前；宽屏 `#/file` 内的文件链接也复用当前项。任务面板、header-status 和速览自己的 push 步不携带 `leaderChat`，所以从这些步打开的话题关闭时仍按普通历史步返回，不留下空步。一次性弹窗在 Forward 时只清理不可恢复的记录，不跳过 Leader 对话；叠开的可恢复浮层必须全部恢复。回归用 `COLLIE_TEST_PLAYWRIGHT=/path/to/playwright node --test scripts/test/leader-chat-navigation-browser.test.mjs`，覆盖桌面、手机、Back/Forward 和这些状态边界。

从「任务」打开「记忆」时，把当前 Tab、分组折叠和滚动位置写到原聊天历史项。返回该历史项时恢复任务面板，手动关闭面板时清掉这项记录。

速览抽屉的历史步还受设置和当前触屏断点约束；设置关闭或视口退出触屏条件时，要消化掉带 `quickView` 的旧历史步，不能只隐藏入口。打开速览时把来源阅读位置、全局搜索和提问导航写进 `quickSource`。返回恢复完成后立即从历史状态删除，之后的普通 Back 不能再次套用旧快照；主聊天的显式阅读位置只在真正向后返回且路由匹配时消费一次，避免新消息的未读定位或旧历史缓存覆盖它。Back 关闭抽屉后再 Forward 重开时，来源步上的快照可能已在首次返回被消费；每次从抽屉进入详情都要把本次来源快照暂存在返回模块，供下一次回到来源步时一次性使用。首次返回后原页的搜索、筛选和滚动仍可能变化，因此 Forward 重开抽屉时还要用当前原页状态刷新快照，并保留原 `sourceIdx`/`sourceHash`，不能把首次打开时的旧状态再次写回。外部会话重新打开后，首帧快照到达前 DOM 仍是上一个会话的消息；提问历史恢复必须等 `_msgs` 的新快照替换这层旧 DOM，再按 `at`、文本和序号补索引、更早分页、面板滚动与消息锚点。恢复期间用户按 Esc 或点外部关闭面板时，要把待恢复快照的 `panelOpen` 同步改为 `false`：历史消息和阅读锚点继续补齐，但不能擅自重开面板。回归用 `COLLIE_TEST_PLAYWRIGHT=/path/to/playwright node --test scripts/test/mobile-quickview-browser.test.mjs`，覆盖真实 Back/Forward、延迟首帧、历史请求和恢复中的手动关闭。

子页顶栏回到父页的入口（例如工作台模块左上角的「‹ 工作台」）不能直接按 `<a href="#/wb">` 新压一条历史，否则回到父页后再点返回或系统返回手势会退回刚才的模块，形成循环。`app.js` 在 `navTrail` 和 `history.state.colliePrev` 里记录每一步的上一条地址，`goWbHome()` 在上一条就是目标父页时走 `history.back()`，否则替换当前步。手机上的模块返回优先回到上一条工作台父页（今天、模块或设置），从深链打开时回模块列表。

## 底部导航的角标

角标在任何页签都要跟着变，数据只能靠推送，不能指望当前页的轮询：收件箱列表只在收件箱页每 4 秒重取，别的页签停着不动。

- 爪子：待确认数，没有时显示排给 Duomu 的事件数，随 `super` / `state` 推送更新。
- 收件箱：未读、没免打扰、没隐藏的会话数。hub 在 `/api/events` 上发 `inbox-version`（`inboxVersion`），这组会话变了才发，每次连上也先发一次；页面每收到一次就重取 `/api/inbox`（`refreshInboxBadge`），不比较值是否见过。版本里的序号由数据库触发器累加，不能改成只比较当前未读的会话：两次查看之间读掉又来新消息时集合没变，而页面已经把它标成已读，角标会一直少一个。改角标的计数口径时两边一起改。
- 重取是单线进行的，请求必须带超时：断网后复用到死连接的请求不会返回，会挡住后面所有刷新。

## 测量

44px 主要控件点击区域只适用于上述手机单栏断点或 `(pointer: coarse)` 粗指针环境，严禁作为桌面全局控件高度。桌面控件必须使用 `docs/design/DESIGN_SYSTEM.md`「控件尺寸与触控热区」列出的 32–34px 尺寸体系；原型稿或评审要求与该文件冲突时，一律以该文件为准。自动几何检查必须分别报告手机触控热区和桌面控件高度，不能用「全端至少 44px」作为通过条件。

演示站（`sh scripts/demo.sh`，`python3 -m http.server -d docs/demo`）就是真实前端，可以用 Playwright 的手机模拟（`isMobile`、`hasTouch`、iOS/Android UA）和 CDP `Emulation.setSafeAreaInsetsOverride` 模拟刘海。量的是点击区域（主要控件不小于 44px，视觉小的圆按钮用 `::after` 扩大热区）、小于 12px 的字、超出视口的元素和横向滚动。iOS 键盘只能把 `--vh` 改小来模拟，Playwright 缩小视口相当于 Android 的行为。

本地构建演示站后，用 `COLLIE_TEST_CDP=http://127.0.0.1:9222 node --test scripts/test/foldable-layout.test.mjs` 跑折叠屏回归，端口使用实际的 Chrome CDP 端口。Playwright 安装在其他目录时，可用 `COLLIE_TEST_PLAYWRIGHT` 指定模块路径。回归覆盖 709/768/820 触屏、1024 平板和 900/1440 桌面，以及切页、键盘开关、侧栏标题和模拟安全区。

# 对话框识别（确认卡片、`duomu answer`）

## agent 回复里的编号列表不是对话框

agent 答完一轮，回复末尾常是「1. … 2. …」的编号列表，或者引用了别的 worker 卡住时的弹窗，下面紧跟着空的输入框。`screenAsks` 以前只看菜单在不在屏幕底部，会把它们当成对话框，于是投递确认以为 agent 在等确认、推送发出假通知。现在的判定（`internal/duomu/herdr_dialogs.go` 的 `screenAsks`）：

- 菜单下方有空输入提示符（`❯`、`›`、`>` 独占一行）或输入框页脚（`? for shortcuts`、`shift+tab to cycle`）：不是对话框。
- 编号必须从下往上逐个减一；中间断号就是另一段文字。折行只算在 1 号以后的选项里。
- 带编号的菜单要有按键提示，或者恰好一个选择光标；不带编号的光标菜单两者都要有。

样本：`TestScreenAsksPrintedLists`（`internal/duomu/screen_test.go`）。改判定时跑一遍全部屏幕样本，对比改前改后每条的识别结果。

## 选项可以比一行话还长

Codex 启动时的升级框（0.167 实测），独立安装版的第 1 项把整条安装命令写在选项里（``› 1. Update now (runs `sh -c 's=$(curl -fsSL …) && … eval "$s"'`)``，122 字符）。`numberedRe` 原先限制选项文字最多 90 字符，这一项匹配不上，被当成提示语放进卡片标题，选项只剩 2、3。npm 安装版的第 1 项短，窄屏折行时也正常，所以只在宽屏的独立安装版出现。

- 编号选项不限长度，区分菜单和回复里的编号列表靠编号递减、按键提示、选择光标和下方没有输入框这几条，不靠长度。不带编号的光标菜单仍限 90 字符，它没有别的办法区分正文。
- 对话框没有以「?」结尾的问句时，卡片标题取第一段（对话框的标题，如 `Update available · …`、`Select Model and Effort`），不取最后一段。

样本：`internal/duomu/testdata/codex-update-*.txt`，测试 `TestCodexUpdatePrompt`。在临时 `CODEX_HOME` 里把 Codex 二进制放到 `packages/standalone/current/bin/codex` 运行，就能看到独立安装版的升级框。

## Codex 执行中提的问题是折叠的

Codex（0.172 实测）在一轮执行中调用 `request_user_input` 时，问题不弹菜单，而是折叠在输入框上方：

```
• Queued follow-up inputs
  ? 1 question
    ⇧← to answer
```

herdr 此时报 `blocked`，屏幕上却没有选项，所以卡片只剩 ↑ ↓ Esc 确认，`duomu answer` 也认不出对话框。按 `shift+left` 才会展开成带光标的编号菜单（`› 1. Red` … `enter submit ⌃] skip ⇧→ main prompt`），之后就是普通菜单。

- 读对话框一律用 `Herdr.ReadAsk`（`internal/duomu/herdr_dialogs.go`），不要直接 `Read(…, "detection", …)`：它认出折叠的问题就按一次 `shift+left`，等展开后再返回屏幕。同一窗格 3 秒内只按一次。
- 展开后别按 `shift+right` 想把它收回去：实测一次，问题按当时选中的选项（Red）作答了。

样本：`internal/duomu/testdata/codex-question-*.txt`，测试 `TestCodexQueuedQuestion`。

## Claude 的长确认框可能只显示末尾

Claude Code 全屏模式会把当前窗格放不下的命令或文件改动开头藏起来，在选项下方显示 `↑ N more lines`，它可能在按键提示的上一行或下一行。按键提示通常是 `tab to amend · esc to cancel`，较早的版本写作 `Esc to cancel · Tab to amend`；光标移到持续授权的选项时只剩 `esc to cancel`。实测 2.1.328 起有折叠提示，2.1.327 没有。Duomu 仍把它识别为待处理的弹窗，卡片标「执行命令 · 显示不全」或「改文件 · 显示不全」，只给可以直接点的 No（选项上的 `reject`），并提示「内容没有显示完整，请在终端里确认」。CLI 的 `answer WORKER esc` 或 `answer WORKER No` 在当前读屏与已记录的可见内容匹配时可以拒绝。放高窗格直到内容完整显示后，等 Duomu 重新读取弹窗再确认。

命令再长一些，Claude 一个字都不显示，两条 `╌` 线之间只写 `(value cannot be shown in full — approval withheld; one-time options only)`，也没有 `↑ N more lines`。Duomu 按同样的规则处理：不自动同意，只能点 No；认不准哪项是 No 时只能 `esc`。命令内容里恰好含这句话时，那些行左边有 `│`，仍算普通弹窗。

## 后台子代理运行时，Claude 的按键提示多一段

有后台子代理时，按键提示变成 `tab to amend · ctrl+x ctrl+k twice to stop background agents · esc to cancel`（2.1.358 实测），子代理发起的确认框标题还会带上来源，如 `Bash command · from the Explore agent`。选项下方出现不认识的文字时，解析会当成菜单已经过期、丢掉选项：herdr 仍报 `blocked`，也有卡片，但卡片没有选项，`duomu answer` 报 `isn't showing a dialog now`。

- 窗格窄时 Claude 不折行，只把 `esc to cancel` 前面那段截断成 `…`，如 `tab to amend · ctrl+x ctrl+k twice to s… · esc to cancel`、`tab to amen… · esc to cancel`。完整和截断的写法都由 `claudeKeyHint`（`internal/duomu/approval_scope.go`）识别，折叠框也用它。
- 带这段提示、或提示被截断而看不出有没有这一段的框，一律不自动同意，由人或 Router 回答（`matchDialogWithGrants`）。

样本：`internal/duomu/testdata/claude-subagent-command*.txt`，测试 `internal/duomu/claude_subagent_dialog_test.go`。

## 确认卡片不能每次重绘都重新入场

`.ask` 带入场动画 `rise`，元素一被重新插入就会再播一次。和 Duomu 对话里的线程每来一条消息、事件或 worker 状态就整块 `innerHTML` 重建，会话页里光标移动（↑↓）也会重画卡片，所以卡片原先每次都会闪一下（实测线上 60 秒重建 7 次）。

- 重绘前已在屏幕上的卡片（会话页的 `#live`，对话页按 `data-pane`），重绘后立刻加 `still` 类关掉动画，只有第一次出现才入场。
- 对话页第一次读对话框还没返回时不画「等你确认」占位行，免得它马上被卡片替换；读一次没认出对话框、而 agent 仍是 `blocked` 时先保留卡片，连续两次才撤。
- 会话页的 live 流里 `ReadAsk` 失败（经 node 的慢链路）时沿用上一份对话框，不把卡片撤掉再加回来。

## 弹窗标题里没有断点的长词会撑破弹窗

`.sheet` 弹窗是 flex 布局，flex 子项默认 `min-width: auto`，最小宽度等于内容里最长的那个词。会话名、文件路径这类标题如果是一整串没有空格的 URL，`h3` 的最小宽度会远超弹窗，把整个 form 撑宽，弹窗的 `overflow: hidden` 再把超出的部分裁掉，标题开头、正文和按钮都会被切掉。只有标题很长且中间没有断点时才出现，所以看起来是偶发的。

- `.sheet-head h3` 和 `.ask-text` 设了 `min-width: 0; overflow-wrap: anywhere`，长词会在弹窗里折行。往弹窗里放会话名、路径等外部文本时，确认所在元素也能这样折行。

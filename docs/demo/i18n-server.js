/* Duomu i18n — pure-frontend localizers for server-emitted quota, event and status strings.
   Loaded last among i18n scripts so applyDOM() runs once all dictionaries are registered. */
(() => {
  "use strict";
  const I = globalThis.DuomuI18n;
  if (!I) return;

  const QUOTA_EXACT = {
    "订阅用量": "Subscription usage",
    "订阅额度": "Subscription quota",
    "今日用量": "Today's usage",
    "查看明细": "Details",
    "历史不足": "Limited history",
    "今日": "Today",
    "其他在线电脑": "Other online computers",
    "用量 · 未检测到订阅": "Usage · No subscriptions detected",
    "用量 · 暂不可用": "Usage · Unavailable",
    "未检测到登录": "No active sign-in",
    "暂未检测到已登录的本地订阅": "No signed-in local subscriptions detected",
    "点击卡片切换顶栏显示": "Click a card to pin in header",
    "跟随模型": "Follow model",
    "模型负载": "Model load",
    "低负载": "Low load",
    "中负载": "Medium load",
    "高负载": "High load",
    "未知": "Unknown",
    "顶栏自动跟随当前会话模型": "Automatically follow current session model",
    "全部": "All",
    "顶栏同时展示全部订阅": "Show all subscriptions in header",
    "可用": "Available",
    "受限": "Limited",
    "耗尽": "Exhausted",
    "缓存": "Cached",
    "部分缓存": "Partial cache",
    "已重置": "Reset",
    "待刷新": "Refresh needed",
    "即将重置": "Resetting soon",
    "等待刷新": "Waiting to refresh",
    "等待本机 Agent 刷新": "Waiting for local agent refresh",
    "缓存已过期 · 等待刷新": "Cache expired · Waiting to refresh",
    "使用缓存": "Using cached data",
    "节点暂离线": "Node offline",
    "节点读取超时或隧道断开": "Node read timed out or tunnel disconnected",
    "节点版本较旧，升级后支持订阅用量": "Older node version; update to support subscription usage",
    "节点采集超时": "Node collection timed out",
    "暂不可达，稍后自动重试": "Temporarily unreachable, retrying soon",
    "强制刷新超时，请稍后重试": "Force refresh timed out, please retry",
    "构造查询请求失败": "Failed to build usage request",
    "请求用量接口超时或网络不可达": "Usage API timed out or unreachable",
    "用量接口请求频率受限，稍后自动重试": "Usage API rate limited, retrying soon",
    "用量接口限流，已自动退避": "Usage API rate limited, backing off",
    "用量接口返回格式无法解析": "Unable to parse usage API response",
    "使用本地会话快照（在线接口不可达）": "Using local session snapshot (online API unreachable)",
    "未能连接 Antigravity 用量接口": "Unable to reach Antigravity usage API",
    "上游暂未返回额度窗口": "Upstream returned no quota windows",
    "本地凭据读取失败": "Failed to read local credentials",
    "拉取模型额度超时": "Model quota request timed out",
    "模型额度返回格式无法解析": "Unable to parse model quota response",
    "采集超时": "Collection timed out",
    "已限流": "Rate limited",
    "读取失败": "Read failed",
    "暂不可用": "Unavailable",
    "需升级节点": "Node update required",
    "采集失败": "Collection failed",
    "今日无用量": "No usage today",
    "月": "Month",
    "加量": "Boost",
    "周": "Week",
    "日": "Day",
  };

  const QUOTA_WINDOW_LABELS = {
    "月": "Month",
    "加量": "Boost",
    "周": "Week",
    "日": "Day",
  };

  function localizeQuotaSegment(raw) {
    if (Object.prototype.hasOwnProperty.call(QUOTA_EXACT, raw)) return QUOTA_EXACT[raw];
    let s = raw;
    s = s.replace(/^点击取消固定\s+(.+?)，恢复跟随当前会话模型$/, "Click to unpin $1 and follow the current session model");
    s = s.replace(/^点击在顶栏固定显示\s+(.+)$/, "Click to pin $1 in the header");
    s = s.replace(/^已扫描\s+(\d+)\s*台在线电脑$/, "Scanned $1 online computers");
    s = s.replace(/^(\d+)\s*台今日无用量$/, "$1 idle today");
    s = s.replace(/^(\d+)\s*台在线电脑$/, "$1 online computers");
    s = s.replace(/^(\d+)\s*台电脑$/, "$1 computers");
    s = s.replace(/^(\d+)\s*个订阅$/, "$1 subscriptions");
    s = s.replace(/^节点返回 HTTP (\d+)$/, "Node returned HTTP $1");
    s = s.replace(/^用量接口返回 HTTP (\d+)$/, "Usage API returned HTTP $1");
    s = s.replace(/^模型额度接口返回 HTTP (\d+)$/, "Model quota API returned HTTP $1");
    s = s.replace(/^部分窗口使用缓存（([^）]+)）$/, (_, inner) => {
      const parts = inner.split("、").map((p) => {
        const m = p.match(/^(.+?)\s+([^\s]+)\s*前$/);
        if (m) return `${localizeQuotaSegment(m[1])} ${m[2]} ago`;
        return localizeQuotaSegment(p);
      });
      return `Partial cache (${parts.join(", ")})`;
    });
    s = s.replace(/^使用缓存：(.+)$/, (_, rest) => `Cached: ${localizeQuotaSegment(rest)}`);
    s = s.replace(/^使用缓存（([^）\s]+)\s*前）$/, "Cached ($1 ago)");
    s = s.replace(/^缓存\s+([^\s]+)\s*前$/, "Cached $1 ago");
    s = s.replace(/^原重置于\s+(.+)$/, "Reset at $1");
    s = s.replace(/^缓存已过期$/, "Cache expired");
    s = s.replace(/：缓存已过期，等待刷新$/, ": Cache expired, waiting to refresh");
    s = s.replace(/(\d+)\/(\d+)\s*可用/g, "$1/$2 available");
    s = s.replace(/：\s*剩余\s+(\d+%)\s*（已用\s*(\d+%)）/g, ": $1 left ($2 used)");
    s = s.replace(/剩余\s+(\d+%)\s*（已用\s*(\d+%)）/g, "$1 left ($2 used)");
    s = s.replace(/(^|\s)剩\s*(\d+%)(?=$|\s)/g, "$1$2 left");
    s = s.replace(/(^|\s)用\s*(\d+%)(?=$|\s)/g, "$1$2 used");
    s = s.replace(/（已用\s*(\d+%)）/g, " ($1 used)");
    s = s.replace(/^剩余\s+(.+)$/, "$1 left");
    s = s.replace(/预计\s+(.+?)\s+恢复/g, "Expected reset $1");
    s = s.replace(/即将重置（([^）]+)）/g, "Resetting soon ($1)");
    s = s.replace(/(\S+)\s*后（([^）]+)）/g, "in $1 ($2)");
    s = s.replace(/(\S+)\s*后重置/g, "Resets in $1");
    s = s.replace(/^重置\s+/, "Resets ");
    s = s.replace(/^今日\s+/, "Today ");
    s = s.replace(/^预计全天\s*≈\s*(\S+)$/, "Est. full day ≈ $1");
    s = s.replace(/^平时全天\s+(\S+)$/, "Usual day $1");
    s = s.replace(/^部分覆盖\s+(\d+\/\d+)$/, "Partial coverage $1");
    s = s.replace(/^比平时\s*([+-]\d+%)$/, "$1 vs usual");
    s = s.replace(/^与平时持平$/, "On pace");
    s = s.replace(/缓存\s*(\d+(?:\.\d+)?%)/g, "Cache $1");
    s = s.replace(/(\S+)\s*次请求/g, "$1 requests");
    s = s.replace(/读\s*(\S+)\s*\/\s*写\s*(\S+)/g, "Read $1 / Write $2");
    s = s.replace(/^读\s*(\S+)$/, "Read $1");
    s = s.replace(/^写\s*(\S+)$/, "Write $1");
    s = s.replace(/\s+已重置$/g, " reset");
    s = s.replace(/\s+待刷新$/g, " stale");
    s = s.replace(/(?:^|\s)(月|加量|周|日)(?=$|\s|:)/g, (m, k) => m.slice(0, m.length - k.length) + QUOTA_WINDOW_LABELS[k]);
    s = s.replace(/^订阅用量$/, "Subscription usage");
    return s;
  }

  function localizeQuotaText(text) {
    if (I.getLang() !== "en" || !text) return String(text ?? "");
    const raw = String(text);
    if (Object.prototype.hasOwnProperty.call(QUOTA_EXACT, raw)) return QUOTA_EXACT[raw];
    if (raw.includes("·")) {
      return raw.split(/\s*·\s*/).map((part) => localizeQuotaSegment(part)).join(" · ");
    }
    return localizeQuotaSegment(raw);
  }

  function localizeConfirmCounts(s) {
    return String(s || "")
      .replace(/已办\s+(\d+)\s*项/g, "$1 done")
      .replace(/重试未办\s+(\d+)\s*项/g, "retrying $1 pending")
      .replace(/不确定\s+(\d+)\s*项未重放/g, "$1 uncertain (not replayed)")
      .replace(/不确定\s+(\d+)\s*项/g, "$1 uncertain")
      .replace(/已取消\s+(\d+)\s*项/g, "$1 canceled")
      .replace(/已过期\s+(\d+)\s*项/g, "$1 expired")
      .replace(/，/g, ", ");
  }

  function localizeConfirmItems(s) {
    return String(s || "")
      .replace(/：未办（将重试）/g, ": pending (will retry)")
      .replace(/：不确定（不重放，请核对）/g, ": uncertain (not replayed — please check)")
      .replace(/：已办/g, ": done")
      .replace(/：已取消/g, ": canceled")
      .replace(/：已过期/g, ": expired")
      .replace(/；/g, "; ");
  }

  function localizeEventText(text) {
    if (I.getLang() !== "en" || !text) return String(text ?? "");
    let s = localizeDraftNotice(text);
    s = s.replace(/^(?:Duomu|Collie) 正在重启/, "Duomu is restarting");
    s = s.replace(/^已取消\s+(.+?)\s+启动$/, "Cancelled $1 startup");
    s = s.replace(/^定时任务触发：/, "Timer triggered: ");
    s = s.replace(/^定时触发：/, "Timer triggered: ");
    s = s.replace(/^「(.+?)」在回复前已停止，这条请求未发回外部会话。$/, "“$1” was stopped before replying, so this request was not sent back.");
    s = s.replace(/^该外部会话在回复前已停止，这条请求未发回外部会话。$/, "This external conversation was stopped before replying, so this request was not sent back.");
    s = s.replace(/^「(.+?)」的旧会话还在运行，先停掉它再重试$/, "The previous session for “$1” is still running — stop it first, then retry");
    s = s.replace(/^旧会话还在运行，先停掉它再重试$/, "The previous session is still running — stop it first, then retry");
    s = s.replace(/^已自动换到 (.+) 答完 · 「(.+)」$/, "Switched to $1, answered · “$2”");
    const partialRetry = s.match(/^已切至 (.+?) 只重试未办确认动作（([^）]+)）：(.+)$/);
    if (partialRetry) {
      return `Switched to ${partialRetry[1]} to retry pending confirmed actions only (${localizeConfirmCounts(partialRetry[2])}): ${localizeConfirmItems(partialRetry[3])}`;
    }
    const deliverFail = s.match(/^没能把消息送进 (.+?) 的终端（([^）]+)）(「[^」]*」)?：([^\n]+)(\n[\s\S]*)?$/);
    if (deliverFail) {
      const [, who, meta, preview = "", reason, rest = ""] = deliverFail;
      const metaEn = meta
        .replace(/^已自动重试 (\d+) 次，/, "retried $1×, ")
        .replace(/^共 (\d+) 条，已自动重试，涵盖 /, "$1 messages, retried, ")
        .replace(/^共 (\d+) 条，涵盖 /, "$1 messages, ")
        .replace(/、/g, ", ");
      const prevEn = preview ? ` ${preview.replace(/^「/, "“").replace(/」$/, "”")}` : "";
      const restEn = rest
        ? rest.replace(/^(- #[^\s「：]+)(「[^」]*」)?：(.+)$/gm, (_, id, p = "", r) =>
          `${id}${p ? ` ${p.replace(/^「/, "“").replace(/」$/, "”")}` : ""}: ${localizeServerText(r)}`)
        : "";
      return `Could not deliver to ${who}'s terminal (${metaEn})${prevEn}: ${localizeServerText(reason)}${restEn}`;
    }
    return localizeRouterSyncText(s);
  }

  // What the hub says of a draft your assistant asked for (assistant_draft.go).
  function localizeDraftNotice(text) {
    if (I.getLang() !== "en" || !text) return String(text ?? "");
    if (text === "回复草稿") return "Reply draft";
    const failed = String(text).match(/^你要的回复草稿没写成：(.+)$/s);
    return failed ? "Couldn't write the reply draft you asked for: " + localizeServerText(failed[1])
      : String(text).replace(/^这次没有写出新草稿。(助手说：)?/, (_, said) => "No new draft was written this time." + (said ? " The assistant said:" : ""));
  }

  // Notices of directory sync: a heading, then a line per file. The names of
  // files and computers stay as they are.
  const routerSyncHeadings = [
    [/^目录同步发现 (\d+) 份文件在两台电脑上改得不一样，两份都留着，需要合并：$/, (_, n) => `Directory sync: ${n} ${n === "1" ? "file was" : "files were"} edited on both computers. Both versions are kept and need merging:`],
    [/^目录同步跳过了 (\d+) 份超过 (\d+) MB 的文件，两边都保持原样：$/, (_, n, mb) => `Directory sync skipped ${n} ${n === "1" ? "file" : "files"} over ${mb} MB. Both computers keep what they have:`],
    [/^(.+) 的磁盘空间不足，目录同步已暂停。请清理这台电脑，之后每 (\d+) 分钟自动再试。$/, (_, name, min) => `${routerSyncComputer(name)} is out of disk space. Directory sync is paused. Free up space there; it retries every ${min} minutes.`],
    [/^(.+) 的磁盘空间不足，超过 (\d+) MB 的文件暂停同步，其余文件照常。请清理这台电脑，之后每 (\d+) 分钟自动再试。$/, (_, name, mb, min) => `${routerSyncComputer(name)} is out of disk space. Files over ${mb} MB are paused, the rest still sync. Free up space there; it retries every ${min} minutes.`],
    [/^(.+) 读写文件出错，目录同步连续 (\d+) 次没有完成。请检查这台电脑的磁盘和目录权限，恢复后会自动继续。$/, (_, name, n) => `${routerSyncComputer(name)} cannot read or write files. Directory sync failed ${n} times in a row. Check the disk and folder permissions there; it resumes by itself.`],
  ];
  const routerSyncLines = [
    [/^- router\/(.+)：原位置是 (.+) 的版本，(.+) 的版本在 router\/(.+)$/, (_, p, kept, other, archive) => `- router/${p}: has the version from ${routerSyncComputer(kept)}; the one from ${routerSyncComputer(other)} is in router/${archive}`],
    [/^- router\/(.+)：在 (.+) 上被删，但 (.+) 上改过，已留下改过的版本$/, (_, p, by, editor) => `- router/${p}: deleted on ${routerSyncComputer(by)} but edited on ${routerSyncComputer(editor)}; the edited version is kept`],
    [/^- (.+) 上的 router\/(.+)（(\d+) MB）$/, (_, name, p, mb) => `- router/${p} on ${routerSyncComputer(name)} (${mb} MB)`],
    [/^- 另有 (\d+) 份$/, (_, n) => `- and ${n} more`],
  ];
  function routerSyncComputer(name) {
    return name === "主服" || name === "主站" ? "Primary" : name;
  }
  function localizeRouterSyncText(text) {
    const [heading, ...lines] = text.split("\n");
    const known = routerSyncHeadings.find(([re]) => re.test(heading));
    if (!known) return text;
    return [heading.replace(...known), ...lines.map((line) => {
      const rule = routerSyncLines.find(([re]) => re.test(line));
      return rule ? line.replace(...rule) : line;
    })].join("\n");
  }

  function localizeServerText(text) {
    if (I.getLang() !== "en" || !text) return String(text ?? "");
    const raw = String(text);
    if (Object.prototype.hasOwnProperty.call(QUOTA_EXACT, raw)) return QUOTA_EXACT[raw];
    const map = {
      "登录 · 选择认证方式": "Sign-in · Choose auth method",
      "执行命令 · 显示不全": "Run command · Not shown in full",
      "改文件 · 显示不全": "Edit file · Not shown in full",
      "条款确认 · 数据使用": "Terms · Data use",
      "请求格式无效": "Invalid request format",
      "缺少会话窗格标识，请刷新后再试": "Missing session pane ID — refresh and try again",
      "暂时无法连接终端服务，请稍后再试": "Terminal service unavailable — please try again later",
      "Duomu 正在启动、交接或处理消息，请稍后再试": "Duomu is starting, handing over, or busy — please try again later",
      "目标电脑未响应，请检查设备连接": "The target computer did not respond — check its connection",
      "Duomu 正在交接或重启，请稍后再试": "Duomu is handing over or restarting — please try again later",
      "无法确认目标电脑上的会话状态，请检查设备连接": "Could not verify session status on the target computer — check device connection",
      "会话已变化，请刷新后再试": "Session changed — refresh and try again",
      "无法读取终端屏幕，请稍后再试": "Could not read terminal screen — please try again later",
      "Duomu 当前不在登录认证页，请使用重启或切换 Agent": "Duomu is not on a sign-in prompt — use Restart or Switch Agent",
      "未能关闭登录窗格，请稍后再试": "Could not close the sign-in pane — please try again later",
      "未能确认原会话的工作区": "Could not confirm the session workspace",
      "无法确认原会话属于当前 Duomu": "Could not confirm the session belongs to this Duomu",
      "未能关闭原会话": "Could not close the session",
      "已经处理过了": "Already resolved",
      "内容没有显示完整，请在终端里确认": "Not shown in full. Confirm in the terminal.",
      "这条确认已经处理": "This confirmation has already been resolved",
      "请从卡片上选择一项": "Please select an option from the card",
      "没有这个选项": "Option not found",
      "没有这个决策": "Decision not found",
      "决策状态暂时读取失败，请稍后重试": "Could not read decision status — please try again later",
      "对话框已变化": "The dialog has changed",
      "对话框已经变化": "The dialog has changed",
      "对话框已经变化，请重新查看后再选": "The dialog has changed — review it again before choosing",
      "对话框变了，打开页面看看": "The dialog has changed — check the page",
      "请刷新对话框后再选": "Please refresh the dialog before choosing",
      "这条命令需要你逐次确认": "This command requires manual confirmation each time",
      "倒计时已结束或不存在": "Countdown has ended or does not exist",
      "已经自动选择，无法取消": "Already auto-picked and cannot be cancelled",
      "没有可改选的自动选择": "No automatic selection available to override",
      "令牌不对": "Invalid token",
      "配对码无效或已过期": "Pairing code is invalid or expired",
      "配对失败": "Pairing failed",
      "这个配对码不是给手机或浏览器用的": "This pairing code is not for a phone or browser",
      "这个配对码不是给电脑用的": "This pairing code is not for a computer",
      "离线": "Offline",
      "在线": "Online",
      "运行中": "Running",
      "已停止": "Stopped",
      "未安装": "Not installed",
      "Claude 桌面版": "Claude Desktop",
      "Codex 桌面版": "Codex Desktop",
      "Antigravity 桌面版": "Antigravity Desktop",
      "找不到这条草稿": "Draft not found",
      "已有新的草稿，这一份不再发送": "There is a newer draft, so this one won't be sent",
      "这条草稿只能到收件箱里发送": "This draft can only be sent from the inbox",
      "没有内容": "It came back empty",
      "AI 起草超时，请重试": "AI drafting timed out — try again",
      "当前会话授权已变更，草稿已取消": "Access to this conversation changed, so the draft was cancelled",
      "起草之后你已经回复过，还要发就再点一次": "You have replied since this was drafted. Press again to send it anyway",
      "这条草稿正在发送": "This draft is being sent",
      "这条草稿已经发送过了": "This draft has already been sent",
      "这条草稿可能已经发出，请先到原会话核对": "This draft may have been sent — check the conversation first",
      "要发往的位置和草稿上写的不一致，没有发出": "This would go somewhere other than the draft says, so nothing was sent",
      "草稿在别处改过，这次修改没有存上": "The draft was changed elsewhere, so this edit was not saved",
      "草稿刚被改过，请核对后再发": "The draft has just been changed — check it before sending",
      "原消息已变成话题，请刷新后再发": "The original message has become a topic — refresh the page before sending",
      "草稿在别处改过，请刷新后再发": "The draft was changed elsewhere — refresh the page before sending",
      "扩展没在运行，无法发送": "The extension is not running, so nothing was sent",
      "找不到对应的失败请求": "Failed request not found",
      "仅支持外部专属会话的请求": "Only external dedicated conversation requests are supported",
      "找不到对应的外部会话": "External conversation not found",
      "该会话未开启专属助手": "Dedicated assistant is not enabled for this conversation",
      "该请求正在投递中，请稍候": "This request is currently being delivered; please wait",
      "该请求正在换通道重试中，请稍候": "Channel switch retry is already in progress; please wait",
      "该会话正在处理其他请求，请等待当前回合完成后再试": "This conversation is busy with another request — wait for the current turn to finish",
      "飞书会话授权已变更，无法重试": "Feishu conversation authorization changed and cannot be retried",
      "该飞书机器人已配置独立专属通道": "This Feishu bot uses its own dedicated channel",
      "该飞书机器人已限制工作目录，不能切换至其他电脑": "This Feishu bot is restricted to its working directory and cannot switch to another computer",
      "派活默认通道启动选项无效": "Invalid dispatch default launch options",
      "目标通道的启动别名在目标电脑上不可用": "The launch alias is unavailable on the target computer",
      "所选备用通道已停用、修改或删除，请重新选择": "The selected backup channel was disabled, changed, or removed — please choose another",
      "所选备用通道已变更，请重新选择": "The selected backup channel changed — please choose another",
      "该请求已发出或正在发送答复，无法重复重试": "A reply for this request has already been sent or is in progress",
      "旧会话还在运行，先停掉它再重试": "The previous session is still running — stop it first, then retry",
      "回答已经写好，但没能发回，请稍后再试": "The answer is ready but couldn't be sent back. Try again shortly",
      "这一轮已经对外执行过动作，不能再换通道重试": "This turn already took an outside action, so it can't be retried on another channel",
      "这个确认动作已经办过了，无需再重试": "This confirmed action has already been completed — no need to retry",
      "这个确认动作结果不明，暂不重放，请先到飞书核对是否已发出": "Outcome of this confirmed action is uncertain — not replaying. Please check Feishu first.",
      "未知通道，请刷新后重试": "Unknown channel — refresh and try again",
      "目标通道未配置有效的 Agent": "Target channel has no valid agent configured",
      "无法加载待重放请求": "Could not load the request to replay",
      "重放队列保存失败": "Failed to save retry queue",
      "Token 统计未启用": "Token stats are not enabled",
      "无法读取注意力汇总": "Could not load the attention summary",
      "输出达到长度上限被截断": "Response cut off at output token limit",
      "输出触发安全策略被截断": "Response cut off by safety filter",
      "输出未完成被截断": "Response cut off before completion",
      "生成未完成（达到长度上限被截断），请重试或缩短输入后继续": "Response cut off at output token limit — try again or shorten the input",
      "生成未完成（内容触发安全策略被截断）": "Response cut off by safety filter",
      "生成未完成（模型异常中止）": "Response cut off before completion",
      "Codex 正在会话恢复列表，请先在终端里选择要恢复的会话": "Codex is on the resume-session list — pick a session in the terminal first",
      "Codex 终端当前被面板挡住且未能自动关闭，请先在终端关闭后再发": "A Codex panel is covering the input and could not be closed automatically — close it in the terminal and try again",
      "Codex 终端正打开输入面板，未自动关闭，请先在终端关闭后再发": "Codex has an input panel open — close it in the terminal first before sending",
      "Codex 终端输入框里已有未发送的草稿，已保留草稿未发送，请先在终端处理": "Codex already has an unsent draft in the terminal input — draft was kept and nothing was sent",
    };
    if (Object.prototype.hasOwnProperty.call(map, raw)) return map[raw];
    const codexPrefix = raw.match(/^(?:codex_resume_picker|codex_panel_open|codex_panel_manual|codex_draft_present):\s*(.+)$/);
    if (codexPrefix) return localizeServerText(codexPrefix[1]);
    const codexOpenPanel = raw.match(/^Codex 终端当前被 (.+?) 面板挡住且未能自动关闭，请先在终端关闭后再发$/);
    if (codexOpenPanel) return `Codex has the ${codexOpenPanel[1]} panel covering the input and could not close it automatically — close it in the terminal and try again`;
    const codexManualPanel = raw.match(/^Codex 终端正打开 (.+?) 面板，未自动关闭，请先在终端关闭后再发$/);
    if (codexManualPanel) return `Codex has the ${codexManualPanel[1]} panel open — close it in the terminal first before sending`;
    const truncatedStop = raw.match(/^生成未完成（模型异常中止：([^）]+)）$/);
    if (truncatedStop) return `Response cut off (stopped with ${truncatedStop[1]})`;
    const allFailed = raw.match(/^主通道及\s*(\d+)\s*个备用通道均失败[（(](.+)[）)]$/);
    if (allFailed) return `Primary and ${allFailed[1]} backup(s) failed (${localizeAlertText(allFailed[2])})`;
    const offlineMachine = raw.match(/^目标电脑\s+(.+?)\s+当前离线$/);
    if (offlineMachine) return `Target computer ${offlineMachine[1]} is currently offline`;
    const missingAgent = raw.match(/^目标电脑未安装\s+(.+)$/);
    if (missingAgent) return `Target computer does not have ${missingAgent[1]} installed`;
    const unconfirmed = raw.match(/^选择结果未确认，请查看终端（(.+)）$/);
    if (unconfirmed) return `Selection not confirmed — check the terminal (${unconfirmed[1]})`;
    const uncertainBlocked = raw.match(/^确认动作结果不明，暂不重放，请先到飞书核对（([^）]+)）：(.+)$/);
    if (uncertainBlocked) {
      return `Outcome of confirmed actions is uncertain — not replaying. Please check Feishu first (${localizeConfirmCounts(uncertainBlocked[1])}): ${localizeConfirmItems(uncertainBlocked[2])}`;
    }
    const noPendingConfirm = raw.match(/^没有可重试的待办确认动作（([^）]+)）：(.+)$/);
    if (noPendingConfirm) {
      return `No pending confirmed actions left to retry (${localizeConfirmCounts(noPendingConfirm[1])}): ${localizeConfirmItems(noPendingConfirm[2])}`;
    }
    const timeoutPrefix = raw.match(/^timeout:\s*(.+)$/);
    if (timeoutPrefix) return localizeServerText(timeoutPrefix[1]);
    return localizeQuotaText(raw);
  }

  const extensionProblems = new Map([
    ["反复崩溃，已被系统停用", "was disabled after repeated crashes"],
    ["10 分钟内崩溃了 3 次", "crashed 3 times in 10 minutes"],
    ["启动失败", "failed to start"],
    ["连接中断", "lost its connection"],
    ["需要重新登录", "needs you to sign in again"],
    ["运行出错", "encountered an error"],
  ]);
  function extensionSummary(title, id) {
    if (!I.isEn()) return title;
    for (const [problem, english] of extensionProblems) {
      if (!title.endsWith(" " + problem)) continue;
      const name = title.slice(0, -problem.length - 1);
      return (I.localizeExtLabel?.(id, name) || name) + " " + english;
    }
    return title;
  }

  function localizeAlertText(text) {
    if (I.getLang() !== "en" || !text) return String(text ?? "");
    let s = String(text);
    // Summaries
    s = s.replace(/^(.+?)\s*资源危险（已暂停新派活）$/, "$1 resource critical (new dispatches paused)");
    s = s.replace(/^(.+?)\s*离线（有正在运行的任务）$/, "$1 offline (running tasks)");
    s = s.replace(/^Duomu 连着\s*(\d+)\s*次没能启动，还在自动重试$/, "Duomu failed to start $1 times in a row, retrying");
    s = s.replace(/^Duomu 启动失败，请检查运行它的电脑和 Agent。$/, "Duomu failed to start—check its computer and agent.");
    s = s.replace(/^Duomu 再次卡住，可以查看终端或点「换 Agent 重试」。$/, "Duomu stalled again. Check the terminal or click Switch Agent & retry.");
    s = s.replace(/^Duomu 启动失败$/, "Duomu failed to start");
    s = s.replace(/^Duomu 起不来$/, "Duomu cannot start");
    s = s.replace(/^Duomu 所在的电脑\s+(.+?)\s+一直没连上 hub，Duomu 起不来；连上后会自动启动$/, "Duomu's computer $1 is offline; it will start automatically once reconnected");
    s = s.replace(/^(\d+)\s*条消息未送进\s+(.+?)\s+的终端（([^）]+)）$/, (_, count, target, ids) =>
      `${count} undelivered to ${target} (${ids.replace(/、/g, ", ")})`);
    s = s.replace(/^没能把消息送进\s+(.+?)\s+的终端（已自动重试\s*(\d+)\s*次，(#[^）]+)）(?:「([^」]*)」)?$/, (_, target, retries, id, preview) =>
      preview ? `Couldn't deliver message to ${target}'s terminal (retried ${retries}x, ${id}) "${preview}"`
        : `Couldn't deliver message to ${target}'s terminal (retried ${retries}x, ${id})`);
    s = s.replace(/^没能把消息送进\s+(.+?)\s+的终端（共\s*(\d+)\s*条，已自动重试，涵盖\s*([^）]+)）$/, (_, target, count, ids) =>
      `${count} undelivered to ${target} (retried, ${ids.replace(/、/g, ", ")})`);
    s = s.replace(/^没能把消息送进\s+(.+?)\s+的终端（共\s*(\d+)\s*条，涵盖\s*([^）]+)）$/, (_, target, count, ids) =>
      `${count} undelivered to ${target} (${ids.replace(/、/g, ", ")})`);
    s = s.replace(/^没能把消息送进\s+(.+?)\s+的终端（([^）]+)）「([^」]*)」$/, `Couldn't deliver message to $1's terminal ($2) "$3"`);
    s = s.replace(/^没能把消息送进\s+(.+?)\s+的终端（([^）]+)）$/, "Couldn't deliver message to $1's terminal ($2)");
    s = s.replace(/^没能把消息送进\s+(.+?)\s+的终端$/, "Couldn't deliver message to $1's terminal");
    s = s.replace(/^无法确认新会话收到了交接清单。未结算事件已保留，可以点「换 Agent 重试」。$/, "Couldn't confirm the new session received the handoff. Pending events are kept—use Switch Agent & retry.");
    s = s.replace(/^无法确认新会话收到了交接清单。可以换 Agent 重试。$/, "Couldn't confirm the new session received the handoff. Switch agent and retry.");
    s = s.replace(/^请求体超限（413）。继续重试会增大请求体。请停掉旧会话，新开会话带上摘要继续。如需看图，先缩小图片体积。可点「换 Agent 重试」开启新会话。$/, "Request payload too large (413). Retrying will make it larger. Stop the old session and start a new one with a summary, or click Switch Agent & retry.");
    s = s.replace(/^当前网络出口地区不受支持（常见为代理节点波动）。可切换代理后重试，或换 Agent 重试。$/, "Current network exit region is unsupported (often due to proxy fluctuation). Switch proxy and retry, or switch agent and retry.");
    s = s.replace(/^Agent 的请求失败。可以检查登录、额度和网络，或换 Agent 重试。$/, "Agent request failed. Check sign-in, quota, and network, or switch agent and retry.");
    s = s.replace(/^Hub 重启或写入中断后无法确认终端是否收到，请核对后再决定是否重发$/, "Hub restarted or write interrupted before delivery could be confirmed; check before resending");
    s = s.replace(/^终端写入超时，未确认收到$/, "Terminal write timed out without confirmation");
    s = s.replace(/^消息停在输入框里，没有提交$/, "Message remained in the input box without submitting");
    s = s.replace(/^终端里没看到这条消息$/, "Message was not seen in the terminal");
    s = s.replace(/^没能确认终端收到了这条消息$/, "Couldn't confirm the terminal received this message");
    s = s.replace(/^Duomu 拒绝了问题$/, "Duomu rejected the request");
    s = s.replace(/^未能确认 Duomu 收到了问题$/, "Couldn't confirm Duomu received the request");
    s = s.replace(/^无法确认终端是否收到草稿请求$/, "Couldn't confirm the terminal received the draft request");
    s = s.replace(/^重试前无法读取终端屏幕和会话日志基线，未自动重发，请核对会话$/, "Could not read terminal screen and session log baseline before retry; not auto-resent, please check the session");
    s = s.replace(/^重试前无法读取终端状态，未自动重发，请核对会话$/, "Could not read terminal status before retry; not auto-resent, please check the session");
    s = s.replace(/^重试前无法读取终端屏幕，未自动重发，请核对会话$/, "Could not read terminal screen before retry; not auto-resent, please check the session");
    s = s.replace(/^等待会话对话框确认超时，未自动重发，请核对会话$/, "Timed out waiting for session dialog confirmation; not auto-resent, please check the session");
    s = s.replace(/^输入框或待发队列已有未确认内容，未自动重发，请核对会话$/, "Unconfirmed content is already in the input box or pending queue; not auto-resent, please check the session");
    s = s.replace(/^无法读取会话日志确认前次投递，未自动重发，请核对会话$/, "Could not read session log to confirm previous delivery; not auto-resent, please check the session");
    s = s.replace(/^无法确认交接清单已送达$/, "Could not confirm handoff checklist delivery");
    s = s.replace(/^飞书附件拉取超时或扩展暂不可用，重试窗口已耗尽$/, "Feishu attachment download timed out or extension unavailable; retry window exhausted");
    s = s.replace(/^目标电脑\s+本机\s+未响应，请检查设备连接$/, "Local machine did not respond; check device connection");
    s = s.replace(/^目标电脑\s+(.+?)\s+未响应，请检查设备连接$/, "Target computer $1 did not respond; check device connection");
    s = s.replace(/^目标电脑未响应，请检查设备连接$/, "Target computer did not respond; check device connection");
    s = s.replace(/^主会话切换状态已变更$/, "Main session switch state changed");
    s = s.replace(/^同步原会话记忆：(.+)$/, "Failed to sync previous session memory: $1");
    s = s.replace(/^无法确认主会话的启动目录$/, "Could not determine main session launch directory");
    s = s.replace(/^同步主会话目录：(.+)$/, "Failed to sync main session directory: $1");
    s = s.replace(/^同步主会话启动文件：(.+)$/, "Failed to sync main session startup files: $1");
    s = s.replace(/^无法确认新主会话的名称和窗格$/, "Could not verify new main session name and pane");
    s = s.replace(/^新主会话的窗格已变更$/, "New main session pane changed");
    s = s.replace(/^没能把 Duomu 的目录同步到\s+(.+?)：(.+)$/, "Failed to sync Duomu directory to $1: $2");
    s = s.replace(/这台电脑上没装\s+([^（]+)（找不到\s+(\S+)\s+命令）/g, "$1 is not installed on this computer ($2 command not found)");
    s = s.replace(/([^\s：:]+)\s+上没装\s+([^（]+)（找不到\s+(\S+)\s+命令）/g, "$2 is not installed on $1 ($3 command not found)");
    s = s.replace(/。装上它，或在\s+自动化\s*→\s*设置\s*→\s*Duomu 自己\s+里换一个\s+agent/g, ". Install it, or switch agents in Automation → Settings → Duomu.");
    s = s.replace(/^小模型调用失败：(.+)$/, "Small model failed: $1");
    s = s.replace(/^小模型调用失败$/, "Small model failed");
    s = s.replace(/^节点隧道异常（小模型调用受影响）：(.+?)（(.+)）$/, "Node tunnel issue (small model affected): $1 ($2)");
    s = s.replace(/^节点隧道异常（小模型调用受影响）：(.+)$/, "Node tunnel issue (small model affected): $1");
    s = s.replace(/^节点隧道异常：(.+)$/, "Node tunnel issue: $1");
    s = s.replace(/^节点隧道已恢复：(.+?)（(.+)）$/, "Node tunnel recovered: $1 ($2)");
    s = s.replace(/^节点隧道已恢复：(.+)$/, "Node tunnel recovered: $1");
    s = s.replace(/未命名提供方/g, "Unnamed provider");
    s = s.replace(/^(.+?)\s*会话\s+(\S+)\s+提示词缓存命中率\s+(\d+%)\s*，连续\s*(\d+)\s*次低于\s*(\d+%)$/,
      "$1 session $2 prompt cache hit rate $3, below $5 for $4 turns");
    s = s.replace(/^(.+?)\s*会话提示词缓存命中率\s+(\d+%)\s*，连续\s*(\d+)\s*次低于\s*(\d+%)$/,
      "$1 session prompt cache hit rate $2, below $4 for $3 turns");

    // Resource / node / cache reasons
    s = s.replace(/可用内存\s+/g, "Available memory ");
    s = s.replace(/，\s*PSI\s+full=/g, ", PSI full=");
    s = s.replace(/1m\s*负载\s*([0-9.]+)\s*\/\s*(\d+)\s*核/g, "1m load $1 / $2 cores");
    s = s.replace(/已离线\s*([^\s；;]+)/g, "Offline for $1");
    s = s.replace(/；建议手动检查网关或账号/g, "; check the gateway or account");
    s = s.replace(/建议手动检查网关或账号/g, "Check the gateway or account");

    // Small-model failure stats & structured reason sections
    s = s.replace(/连续失败\s*(\d+)\s*次（累计\s*(\d+)\s*次，([^）]+)）/g, "Failed $1 times in a row ($2 total, $3)");
    s = s.replace(/连续失败\s*(\d+)\s*次（([^）]+)）/g, "Failed $1 times in a row ($2)");
    s = s.replace(/连续失败\s*(\d+)\s*次/g, "Failed $1 times in a row");
    s = s.replace(/近\s*(\d+)\s*分钟失败\s*(\d+)\/(\d+)\s*次（(\d+%)，([^）]+)）/g, "$2/$3 failed in last $1m ($4, $5)");
    s = s.replace(/近\s*(\d+)\s*分钟失败\s*(\d+)\/(\d+)\s*次（(\d+%)）/g, "$2/$3 failed in last $1m ($4)");
    s = s.replace(/已连续成功\s*(\d+)\s*次（此前共失败\s*(\d+)\s*次，([^）]+)）/g, "$1 consecutive successes ($2 failures previously, $3)");
    s = s.replace(/已连续成功\s*(\d+)\s*次/g, "$1 consecutive successes");
    s = s.replace(/小模型节点隧道监测/g, "Small-model node tunnel monitor");
    s = s.replace(/节点隧道已恢复正常调用/g, "Node tunnel resumed normal calls");
    s = s.replace(/已升级提示主会话状态条并推送/g, "Escalated to main status bar and pushed");
    s = s.replace(/主会话状态条已自动收起并推送恢复/g, "Auto-cleared from status bar and sent recovery push");
    s = s.replace(/^已静音，未推送$/g, "Muted, not pushed");
    s = s.replace(/；使用方：/g, "; Used by: ");
    s = s.replace(/^使用方：/g, "Used by: ");
    s = s.replace(/；最近报错：/g, "; Last error: ");
    s = s.replace(/^最近报错：/g, "Last error: ");
    s = s.replace(/；建议：/g, "; Suggestion: ");
    s = s.replace(/^建议：/g, "Suggestion: ");

    // Small-model usage labels
    s = s.replace(/飞书规则「([^」]+)」/g, 'Feishu rule "$1"');
    s = s.replace(/微信规则「([^」]+)」/g, 'WeChat rule "$1"');
    s = s.replace(/消息规则「([^」]+)」/g, 'Message rule "$1"');
    s = s.replace(/飞书规则/g, "Feishu rule");
    s = s.replace(/微信规则/g, "WeChat rule");
    s = s.replace(/消息规则/g, "Message rule");
    s = s.replace(/知识库整理/g, "KB indexing");
    s = s.replace(/小模型调用/g, "Small model calls");
    s = s.replace(/等\s*(\d+)\s*项/g, " ($1 total)");
    s = s.replace(/等(?:\s*(?:…|\.{3}))?(?=\s*(?:[；;]|$))/g, " (and more)");

    // Small-model HTTP & error categories
    s = s.replace(/上游返回 HTTP 400（请求参数错误）/g, "Upstream HTTP 400 (bad request)");
    s = s.replace(/上游返回 HTTP 401（鉴权失败）/g, "Upstream HTTP 401 (unauthorized)");
    s = s.replace(/上游返回 HTTP 402（余额不足）/g, "Upstream HTTP 402 (insufficient balance)");
    s = s.replace(/上游返回 HTTP 403（无权限或被拒绝）/g, "Upstream HTTP 403 (forbidden)");
    s = s.replace(/上游返回 HTTP 404（接口或模型不存在）/g, "Upstream HTTP 404 (endpoint or model not found)");
    s = s.replace(/上游返回 HTTP 408（请求超时）/g, "Upstream HTTP 408 (request timeout)");
    s = s.replace(/上游返回 HTTP 429（请求限流或额度不足）/g, "Upstream HTTP 429 (rate limited or quota exceeded)");
    s = s.replace(/上游返回 HTTP 500（上游内部错误）/g, "Upstream HTTP 500 (internal server error)");
    s = s.replace(/上游返回 HTTP 502（上游网关异常）/g, "Upstream HTTP 502 (bad gateway)");
    s = s.replace(/上游返回 HTTP 503（上游服务不可用）/g, "Upstream HTTP 503 (service unavailable)");
    s = s.replace(/上游返回 HTTP 504（上游网关超时）/g, "Upstream HTTP 504 (gateway timeout)");
    s = s.replace(/上游返回 HTTP (\d+)/g, "Upstream HTTP $1");
    s = s.replace(/模型不存在（model_not_found）/g, "Model not found (model_not_found)");
    s = s.replace(/输出达到长度上限被截断/g, "Response cut off at output token limit");
    s = s.replace(/输出触发安全策略被截断/g, "Response cut off by safety filter");
    s = s.replace(/输出未完成被截断/g, "Response cut off before completion");
    s = s.replace(/生成未完成（达到长度上限被截断），请重试或缩短输入后继续/g, "Response cut off at output token limit — try again or shorten the input");
    s = s.replace(/生成未完成（内容触发安全策略被截断）/g, "Response cut off by safety filter");
    s = s.replace(/生成未完成（模型异常中止：([^）]+)）/g, "Response cut off (stopped with $1)");
    s = s.replace(/生成未完成（模型异常中止）/g, "Response cut off before completion");
    s = s.replace(/返回不是合法 JSON/g, "Invalid JSON response");
    s = s.replace(/返回内容无法解析/g, "Unparseable response");
    s = s.replace(/执行电脑离线/g, "Execution machine offline");
    s = s.replace(/节点隧道超时/g, "Node tunnel timed out");
    s = s.replace(/节点隧道断连/g, "Node tunnel disconnected");
    s = s.replace(/网络连接失败/g, "Network connection failed");
    s = s.replace(/请求超时/g, "Request timed out");
    s = s.replace(/调用失败/g, "Call failed");
    s = s.replace(/主通道及\s*(\d+)\s*个备用通道均失败（([^）]+)）/g, "Primary and $1 backup(s) failed ($2)");

    // Small-model advice sentences
    s = s.replace(/到「自动化 → 接入 → 小模型」、对应消息回复规则或「自动化 → 知识库 → 设置」切换模型/g,
      "Switch model in Automation -> Integrations -> Small Model, message reply rules, or Automation -> Knowledge Base -> Settings");
    s = s.replace(/到「自动化 → 接入 → 小模型」或「接入 → 飞书 → 消息回复规则」切换模型/g,
      "Switch model in Automation -> Integrations -> Small Model or Integrations -> Feishu -> Reply rules");
    s = s.replace(/到「自动化 → 接入 → 小模型」或对应消息回复规则切换模型/g,
      "Switch model in Automation -> Integrations -> Small Model or message reply rules");
    s = s.replace(/到「自动化 → 接入 → 小模型」或「自动化 → 知识库 → 设置」切换模型/g,
      "Switch model in Automation -> Integrations -> Small Model or Automation -> Knowledge Base -> Settings");
    s = s.replace(/到「自动化 → 接入 → 小模型」检查配置或切换模型/g,
      "Check settings or switch model in Automation -> Integrations -> Small Model");
    s = s.replace(/到「接入 → 小模型」、回复规则或知识库设置换模型/g,
      "Switch model in Integrations -> Small Model, reply rules, or KB settings");
    s = s.replace(/到「接入 → 小模型」或飞书回复规则换模型/g,
      "Switch model in Integrations -> Small Model or Feishu reply rules");
    s = s.replace(/到「接入 → 小模型」或对应回复规则换模型/g,
      "Switch model in Integrations -> Small Model or reply rules");
    s = s.replace(/到「接入 → 小模型」或知识库设置换模型/g,
      "Switch model in Integrations -> Small Model or KB settings");
    s = s.replace(/到「接入 → 小模型」检查或换模型/g,
      "Check or switch model in Integrations -> Small Model");
    s = s.replace(/检查节点\s+(.+?)\s+的网络连接与运行状态，无需更换模型/g,
      "Check network connection and status of node $1; no need to switch model");
    s = s.replace(/检查节点网络连接与运行状态，无需更换模型/g,
      "Check node network connection and status; no need to switch model");

    // Failover / quota reset hints in Chinese (including bare M月D日, 今日, 明日, 可于…后重试, …后重试)
    s = s.replace(/(?:可于\s*)?(\d+)\s*天后重试[.。!?]?/g, "retry in $1d");
    s = s.replace(/(?:可于\s*)?(\d+)\s*小时后重试[.。!?]?/g, "retry in $1h");
    s = s.replace(/(?:可于\s*)?(\d+)\s*分钟后重试[.。!?]?/g, "retry in $1m");
    s = s.replace(/(?:可于\s*)?(\d+)\s*秒后重试[.。!?]?/g, "retry in $1s");
    s = s.replace(/(?:请)?稍后重试[.。!?]?/g, "retry later");
    s = s.replace(/(?:等待|预计|约)?(?:模型|个人|账户|账号)?(?:配额|额度|用量)?(?:将于|将在|于|在)?\s*(\d+)\s*天后(?:重置|恢复)/g, "resets in $1d");
    s = s.replace(/(?:等待|预计|约)?(?:模型|个人|账户|账号)?(?:配额|额度|用量)?(?:将于|将在|于|在)?\s*(\d+)\s*小时后(?:重置|恢复)/g, "resets in $1h");
    s = s.replace(/(?:等待|预计|约)?(?:模型|个人|账户|账号)?(?:配额|额度|用量)?(?:将于|将在|于|在)?\s*(\d+)\s*分钟后(?:重置|恢复)/g, "resets in $1m");
    s = s.replace(/(?:等待|预计|约)?(?:模型|个人|账户|账号)?(?:配额|额度|用量)?(?:将于|将在|于|在)?\s*(\d+)\s*秒后(?:重置|恢复)/g, "resets in $1s");
    s = s.replace(/(?:等待|预计)?(?:模型|个人|账户|账号)?(?:配额|额度|用量)?(?:将于|将在|于|在)?\s*(\d{1,2})月(\d{1,2})日\s*(\d{1,2}:\d{2})\s*(?:重置|恢复)/g, "resets $1/$2 at $3");
    s = s.replace(/(?:等待|预计)?(?:模型|个人|账户|账号)?(?:配额|额度|用量)?(?:将于|将在|于|在)?\s*(\d{1,2})月(\d{1,2})日\s*(?:重置|恢复)/g, "resets $1/$2");
    s = s.replace(/(?:等待|预计)?(?:模型|个人|账户|账号)?(?:配额|额度|用量)?(?:将于|将在|于|在)?\s*(?:今日|今天)\s*(\d{1,2}:\d{2})\s*(?:重置|恢复)/g, "resets today at $1");
    s = s.replace(/(?:等待|预计)?(?:模型|个人|账户|账号)?(?:配额|额度|用量)?(?:将于|将在|于|在)?\s*(?:明日|明天)\s*(\d{1,2}:\d{2})\s*(?:重置|恢复)/g, "resets tomorrow at $1");
    s = s.replace(/(?:等待|预计)?(?:模型|个人|账户|账号)?(?:配额|额度|用量)?(?:将于|将在|于|在)?\s*后天\s*(\d{1,2}:\d{2})\s*(?:重置|恢复)/g, "resets in 2 days at $1");
    s = s.replace(/(?:等待|预计)?(?:模型|个人|账户|账号)?(?:配额|额度|用量)?(?:将于|将在|于|在)?\s*(\d{4}-\d{1,2}-\d{1,2}[T ]\d{1,2}:\d{2}(?::\d{2})?(?:\s*[A-Z]{2,5}|\s*[+-]\d{2}:?\d{2})?)\s*(?:重置|恢复)/g, "resets at $1");
    s = s.replace(/(?:等待|预计)?(?:模型|个人|账户|账号)?(?:配额|额度|用量)?(?:将于|将在|于|在)?\s*(\d{1,2}:\d{2})\s*(?:重置|恢复)/g, "resets at $1");
    s = s.replace(/(\d{1,2})月(\d{1,2})日\s*(\d{1,2}:\d{2})/g, "$1/$2 $3");
    s = s.replace(/(\d{1,2})月(\d{1,2})日/g, "$1/$2");
    s = s.replace(/(?:今日|今天)\s*(\d{1,2}:\d{2})/g, "today $1");
    s = s.replace(/(?:明日|明天)\s*(\d{1,2}:\d{2})/g, "tomorrow $1");
    s = s.replace(/后天\s*(\d{1,2}:\d{2})/g, "in 2 days $1");
    s = s.replace(/今日|今天/g, "today");
    s = s.replace(/明日|明天/g, "tomorrow");
    s = s.replace(/后天/g, "in 2 days");
    s = s.replace(/可于\s*[:：]?\s*([^；;。!?]+?)\s*后重试[.。!?]?/g, "retry after $1");
    s = s.replace(/^([^；;]+?)\s*后重试[.。!?]?$/g, "retry after $1");
    s = s.replace(/可于\s*[:：]?\s*/g, "retry after ");
    s = s.replace(/\s*后重试[.。!?]?/g, " (retry after)");
    s = s.replace(/重置时间[：:]\s*/g, "resets at ");
    s = s.replace(/重置于\s*/g, "resets at ");
    s = s.replace(/重置[：:]\s*/g, "resets ");
    s = s.replace(/(\d+)\s*小时后/g, "in $1h");
    s = s.replace(/(\d+)\s*分钟后/g, "in $1m");
    s = s.replace(/(\d+)\s*秒后/g, "in $1s");
    s = s.replace(/(\d+)\s*天后/g, "in $1d");
    s = s.replace(/(?:等待|预计)?(?:模型|个人|账户|账号)?(?:配额|额度|用量)?(?:将于|将在)/g, "resets");
    s = s.replace(/重置/g, "reset");
    s = s.replace(/恢复/g, "recovery");
    s = s.replace(/重试/g, "retry");

    // Normalize any residual full-width punctuation in localized output
    s = s.replace(/；\s*/g, "; ").replace(/、/g, ", ").replace(/，\s*/g, ", ").replace(/：\s*/g, ": ");
    s = s.replace(/（/g, " (").replace(/）/g, ")").replace(/「/g, '"').replace(/」/g, '"');
    s = s.replace(/。/g, ".").replace(/！/g, "!").replace(/？/g, "?");
    return s.replace(/\s{2,}/g, " ").trim();
  }

  const SERVER_ERROR_CODES = {
    snooze_settled: ["已经处理过了", "Already resolved"],
    snooze_time: ["稍后的时间要在将来，最多 30 天", "Pick a time within the next 30 days"],
    snooze_local: ["这件事只能在当前设备上稍后", "This can only be snoozed on this device"],
    snooze_changed: ["稍后的时间已在别处改过，没有撤销", "Snooze was changed elsewhere, so it was not undone"],
    snooze_expires: ["到那时这件事已经过期，请选早一点的时间", "It will have expired by then. Pick an earlier time"],
    snooze_save: ["没有保存成功，请稍后重试", "Not saved. Please try again later"],
    bad_web_url: ["网页地址要填 https 地址或本机地址，可以带路径，不带 ? 和 # 后面的内容，例如 https://home.example.com", "Enter an https address or one on this computer. A path is fine, without anything after ? or #. Example: https://home.example.com"],
    invalid_request: ["请求格式无效", "Invalid request format"],
    missing_pane_id: ["缺少会话窗格标识，请刷新后再试", "Missing session pane ID — refresh and try again"],
    terminal_unavailable: ["暂时无法连接终端服务，请稍后再试", "Terminal service unavailable — please try again later"],
    router_busy: ["Duomu 正在启动、交接或处理消息，请稍后再试", "Duomu is starting, handing over, or busy — please try again later"],
    machine_unreachable: ["无法确认目标电脑上的会话状态，请检查设备连接", "Could not verify session status on the target computer — check device connection"],
    session_changed: ["会话已变化，请刷新后再试", "Session changed — refresh and try again"],
    screen_unreadable: ["无法读取终端屏幕，请稍后再试", "Could not read terminal screen — please try again later"],
    not_login_prompt: ["Duomu 当前不在登录认证页，请使用重启或切换 Agent", "Duomu is not on a sign-in prompt — use Restart or Switch Agent"],
    login_choice_submitted: ["登录选项已提交，请等待终端刷新", "Sign-in option submitted — wait for the terminal to refresh"],
    dialog_submitting: ["正在提交终端选项，请稍后再试", "Submitting a terminal option — please try again shortly"],
    close_failed: ["未能关闭登录窗格，请稍后再试", "Could not close the sign-in pane — please try again later"],
  };

  function localizeServerError(err) {
    const msg = typeof err === "object" && err ? err.message : String(err ?? "");
    if (I.getLang() !== "en" && msg) return String(msg);
    const code = typeof err === "object" && err ? String(err.code || err.data?.code || "") : "";
    if (code && Object.prototype.hasOwnProperty.call(SERVER_ERROR_CODES, code)) {
      const pair = SERVER_ERROR_CODES[code];
      return I.getLang() === "en" ? pair[1] : pair[0];
    }
    return localizeServerText(msg);
  }

  I.registerLocalizers({ localizeQuotaText, localizeEventText, localizeDraftNotice, localizeServerText, localizeServerError, localizeAlertText, extensionSummary });

  if (typeof document !== "undefined" && document.body) {
    I.applyDOM(document);
  }
})();

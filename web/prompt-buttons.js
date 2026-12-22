(() => {
  "use strict";
  const prompts = {
    summaryMain: `请仅依据当前主会话已有记录和已验证结果，用 Duomu 富文本块做一次「多件事并行」进展汇报（今天做了什么、进展如何、什么在排队、有什么卡点），不同事项不要混成一段：
1. 顶部用 \`kpi\` 代码块（每行 \`指标名 | 数值 | 简短说明\`）列出 4 项核心概览：卡点/待拍板、进行中、排队中、已完成；
2. 若有卡点、异常或待我拍板项，紧接着用 \`> [!WARNING]\` 高亮块置顶说明需要我决定什么（只放简短行内文字，无卡点则省略）；
3. 用 Markdown 表格按事项（或话题/Worker）分条列出进行中与排队中的事项：事项、状态、最新已验证进展或产物、下一步；
4. 已完成或次要明细收进折叠块（按 Duomu 协议逐行书写：\`<details>\` 独占一行，紧接下一行写 \`<summary>已完成与支撑明细</summary>\` 且中间无空行，正文写 Markdown，最后 \`</details>\` 独占一行），结论与待我动作留在折叠外；
5. 严格只用 Duomu 真实支持的富文本语法（\`kpi\`、callout、Markdown 表格、\`<details>\`、\`==重点==\`），缺少证据的标为「待确认」，保留准确的项目/模块/Worker 名称；只在本会话回复，不要改动文件或对外发送。`,

    summarySingle: `请聚焦当前会话这「一件事」，仅依据已有上下文和已验证结果，用 Duomu 富文本块做一次简明收口总结（若当前环境不支持富文本块，自动改用紧凑 Markdown 表格与列表）：
1. 首行一句话对齐当前目标与最新结论（关键结果可用 \`==高亮==\` 标出）；
2. 用 \`kpi\` 代码块（2–4 行，格式 \`指标名 | 数值 | 说明\`）展示核心量化进度（如已完成步骤、改动文件数、验证通过情况、阻塞项）；
3. 用 \`timeline\` 代码块（每行 \`done|running|failed|pending | 步骤说明\`）按顺序列出这件事做到哪一步、哪步在跑、哪步卡住；
4. 若有卡点、遗留风险或待我拍板项，用 \`> [!WARNING]\` 块直给问题与建议选项（无则省略）；
5. 改动文件清单、验证命令输出等细节收进折叠块（按 Duomu 协议逐行书写：\`<details>\` 独占一行，紧接下一行写 \`<summary>验证与改动明细</summary>\` 且中间无空行，正文写 Markdown，最后 \`</details>\` 独占一行），最后用 \`- [ ]\` 列出紧接着的 1–2 个具体下一步；
6. 缺少证据的内容标为「待确认」，保留准确的代码/模块/命令名；只读回复，不要改动文件。`,

    plan: `请围绕「{{?目标}}」先做只读调研并给出可落地的分步方案：
1. 明确核心目标、边界和关键假设（信息不足先向我确认）；
2. 拆成可独立验收的小步骤，标清先后依赖、风险点和每步的验收标准；
3. 仅给方案，先不要改文件或直接开工，等我确认后再执行。
补充范围或约束（如有）：{{?范围或约束}}`,

    diff: `请只读检查当前工作区的未提交改动（git status / git diff），输出一份简短审查摘要：
1. 按模块概括核心改动意图；
2. 按严重程度列出潜在 Bug、边界漏处理、破坏性变更或遗漏清理项（附 file:line）；
3. 给出提交前最值得跑的最小验证命令。
严禁修改任何文件、暂存或执行 commit/push。`,

    debug: `请只读分析刚才任务失败的根因：
1. 定位第一条关键报错和直接证据（错误码、状态字段、日志行或命令输出）；
2. 按可能性从高到低列出 1–3 个原因，并给出风险最低的最小验证步骤；
3. 先不要修改文件，也不要自动重试，等我确认排查方向。`,

    review: `请站在挑刺评审的角度复核刚才这条回复：
1. 找出最可能出错的边界条件、反例或漏考虑的场景；
2. 标出哪些结论缺少直接证据或只是未经验证的假设；
3. 给出按风险排序的最小补充验证项。
只做复核，不要直接修改文件。`,

    start: `确认按这份方案开始执行：
1. 严格按方案步骤推进，涉及未列出的大改动前先向我确认；
2. 每完成一个关键里程碑附上可复现的验证结果；
3. 全部完成后汇总改动清单、验证证据和剩余风险。`,

    compare: `请基于目标消息或选中内容中提到的多个备选方案，在独立预览中整理一份 Duomu 原生 RichText 对比方案（只分析，不要修改文件）：
1. 用标准 Markdown 表格做横向对比：维度（核心思路、适用场景、实现成本、主要风险、可逆性/维护成本）作为行，各方案作为列，结论直给、短句对齐；
2. 紧接着用 \`> [!TIP]\` 高亮块给出明确推荐结论（说明首选哪个、理由和唯一前提条件）；
3. 若有隐含假设、待确认信息或边界权衡，用折叠块收起细节（按 Duomu 协议逐行书写：\`<details>\` 独占一行，紧接下一行写 \`<summary>假设与权衡明细</summary>\` 且中间无空行，正文写 Markdown，最后 \`</details>\` 独占一行）；
4. 缺少依据的单元格标为「待确认」，不要脑补未提及的数据。`,
  };

  const planMarker = "<!-- duomu:plan.ready -->";
  prompts.plan += "\n4. 可供我确认开工的完整方案，请在末尾单独一行加上 " + planMarker + "。";
  Object.assign(prompts, {
    plain: "请用大白话重讲目标消息。保留关键结论、适用条件与风险。必要时举一个具体例子。",
    translate: "请完整翻译选中的原文。中文译为英文，英文及其他语言译为中文。保留结构、术语、代码和链接，只输出译文。",
    explain: "请解释选中内容的意思与上下文。先给简短结论，再说明其中容易误解的术语或前提。",
    edit: "请按照「{{?修改要求}}」只修改引用的这一段。保留其他段落和未提及的信息不变。",
    code: "请只读检查这段代码或命令的副作用、危险操作、权限和回滚条件，并列出最小安全验证步骤。不要执行命令。",
    reply: "请根据选中内容拟一份可直接发送的回复草稿，明确回应问题和下一步，不承诺尚未确认的事项。只输出草稿。",
    tasks: "请提炼原文的结论、未决问题和待办。负责人和截止时间仅在原文明确时列出，其余标为待确认。",
    pr: "请只读梳理引用的 PR 当前合并阻塞，按评审意见、检查结果与待确认事项归类，并给出最小下一步。不要修改或合并 PR。",
  });
  const presets = {
    plan: { icon: "layers", tone: "analysis", label: ["拆方案", "Break down a plan"], mode: "fill" },
    summary: { icon: "layout-list", tone: "analysis", label: ["总结进展", "Summarize progress"], mode: "draft" },
    debug: { icon: "bug", tone: "error", label: ["排查失败", "Investigate failure"], mode: "draft" },
    diff: { icon: "file-diff", tone: "review", label: ["看改动风险", "Review change risks"], mode: "draft" },
    plain: { icon: "lightbulb", tone: "language", label: ["大白话重讲", "Explain in plain language"], mode: "preview" },
    translate: { icon: "languages", tone: "language", label: ["翻译", "Translate"], mode: "preview" },
    compare: { icon: "arrow-left-right", tone: "review", label: ["对比方案", "Compare options"], mode: "preview" },
    review: { icon: "shield-check", tone: "review", label: ["挑刺复核", "Critique the answer"], mode: "draft" },
    start: { icon: "play", tone: "analysis", label: ["按此开工", "Start from this plan"], mode: "draft" },
    explain: { icon: "book-open", tone: "language", label: ["解释这段", "Explain selection"], mode: "preview" },
    edit: { icon: "pen-line", tone: "language", label: ["只改这一段", "Edit only this passage"], mode: "fill" },
    code: { icon: "shield-alert", tone: "review", label: ["查代码与命令风险", "Review code and command risks"], mode: "preview" },
    reply: { icon: "message-square-reply", tone: "language", label: ["拟回复草稿", "Draft a reply"], mode: "preview" },
    tasks: { icon: "list-checks", tone: "analysis", label: ["提炼结论待办", "Extract decisions and to-dos"], mode: "preview" },
    pr: { icon: "git-pull-request", tone: "review", label: ["梳理 PR 阻塞", "Identify PR blockers"], mode: "draft" },
  };
  const label = (id) => presets[id].label[window.DuomuI18n?.isEn?.() ? 1 : 0];
  const instruction = (id, kind) => prompts[id === "summary" ? kind === "super" ? "summaryMain" : "summarySingle" : id];

  function failed(kind, { entries = [], router, status, external = false } = {}) {
    if (kind === "pane") return status === "error" || status === "failed";
    if (kind === "ext") return external;
    if (kind === "super" && router?.status === "working") return false;
    const latest = entries.findLast((e) => !e.removed && ["user", "collie", "assistant", "event"].includes(e.role));
    if (latest?.role === "user" && ["sending", "queued", "working"].includes(latest.receipt?.state)) return false;
    return (kind === "super" && !!router?.problem)
      || (latest?.role === "event" && latest.tone === "error")
      || latest?.receipt?.state === "failed";
  }

  function externalError(previous, event, detail) {
    switch (event) {
      case "run-error":
      case "disconnected": return true;
      case "load-error": return detail.retrying ? previous : true;
      case "messages":
      case "send": return false;
      default: return previous;
    }
  }

  const composerActions = (kind, error, development = kind === "pane") => [
    ...(kind === "super" ? ["plan"] : []), "summary",
    ...(development ? ["diff"] : []), ...(error ? ["debug"] : []),
  ];
  function stripPlanMarker(text) {
    const clean = text.trimEnd();
    if (!clean.endsWith("\n" + planMarker)) return text;
    const before = clean.slice(0, -planMarker.length).trimEnd();
    let fence = "";
    for (const line of before.split("\n")) {
      const marker = /^ {0,3}(`{3,}|~{3,})(.*)$/.exec(line);
      if (!marker) continue;
      if (!fence) fence = marker[1];
      else if (marker[1].startsWith(fence) && !marker[2].trim()) fence = "";
    }
    return fence ? text : before;
  }
  const messageActions = (text) => ["plain", "translate", "compare", "review",
    ...(stripPlanMarker(text) !== text ? ["start"] : [])];
  const selectionActions = (surface) => [
    "explain", "translate", "compare",
    ...(surface === "doc" ? ["reply", "tasks"] : surface === "inbox" ? ["reply", "tasks"] : ["edit"]),
  ];

  const quoteDraft = (text, quote) => quote
    ? quote.split(/\r?\n/).map((line) => "> " + line).join("\n") + "\n\n" + text : text;

  function buttons(ids, group) {
    return `<span class="prompt-buttons prompt-buttons-${group}" title="">${ids.map((id) => {
      const { icon, tone } = presets[id];
      const title = label(id);
      return `<button type="button" data-prompt-button="${id}" data-prompt-tone="${tone}" aria-label="${title}" data-tip="${title}">${window.duomuIcons.svg(icon)}</button>`;
    }).join("")}</span>`;
  }

  window.duomuPromptButtons = { presets, label, instruction, failed, externalError, composerActions, messageActions, selectionActions, buttons, stripPlanMarker, quoteDraft };
})();

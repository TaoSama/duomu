(() => {
  "use strict";
  const planMarker = "<!-- duomu:plan.ready -->";
  const escAttr = (value) => String(value ?? "").replace(/[&<>"']/g, (ch) => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
  }[ch]));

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
补充范围或约束（如有）：{{?范围或约束}}
4. 可供我确认开工的完整方案，请在末尾单独一行加上 ${planMarker}。`,

    diff: `请只读检查当前工作区的未提交改动（git status / git diff），输出一份简短审查摘要：
1. 按模块概括核心改动意图；
2. 按严重程度列出潜在 Bug、边界漏处理、破坏性变更或遗漏清理项（附 file:line）；
3. 给出提交前最值得跑的最小验证命令。
严禁修改任何文件、暂存或执行 commit/push。`,

    debug: `请只读分析刚才任务失败的根因：
1. 定位第一条关键报错和直接证据（错误码、状态字段、日志行或命令输出）；
2. 按可能性从高到低列出 1–3 个原因，并给出风险最低的最小验证步骤；
3. 先不要修改文件，也不要自动重试，等我确认排查方向。`,

    plain: `请把这条回复用好懂、直接的大白话重新讲一遍：
1. 先用 1–2 句话说清核心结论和对我的直接影响；
2. 去掉官腔套话、自造黑话和冗长日志堆砌，分条讲清来龙去脉；
3. 必须保留并复用产品功能名、界面按钮文案以及代码仓库里真实存在的模块/字段/命令名，不要为了通俗把准确概念改名说歪；遇到生僻机制用「原名词 + 一句话直白解释或类比」说明；
4. 保留关键数字、路径与限制条件，尽量控制在 250 字以内。`,

    translate: `请直接翻译这段内容（自动判定语言：原文以中文为主则译为自然地道的英文；原文以英文或其他外语为主则译为自然准确的简体中文）：
1. 准确传达原意、语气和原有段落/列表结构，不添油加醋、不擅自省略；
2. 代码块、行内代码、CLI 命令、文件路径、URL、API/字段名、产品功能名与业内通用专有名词一律保留原文，不要硬翻；
3. 只输出可直接使用的译文正文，不要加开场白或额外解释。`,

    compare: `请基于目标消息或选中内容中提到的多个备选方案，在独立预览中整理一份 Duomu 原生 RichText 对比方案（只分析，不要修改文件）：
1. 用标准 Markdown 表格做横向对比：维度（核心思路、适用场景、实现成本、主要风险、可逆性/维护成本）作为行，各方案作为列，结论直给、短句对齐；
2. 紧接着用 \`> [!TIP]\` 高亮块给出明确推荐结论（说明首选哪个、理由和唯一前提条件）；
3. 若有隐含假设、待确认信息或边界权衡，用折叠块收起细节（按 Duomu 协议逐行书写：\`<details>\` 独占一行，紧接下一行写 \`<summary>假设与权衡明细</summary>\` 且中间无空行，正文写 Markdown，最后 \`</details>\` 独占一行）；
4. 缺少依据的单元格标为「待确认」，不要脑补未提及的数据。`,

    review: `请站在挑刺评审的角度复核刚才这条回复：
1. 找出最可能出错的边界条件、反例或漏考虑的场景；
2. 标出哪些结论缺少直接证据或只是未经验证的假设；
3. 给出按风险排序的最小补充验证项。
只做复核，不要直接修改文件。`,

    start: `确认按这份方案开始执行：
1. 严格按方案步骤推进，涉及未列出的大改动前先向我确认；
2. 每完成一个关键里程碑附上可复现的验证结果；
3. 全部完成后汇总改动清单、验证证据和剩余风险。`,

    explain: `请结合技术或业务语境，用清晰直白的语言解释选中的这段内容：
1. 先说清它核心在表达什么、起什么作用；
2. 保留并复用准确的产品功能名、代码模块/字段/命令名，对生僻概念顺手用一句话解释；
3. 举一个贴近实际的简短例子帮助理解。
只依据选中内容作答，不要延伸改写原文。`,

    edit: `只改这一段`,

    code: `请只读检查这段代码或命令的潜在风险：
1. 若是程序代码：按影响高低列出可能的 Bug、边界/空值/并发漏处理与性能隐患；
2. 若是 Shell / Git / SQL 命令：明确指出执行后会改哪些状态、是否存在不可逆或破坏性副作用（如删除、覆盖、强推、全表改动），以及更安全的只读预检写法；
3. 给出最小修改建议或验证方式，不要直接改文件或执行命令。`,

    tasks: `请仅依据这段外部讨论内容，帮我快速提炼：
1. 一句话核心结论（如尚未达成共识，直接写明分歧点）；
2. 需要我处理的待办事项（列出事项、相关人、截止时间；原文没提的标为「未说明」）；
3. 潜在风险或需要追问的缺口。
不要脑补原文没有的事实，不要代发任何外部消息。`,

    pr: `请结合这条 GitHub 事项的上下文、CI 检查和 Review 讨论，帮我梳理：
1. 当前核心改动或问题是什么；
2. 为什么需要我介入（Review 卡点、失败的检查项或待拍板争议）；
3. 建议我下一步怎么回复或处理，并先给一段可直接参考的评论草稿。
只在这里回复我，不要直接评论或改动 GitHub 状态。`,
  };

  const promptsEn = {
    summaryMain: `Based solely on existing records and verified results in this main chat, produce a parallel multi-item progress report using Duomu rich blocks (what was done today, current status, what is queued, and any blockers) without mixing distinct items together:
1. Start with a \`kpi\` code block (each line \`Metric | Value | Brief note\`) listing 4 overview items: Blockers/Decisions, In Progress, Queued, and Completed;
2. If there are blockers, anomalies, or items needing my decision, immediately follow with a \`> [!WARNING]\` callout stating what needs my decision (keep inline text brief; omit if none);
3. Use a Markdown table grouped by item (or topic/Worker) for in-progress and queued work: Item, Status, Latest verified progress or artifact, Next step;
4. Put completed or secondary details inside a collapsible block (follow the Duomu protocol line by line: \`<details>\` on its own line, \`<summary>Completed & supporting details</summary>\` on the next line with no blank line between them, Markdown body, then \`</details>\` on its own line), keeping conclusions and needed actions outside;
5. Use only Duomu-supported rich syntax (\`kpi\`, callout, Markdown table, \`<details>\`, \`==highlight==\`), mark unverified items as "TBD", and preserve exact project/module/Worker names. Reply here only — do not modify files or send externally.`,

    summarySingle: `Focus on this single session and, based solely on existing context and verified results, write a concise wrap-up using Duomu rich blocks (fall back to a compact Markdown table and list if rich blocks are unavailable):
1. Open with one sentence aligning the current goal and latest conclusion (highlight key outcomes with \`==highlight==\`);
2. Use a \`kpi\` code block (2–4 lines, \`Metric | Value | Note\`) for key quantitative progress (steps done, files changed, verification status, blockers);
3. Use a \`timeline\` code block (each line \`done|running|failed|pending | Step description\`) showing what is done, running, or blocked;
4. If there are blockers, remaining risks, or decisions needed from me, add a \`> [!WARNING]\` callout with the issue and recommended options (omit if none);
5. Tuck changed files and verification command outputs into a collapsible block (\`<details>\` on its own line, \`<summary>Verification & change details</summary>\` on the next line with no blank line, Markdown body, \`</details>\` on its own line), then list 1–2 concrete next steps using \`- [ ]\`;
6. Mark unverified claims as "TBD" and preserve exact code/module/command names. Read-only reply — do not modify files.`,

    plan: `Please do read-only research on "{{?Goal}}" and propose a concrete step-by-step plan:
1. Clarify core objectives, scope boundaries, and key assumptions (ask me first if information is missing);
2. Break the work into independently verifiable steps with dependencies, risks, and acceptance criteria;
3. Provide the plan only — do not edit files or start implementation until I confirm.
Additional scope or constraints (optional): {{?Scope or constraints}}
4. For a complete plan ready for my confirmation, end with a standalone line: ${planMarker}`,

    diff: `Please inspect uncommitted changes in the current workspace (git status / git diff) read-only and output a concise review summary:
1. Summarize the core intent of the changes by module;
2. List potential bugs, missing edge cases, breaking changes, or leftover cleanup items by severity (with file:line);
3. Recommend the minimal verification command worth running before committing.
Do not modify any files, stage changes, or run commit/push.`,

    debug: `Please perform a read-only root-cause analysis of the recent failure:
1. Pinpoint the first critical error and direct evidence (error code, status field, log line, or command output);
2. List 1–3 likely causes ranked by probability and the lowest-risk minimal check for each;
3. Do not edit files or retry automatically until I confirm the investigation direction.`,

    plain: `Rewrite this reply in clear, direct plain language:
1. Start with 1–2 sentences stating the core conclusion and its direct impact on me;
2. Cut bureaucratic filler, invented jargon, and raw log dumps, explaining the cause and effect in concise bullets;
3. Keep exact product feature names, UI button labels, and real repository module/field/command names — do not rename technical concepts inaccurately; explain unfamiliar mechanisms with "exact term + one-sentence plain explanation or analogy";
4. Preserve key numbers, paths, and constraints, aiming for under 180 words.`,

    translate: `Translate this content directly (auto-detect language: translate Chinese into natural English; translate English or other languages into natural Simplified Chinese):
1. Preserve the original meaning, tone, and paragraph/list structure without adding commentary or omitting details;
2. Keep code blocks, inline code, CLI commands, file paths, URLs, API/field names, product feature names, and standard technical terms verbatim;
3. Output only the ready-to-use translation with no preamble or extra notes.`,

    compare: `Based on the candidate options mentioned in the target message or selection, prepare a Duomu RichText comparison in an isolated preview (analysis only — do not edit files):
1. Compare options in a Markdown table with dimensions (Core approach, Best fit, Implementation cost, Main risks, Reversibility/Maintenance) as rows and each option as a column, using crisp direct phrases;
2. Follow with a \`> [!TIP]\` callout giving a clear recommendation (preferred option, rationale, and the single key prerequisite);
3. Place implicit assumptions, open questions, or trade-offs inside a collapsible block (\`<details>\` on its own line, \`<summary>Assumptions & trade-offs</summary>\` on the next line with no blank line, Markdown body, \`</details>\` on its own line);
4. Mark cells lacking evidence as "TBD" without fabricating data.`,

    review: `Critique the previous reply from an adversarial reviewer's perspective:
1. Identify the most likely edge cases, counterexamples, or overlooked scenarios;
2. Flag claims that lack direct evidence or rely on unverified assumptions;
3. Provide a risk-ranked list of minimal follow-up checks.
Review only — do not modify files.`,

    start: `Confirmed — proceed with this plan:
1. Follow the steps strictly and check with me before making any unlisted large changes;
2. Attach reproducible verification results at each key milestone;
3. Summarize the changed files, verification evidence, and remaining risks once complete.`,

    explain: `Explain the selected passage clearly in its technical or business context:
1. State what it means and what role it plays;
2. Keep exact product feature names and code module/field/command names, briefly explaining unfamiliar terms in one sentence;
3. Give one short, practical example to illustrate it.
Base your answer strictly on the selection without rewriting the original text.`,

    edit: `Edit only this passage`,

    code: `Review this code or command read-only for potential risks:
1. For source code: list bugs, boundary/null/concurrency issues, and performance pitfalls ranked by impact;
2. For Shell / Git / SQL commands: specify what state it modifies, any irreversible or destructive side effects (delete, overwrite, force-push, full-table update), and a safer read-only dry-run alternative;
3. Suggest the minimal fix or check without editing files or running commands.`,

    tasks: `Extract key takeaways strictly from this external discussion:
1. One-sentence core conclusion (or clearly state the open disagreement if no consensus was reached);
2. Action items requiring my attention (task, owner, due date; mark unspecified details as "Not specified");
3. Potential risks or follow-up questions needed.
Do not invent facts not in the text, and do not send any external messages.`,

    pr: `Summarize this GitHub item using its context, CI checks, and review discussion:
1. What the core change or issue is;
2. Why my input is needed (review blockers, failing checks, or unresolved design trade-offs);
3. Recommended next step and a draft comment I can review and adapt.
Reply here only — do not post comments or modify GitHub state.`,
  };

  const RETIRED_BUILTIN_IDS = new Set(["reply"]);

  const DEFAULT_PRESETS = [
    {
      id: "continue", builtin_id: "continue", builtin: true, enabled: true, rank: 10,
      icon: "play", tone: "analysis", label: "是的，继续", label_en: "Yes, continue", mode: "send",
      prompt: "是的，继续", prompt_en: "Yes, continue",
      mounts: { dock: "top" },
    },
    {
      id: "plan", builtin_id: "plan", builtin: true, enabled: true, rank: 20,
      icon: "layers", tone: "analysis", label: "拆方案", label_en: "Break down a plan", mode: "fill",
      prompt: prompts.plan, prompt_en: promptsEn.plan, follow: "plan.ready",
      mounts: { dock: "top", session_scope: "main" },
      fields: [{ name: "目标", type: "text" }, { name: "范围或约束", type: "textarea", optional: true }],
      fields_en: [{ name: "Goal", type: "text" }, { name: "Scope or constraints", type: "textarea", optional: true }],
    },
    {
      id: "summary", builtin_id: "summary", builtin: true, enabled: true, rank: 30,
      icon: "layout-list", tone: "analysis", label: "总结进展", label_en: "Summarize progress", mode: "send",
      prompt: prompts.summaryMain, prompt_en: promptsEn.summaryMain,
      prompt_single: prompts.summarySingle, prompt_single_en: promptsEn.summarySingle,
      follow: "brief.ready",
      mounts: { dock: "top" },
    },
    {
      id: "diff", builtin_id: "diff", builtin: true, enabled: true, rank: 40,
      icon: "file-diff", tone: "review", label: "看改动风险", label_en: "Review change risks", mode: "draft",
      prompt: prompts.diff, prompt_en: promptsEn.diff,
      mounts: { dock: "top", session_scope: "dev" },
    },
    {
      id: "debug", builtin_id: "debug", builtin: true, enabled: true, rank: 50,
      icon: "bug", tone: "error", label: "排查失败", label_en: "Investigate failure", mode: "draft",
      prompt: prompts.debug, prompt_en: promptsEn.debug, when: "error",
      mounts: { dock: "top" },
    },
    {
      id: "plain", builtin_id: "plain", builtin: true, enabled: true, rank: 60,
      icon: "lightbulb", tone: "language", label: "大白话重讲", label_en: "Explain in plain language", mode: "preview",
      prompt: prompts.plain, prompt_en: promptsEn.plain,
      mounts: { dock: "none", message: true },
    },
    {
      id: "explain", builtin_id: "explain", builtin: true, enabled: true, rank: 70,
      icon: "book-open", tone: "language", label: "解释这段", label_en: "Explain selection", mode: "preview",
      prompt: prompts.explain, prompt_en: promptsEn.explain,
      mounts: { dock: "none", selection: true, selection_in: ["chat", "doc", "file", "inbox"] },
    },
    {
      id: "translate", builtin_id: "translate", builtin: true, enabled: true, rank: 80,
      icon: "languages", tone: "language", label: "翻译", label_en: "Translate", mode: "preview",
      prompt: prompts.translate, prompt_en: promptsEn.translate,
      mounts: { dock: "none", message: true, selection: true, selection_in: ["chat", "doc", "file", "inbox"] },
    },
    {
      id: "compare", builtin_id: "compare", builtin: true, enabled: true, rank: 90,
      icon: "arrow-left-right", tone: "review", label: "对比方案", label_en: "Compare options", mode: "preview",
      prompt: prompts.compare, prompt_en: promptsEn.compare,
      mounts: { dock: "none", message: true, selection: true, selection_in: ["chat", "doc", "file", "inbox"] },
    },
    {
      id: "review", builtin_id: "review", builtin: true, enabled: true, rank: 100,
      icon: "shield-check", tone: "review", label: "挑刺复核", label_en: "Critique the answer", mode: "draft",
      prompt: prompts.review, prompt_en: promptsEn.review,
      mounts: { dock: "none", message: true },
    },
    {
      id: "start", builtin_id: "start", builtin: true, enabled: true, rank: 110,
      icon: "play", tone: "analysis", label: "按此开工", label_en: "Start from this plan", mode: "draft",
      prompt: prompts.start, prompt_en: promptsEn.start, when: "hook", match: "plan.ready",
      mounts: { dock: "none", message: true },
    },
    {
      id: "edit", builtin_id: "edit", builtin: true, enabled: true, rank: 120,
      icon: "pen-line", tone: "language", label: "只改这一段", label_en: "Edit only this passage", mode: "draft",
      prompt: prompts.edit, prompt_en: promptsEn.edit,
      mounts: { dock: "none", selection: true, selection_in: ["chat", "file"] },
    },
    {
      id: "code", builtin_id: "code", builtin: true, enabled: true, rank: 130,
      icon: "shield-alert", tone: "review", label: "查代码与命令风险", label_en: "Review code and command risks", mode: "preview",
      prompt: prompts.code, prompt_en: promptsEn.code,
      mounts: { dock: "none", code: true },
    },
    {
      id: "tasks", builtin_id: "tasks", builtin: true, enabled: true, rank: 140,
      icon: "list-checks", tone: "analysis", label: "提炼结论待办", label_en: "Extract decisions and to-dos", mode: "preview", inbox_mode: "draft",
      prompt: prompts.tasks, prompt_en: promptsEn.tasks,
      mounts: { dock: "none", selection: true, selection_in: ["doc", "inbox"], inbox: "duomu" },
    },
    {
      id: "pr", builtin_id: "pr", builtin: true, enabled: true, rank: 150,
      icon: "git-pull-request", tone: "review", label: "梳理 PR 阻塞", label_en: "Identify PR blockers", mode: "draft",
      prompt: prompts.pr, prompt_en: promptsEn.pr,
      mounts: { dock: "none", inbox: "github" },
    },
  ];

  const defaultById = new Map(DEFAULT_PRESETS.map((item) => [item.id, item]));
  const presets = Object.fromEntries(DEFAULT_PRESETS.map((item) => [item.id, {
    icon: item.icon,
    tone: item.tone,
    label: [item.label, item.label_en],
    mode: item.mode,
  }]));

  const cloneItem = (item) => ({
    ...item,
    mounts: {
      ...(item.mounts || {}),
      ...(Array.isArray(item.mounts?.selection_in) ? { selection_in: [...item.mounts.selection_in] } : {}),
    },
    fields: Array.isArray(item.fields)
      ? item.fields.map((f) => ({ ...f, ...(Array.isArray(f.options) ? { options: [...f.options] } : {}) }))
      : [],
  });

  let runtimeConfig = {
    version: 1,
    revision: 0,
    preview_engine: "",
    preview_provider_id: "",
    preview_model: "",
    defaults_enabled: true,
    items: DEFAULT_PRESETS.map(cloneItem),
    starters: [],
    preview_status: { small_model_enabled: false, active_engine: "router", providers: [] },
    custom_count: 0,
    custom_limit: 32,
  };
  let runtimeById = new Map(runtimeConfig.items.map((item) => [item.id, item]));

  function applyConfig(cfg) {
    if (!cfg || !Array.isArray(cfg.items)) return runtimeConfig;
    const normalized = cfg.items
      .filter((raw) => !(raw && raw.builtin_id && RETIRED_BUILTIN_IDS.has(raw.builtin_id)))
      .map((raw) => {
        const def = raw.builtin_id ? defaultById.get(raw.builtin_id) : defaultById.get(raw.id);
        const merged = def ? { ...cloneItem(def), ...cloneItem(raw), builtin: true, builtin_id: def.id, id: def.id } : cloneItem(raw);
        if (def && !merged.label_en) merged.label_en = def.label_en;
        if (def && !merged.prompt_en && def.prompt_en) merged.prompt_en = def.prompt_en;
        if (def && !merged.prompt_single && def.prompt_single) merged.prompt_single = def.prompt_single;
        if (def && !merged.prompt_single_en && def.prompt_single_en) merged.prompt_single_en = def.prompt_single_en;
        return merged;
      });
    normalized.sort((a, b) => (a.rank || 0) - (b.rank || 0) || String(a.id).localeCompare(String(b.id)));
    runtimeConfig = {
      ...runtimeConfig,
      ...cfg,
      items: normalized,
    };
    runtimeById = new Map(normalized.map((item) => [item.id, item]));
    return runtimeConfig;
  }

  const isComposerDock = (dock) => dock === "top" || dock === "tools" || dock === "left" || dock === "right";
  const TOKEN_RE = /^[a-z0-9][a-z0-9._-]{0,39}$/;

  const getConfig = () => runtimeConfig;
  const listItems = () => runtimeConfig.items;
  const item = (id) => runtimeById.get(id) || defaultById.get(id) || null;
  const fieldsOf = (id) => {
    const it = item(id);
    if (!it) return [];
    const def = it.builtin_id ? defaultById.get(it.builtin_id) : null;
    if (window.DuomuI18n?.isEn?.() && def?.fields_en && it.prompt === def.prompt) return def.fields_en;
    return it.fields || [];
  };
  const modeOf = (id) => item(id)?.mode || presets[id]?.mode || "draft";
  const modeForSurface = (id, surface) => {
    const it = item(id);
    if (!it) return "draft";
    if (surface === "inbox" && it.inbox_mode) return it.inbox_mode;
    return it.mode || "draft";
  };

  function validateButton(it) {
    const isEn = !!window.DuomuI18n?.isEn?.();
    const msg = (zh, en) => (isEn ? en : zh);
    if (!it || !String(it.label || "").trim()) return msg("按钮名称不能为空", "Button name is required");
    if (!String(it.prompt || "").trim()) return msg("提示词内容不能为空", "Prompt template is required");
    const m = it.mounts || {};
    const dock = m.dock || "none";
    const hasAny = dock !== "none" || !!m.message || !!m.selection || !!m.code || !!m.inbox;
    if (!hasAny) return msg("至少需要选择一个挂载位置（或选择「仅快捷面板」）", "Choose at least one mount surface (or Finder only)");
    if (it.mode === "send" && (m.selection || m.inbox)) {
      return msg("划词与外部收件箱不支持「直接发送」，请改为写入草稿或独立预览", "Selection and external inbox do not support direct send — use Draft or Preview instead");
    }
    const hasCtxMount = !!m.message || !!m.selection || !!m.code || !!m.inbox;
    if (it.mode === "preview" && isComposerDock(dock) && !hasCtxMount && !it.input_source) {
      return msg("输入框按钮使用「独立预览」时，必须指定预览输入来源（当前草稿或最新回复）", "Composer preview buttons require an input source (current draft or latest reply)");
    }
    if (it.when === "hook") {
      if (!String(it.match || "").trim() || !TOKEN_RE.test(String(it.match).trim())) {
        return msg("按结果标记显示时必须填写合法标记（如 plan.ready）", "Enter a valid match marker (e.g. plan.ready)");
      }
      if (!m.message) return msg("按结果标记显示仅支持挂载在「AI 消息底栏」", "Marker-triggered buttons are supported only on AI message footers");
    }
    if ((it.when === "error" || it.when === "working" || it.when === "done") && !isComposerDock(dock)) {
      return msg("按会话状态（出错/运行中/完成）显示时必须挂载到输入框停靠位", "State-triggered buttons (error/working/done) must mount on a composer dock");
    }
    if (it.follow && !TOKEN_RE.test(String(it.follow).trim())) {
      return msg("输出标记格式不合法（仅允许小写字母、数字、点、横线和下划线）", "Invalid chain marker format (use lowercase letters, digits, dots, hyphens, or underscores)");
    }
    for (const f of (it.fields || [])) {
      if (f.type === "select") {
        const opts = Array.isArray(f.options) ? f.options.map((x) => String(x || "").trim()).filter(Boolean) : [];
        if (!opts.length) return msg(`下拉字段「${f.name}」至少需要一个选项`, `Dropdown field "${f.name}" needs at least one option`);
        if (f.default && !opts.includes(f.default)) return msg(`下拉字段「${f.name}」的默认值不在选项列表中`, `Default value for "${f.name}" is not in its options list`);
      }
    }
    return "";
  }

  function label(id) {
    const it = item(id);
    if (!it) return String(id || "");
    const def = it.builtin_id ? defaultById.get(it.builtin_id) : null;
    if (window.DuomuI18n?.isEn?.()) {
      if (def && it.label !== def.label) return it.label;
      return it.label_en || it.label;
    }
    return it.label || it.label_en || String(id || "");
  }

  function displayPrompt(it, kind) {
    if (!it) return "";
    const useSingle = !!(it.prompt_single && kind && kind !== "super");
    let text = useSingle ? it.prompt_single : (it.prompt || "");
    const def = it.builtin_id ? defaultById.get(it.builtin_id) : null;
    if (window.DuomuI18n?.isEn?.() && def) {
      if (useSingle && def.prompt_single_en && text === def.prompt_single) text = def.prompt_single_en;
      else if (!useSingle && def.prompt_en && text === def.prompt) text = def.prompt_en;
    }
    return text;
  }

  function instruction(id, kind) {
    const it = item(id);
    if (!it) return "";
    let text = displayPrompt(it, kind);
    // Generic follow marker injection: if a button declares follow (e.g. brief.ready
    // or a user-configured chain token) and doesn't already mention the marker,
    // append a clean protocol line so downstream hook buttons can match it.
    if (it.follow && TOKEN_RE.test(it.follow)) {
      const marker = `<!-- duomu:${it.follow} -->`;
      if (!text.includes(marker) && !(it.builtin_id === "summary" && it.follow === "brief.ready" && kind && kind !== "super")) {
        const suffix = window.DuomuI18n?.isEn?.()
          ? `\nWhen complete, end your reply with a standalone line: ${marker}`
          : `\n完成后请在末尾单独一行加上 ${marker}。`;
        text = text.trimEnd() + suffix;
      }
    }
    return text;
  }

  function lastTurnToolFailed(msgs) {
    if (!Array.isArray(msgs) || !msgs.length) return false;
    for (let i = msgs.length - 1; i >= 0; i--) {
      const m = msgs[i];
      if (!m) continue;
      if (m.kind === "user") break;
      if (m.kind === "tool") return Boolean(m.error || m.tool_failure);
    }
    return false;
  }

  function failed(kind, { entries = [], router, status, outcome = "", external = false, error = false, msgs = null } = {}) {
    if (kind === "pane") {
      if (status === "error" || status === "failed") return true;
      if (status === "blocked" || status === "working") return false;
      return outcome === "error" || outcome === "blocked" || lastTurnToolFailed(msgs);
    }
    if (kind === "ext") return Boolean(external) || lastTurnToolFailed(msgs);
    if (kind === "aside") return Boolean(error);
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
      case "load-error": return detail?.retrying ? previous : true;
      case "messages":
      case "send": return false;
      default: return previous;
    }
  }

  function inOpenFence(before) {
    let fence = "";
    for (const line of before.split("\n")) {
      const m = /^ {0,3}(`{3,}|~{3,})(.*)$/.exec(line);
      if (!m) continue;
      if (!fence) fence = m[1];
      else if (m[1].startsWith(fence) && !m[2].trim()) fence = "";
    }
    return Boolean(fence);
  }

  function stripMarker(text, markerName = "plan.ready") {
    const raw = String(text ?? "");
    const marker = `<!-- duomu:${markerName} -->`;
    const clean = raw.trimEnd();
    if (!clean.endsWith("\n" + marker) && clean !== marker) return raw;
    const before = clean.slice(0, -marker.length).trimEnd();
    return inOpenFence(before) ? raw : before;
  }

  const ANY_MARKER_RE = /(?:^|\n)<!-- duomu:([a-z0-9][a-z0-9._-]{0,39}) -->$/;
  function stripAllMarkers(text) {
    let cur = String(text ?? "");
    for (let guard = 0; guard < 4; guard++) {
      const clean = cur.trimEnd();
      const m = ANY_MARKER_RE.exec(clean);
      if (!m) break;
      const before = clean.slice(0, clean.length - m[0].length).trimEnd();
      if (inOpenFence(before)) break;
      cur = before;
    }
    return cur;
  }

  const stripPlanMarker = (text) => stripMarker(text, "plan.ready");
  const hasMarker = (text, markerName) => {
    if (!markerName || !TOKEN_RE.test(markerName)) return false;
    const raw = String(text ?? "").trimEnd();
    const target = `<!-- duomu:${markerName} -->`;
    // Support stacked trailing markers (e.g. plan.ready + custom token)
    let cur = raw;
    for (let guard = 0; guard < 4; guard++) {
      const m = ANY_MARKER_RE.exec(cur);
      if (!m) return false;
      const before = cur.slice(0, cur.length - m[0].length).trimEnd();
      if (inOpenFence(before)) return false;
      if (`<!-- duomu:${m[1]} -->` === target) return true;
      cur = before;
    }
    return false;
  };

  function composerActions(kind, error, development = kind === "pane", opts = {}) {
    const dock = opts.dock || "top";
    const runState = opts.runState || "";
    const isSingle = kind === "topic" || kind === "pane" || kind === "ext";
    return runtimeConfig.items.filter((it) => {
      if (!it.enabled) return false;
      if ((it.mounts?.dock || "none") !== dock) return false;
      if (it.when === "hook") return false;
      if (it.when === "error" && !error) return false;
      if (it.when === "working" && runState !== "working") return false;
      if (it.when === "done" && runState !== "done") return false;
      const scope = it.mounts?.session_scope || "";
      if (scope === "main" && kind !== "super") return false;
      if (scope === "single" && !isSingle) return false;
      if (scope === "dev" && !development) return false;
      if (scope === "aside" && kind !== "aside") return false;
      if (scope === "inbox") return false;
      if (kind === "aside" && scope !== "aside" && it.when !== "error") return false;
      return true;
    }).map((it) => it.id);
  }

  function messageActions(text) {
    return runtimeConfig.items.filter((it) => {
      if (!it.enabled || !it.mounts?.message) return false;
      if (it.when === "error" || it.when === "working" || it.when === "done") return false;
      if (it.when === "hook") return hasMarker(text, it.match);
      return true;
    }).map((it) => it.id);
  }

  function selectionActions(surface) {
    const mapped = surface === "doc" ? "doc" : surface === "file" ? "file" : surface === "inbox" ? "inbox" : "chat";
    return runtimeConfig.items.filter((it) => {
      if (!it.enabled || !it.mounts?.selection) return false;
      if (it.when) return false;
      const allowed = it.mounts?.selection_in;
      if (!Array.isArray(allowed) || !allowed.length) return mapped !== "inbox";
      return allowed.includes(mapped);
    }).map((it) => it.id);
  }

  function codeActions() {
    return runtimeConfig.items.filter((it) => it.enabled && it.mounts?.code && !it.when).map((it) => it.id);
  }

  function inboxActions(channelMode) {
    if (channelMode === "reply") return [];
    return runtimeConfig.items.filter((it) => {
      if (!it.enabled || it.when) return false;
      const target = it.mounts?.inbox || "";
      if (channelMode === "github") return target === "github" || (it.id === "tasks" && target === "duomu");
      return target === channelMode;
    }).map((it) => it.id);
  }

  // Unified quick-chip source for ext-conv.js (AI draft & send-to-Duomu tabs).
  // When the extension is disabled, cleanly restores the original built-in chips
  // without exposing unclickable extension buttons.
  function inboxChips(mode, enabled = true) {
    const isEn = !!window.DuomuI18n?.isEn?.();
    if (mode === "ai") {
      const base = [
        { attr: "data-conv-ai-quick", value: "先回复收到，告知我会跟进", label: isEn ? "Acknowledge" : "先回收到" },
        { attr: "data-conv-ai-quick", value: "说明正在排查，有进展同步", label: isEn ? "Share progress" : "同步进展" },
        { attr: "data-conv-ai-quick", value: "礼貌说明改期到明天下午", label: isEn ? "Reschedule" : "礼貌改期" },
      ];
      if (!enabled) return base;
      const extChips = inboxActions("ai").map((id) => ({
        promptId: id,
        label: label(id),
        tone: item(id)?.tone || "language",
        icon: item(id)?.icon || "",
      }));
      return [...extChips, ...base];
    }
    if (mode === "duomu") {
      const base = [
        { attr: "data-conv-duomu-quick", value: "帮我总结这个会话的重点结论和待办", label: isEn ? "Summarize" : "总结要点" },
        { attr: "data-conv-duomu-quick", value: "根据会话里提到的报错和需求，帮我查一下相关代码", label: isEn ? "Check code" : "查相关代码" },
      ];
      if (!enabled) {
        return [...base, { attr: "data-conv-duomu-quick", value: "把会话里需要我处理的事情列个清单", label: isEn ? "Extract to-dos" : "提取待办" }];
      }
      const extChips = inboxActions("duomu").map((id) => ({
        promptId: id,
        label: label(id),
        tone: item(id)?.tone || "analysis",
        icon: item(id)?.icon || "",
      }));
      return [...base, ...extChips];
    }
    return [];
  }

  const quoteDraft = (text, quote) => quote
    ? quote.split(/\r?\n/).map((line) => "> " + line).join("\n") + "\n\n" + text : text;

  function buttons(ids, group, opts = {}) {
    const valid = (Array.isArray(ids) ? ids : []).filter((id) => !!item(id));
    if (!valid.length) return "";
    const isDockLike = group === "dock" || group === "tools" || group === "left" || group === "right";
    const dockSlot = group === "dock" ? "top" : isDockLike ? group : "";
    const surfaceAttr = opts?.surface ? ` data-prompt-surface="${escAttr(opts.surface)}"` : "";
    const canDrag = isDockLike && !opts?.surface && opts?.draggable !== false;
    const slotAttr = dockSlot && !opts?.surface ? ` data-prompt-dock-slot="${escAttr(dockSlot)}"` : "";
    return `<span class="prompt-buttons prompt-buttons-${escAttr(group)}"${slotAttr} title="">${valid.map((id) => {
      const it = item(id);
      const icon = it.icon || "sparkles";
      const tone = it.tone || "analysis";
      const title = escAttr(label(id));
      const showLab = isDockLike && !!it.show_label;
      const tipAttr = !showLab ? ` data-tip="${title}" data-prompt-tip="${title}"` : "";
      const labHtml = showLab ? `<span class="pb-btn-lab">${title}</span>` : "";
      const dragAttr = canDrag ? ` draggable="true" data-prompt-dock="${escAttr(it.mounts?.dock || dockSlot)}"` : "";
      return `<button type="button"${showLab ? ' class="has-label"' : ""} data-prompt-button="${escAttr(id)}" data-prompt-tone="${escAttr(tone)}"${surfaceAttr}${dragAttr} aria-label="${title}"${tipAttr}>${window.duomuIcons?.svg(icon) || ""}${labHtml}</button>`;
    }).join("")}</span>`;
  }

  window.duomuPromptButtons = {
    DEFAULT_PRESETS,
    presets,
    applyConfig,
    getConfig,
    listItems,
    item,
    fieldsOf,
    modeOf,
    modeForSurface,
    isComposerDock,
    validateButton,
    lastTurnToolFailed,
    label,
    displayPrompt,
    instruction,
    failed,
    externalError,
    composerActions,
    messageActions,
    selectionActions,
    codeActions,
    inboxActions,
    inboxChips,
    buttons,
    stripPlanMarker,
    stripAllMarkers,
    stripMarker,
    hasMarker,
    quoteDraft,
  };
})();

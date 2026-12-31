(() => {
  "use strict";
  const planMarker = "<!-- duomu:plan.ready -->";

  const prompts = {
    summaryMain: `请告诉我，我交代的事现在都怎么样了。先拿未完成的请求和任务清单，跟最近对话逐条对一遍，再在这里回复，手机上一屏左右，篇幅主要留给重点和进展。
开头一句话说结论；真出了故障，或有事今天就到期，也在这句里说。
接着用一个 \`kpi\` 代码块放四个数，依次是卡点/待拍板、进行中、排队中、已完成，每行严格写成 \`名称 | 几件 | 半句说明\`。照清单数，一件事只算进一格，没有就写 0 件，数不准的在说明里写明。卡点/待拍板的说明写成「几件等你，几件卡住」。卡住是指要等别人批准、等额度这类外部条件才能往下走，在评审、等上线或到点再看的不算。已完成只算今天做完的，也按事情数，同一件事的几条请求算一件。
再用一个 \`timeline\` 代码块写进展，三到五行，先写做完的，再写在做的，最后写接下来几点有什么。同类的事并成一行，每行只讲一个重点，说清现在能用上什么或走到哪一步，不要罗列事名。每行严格写成 \`状态 | 一句短话\`，状态只用 done、running、pending。两个代码块的文字里都不用竖线和 Markdown。
最后用 \`> [!WARNING] 等你和卡住的\` 提示块，最多两行，不再报数：一行点名等我的，只点急的和要我拍板的，其余用「另有几件」带过；一行点名卡住的、各卡在哪。不写代价、建议和背景。没有的那行不写，都没有就省掉整块。
我答过、忽略或设了免扰的不提，以任务清单的标记为准。用我当时的叫法，不写会话名、版本号和内部步骤，不放链接；没依据的时间不写，上线了没验证的别说成能用了。
只读，不改文件，不对外发送。`,

    summarySingle: `请告诉我，这个会话里我交代的事现在怎么样了。先把我提过的要求逐条对一遍，再写：
1. 第一句先说结果：能用了、做好等上线、在做，还是卡住；再说什么时候能用，没依据就只写「时间未定」，不要估。需要我做什么才写，没验证的要写明。
2. 还没做到的要求每条一行，用我当时的叫法，一条都不能漏；已做到的简短带过。
3. 要我定的只列我还没答、也没忽略的，附上你的建议；没有就直说没有。
4. 我多半在手机上看：用短句和列表，事情简单就几句话说完，不凑数字和表格。文件、命令等细节只留我用得上的，放在最后。
只读，不改文件，不对外发送。`,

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
    summaryMain: `Tell me where everything I asked for stands. First check open requests and the task list against our recent conversation, item by item. Then reply here, in about one phone screen, giving most of the space to the highlights and progress.
Open with the conclusion in one short sentence. If something is broken or due today, say so in that sentence.
Next put four numbers in one \`kpi\` code block, in this order: Blocked/Decisions, In progress, Queued, Completed. Write each line strictly as \`name | number | two to four words\`. Count from the lists, put each item under one number only, write 0 when there is none, and say so in the note when a count is uncertain. For Blocked/Decisions, note how many wait on me and how many are blocked. Blocked means it cannot move until something outside happens, such as an approval or a quota reset; items in review, awaiting release or due for a later check are not blocked. For Completed, count only things finished today, with several requests for one thing counted once.
Then show progress in one \`timeline\` code block of three or four lines: what is finished, then what is in progress, then what is coming up and when. Merge similar items, keep each line to one point in about ten words, and say what I can use now or how far it has got instead of listing names. Write each line strictly as \`status | one short sentence\`, using only done, running or pending. Use no pipes or Markdown in the text of either block.
End with a \`> [!WARNING] Waiting on you or blocked\` callout of at most two lines, about fifteen words each, without repeating the counts. On one, name what waits on me, only the urgent ones and those I must decide, and cover the rest with "N more". On the other, name what is blocked and on what. Leave out costs, suggestions and background. Drop a line that has nothing to say, and drop the callout if both are empty.
Skip anything I answered, dismissed or muted, going by the marks in the task list. Address me as "you" and use the names I used, without session names, version numbers, internal steps or links. Give no time without evidence, say "no date yet" when a release time is not set, and do not call something usable if it is live but unverified.
Read only: change no files and send nothing elsewhere.`,

    summarySingle: `Tell me where the work I asked for in this session stands. First check every request I made here, one by one. Then write:
1. Lead with the outcome: usable now, done and awaiting release, in progress, or blocked. Then say when I can use it; without evidence, write only "no date yet" and do not estimate. Mention my part only when I need to act. Say what is unverified.
2. Give each unmet request its own line, using the name I used, and leave none out. Cover finished ones briefly.
3. List only decisions I have neither answered nor dismissed, each with your recommendation. If there are none, say so.
4. I am probably reading on a phone. Use short sentences and lists, and a few sentences when the work is simple. Do not pad with metrics or tables. Keep only the file and command details I can use, and put them last.
Read only: change no files and send nothing elsewhere.`,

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

  // English localization for Pro starter templates added as custom buttons.
  const STARTER_EN = {
    "pro-pr-summary": {
      label_zh: "生成 PR 说明", label_en: "Generate PR summary",
      prompt_zh: "请基于当前分支改动和已跑验证，整理一份可直接粘贴的 PR / 提交说明：\n1. 改了什么（按模块分点，保留准确文件名/函数名）；\n2. 为什么改（根因或背景）；\n3. 验证结果（列出实际跑过的命令与结果，未跑的标明）；\n4. 遗留风险或回滚注意事项。\n只输出草稿，不要执行 git commit/push。",
      prompt_en: "Based on the current branch diff and verification runs, draft a ready-to-paste PR / commit summary:\n1. What changed (bullet by module, keeping exact file/function names);\n2. Why it changed (root cause or background);\n3. Verification results (commands actually run and outcomes; note anything not run);\n4. Remaining risks or rollback notes.\nOutput draft text only — do not run git commit/push.",
    },
    "pro-unit-tests": {
      label_zh: "为代码补单测", label_en: "Add unit tests",
      prompt_zh: "请针对当前改动或选中代码梳理最值得补齐的单元测试：\n1. 优先覆盖边界条件、异常分支与回归点；\n2. 遵循仓库现有测试框架和命名规范；\n3. 先列出测试用例清单并说明每条测什么，等我确认后再写或直接补齐并运行验证。",
      prompt_en: "Identify the highest-value unit tests missing for the current changes or selected code:\n1. Prioritize boundary conditions, error paths, and regression points;\n2. Follow the repository's existing test framework and naming conventions;\n3. List the test cases and what each verifies first, then write and run them once I confirm.",
    },
    "pro-log-analyze": {
      label_zh: "分析报错日志", label_en: "Analyze error log",
      prompt_zh: "请只读分析这段报错日志或堆栈：\n1. 标出第一条根因错误与触发位置（过滤级联噪音）；\n2. 列出 1–3 个最可能的原因与对应排查命令；\n3. 缺少上下文时明确说明还需补看哪段日志。",
      prompt_en: "Analyze this error log or stack trace read-only:\n1. Pinpoint the first root-cause error and trigger location (filtering cascading noise);\n2. List 1–3 most likely causes with diagnostic commands;\n3. State clearly what additional log slice is needed if context is missing.",
    },
    "pro-repo-scout": {
      label_zh: "只读摸底项目", label_en: "Scout codebase",
      prompt_zh: "请围绕「{{?目标模块或问题}}」对当前仓库做一次只读摸底：\n1. 核心目录、入口文件与关键数据结构（附 file:line）；\n2. 主链路调用顺序与状态持久化位置；\n3. 现有测试与常规验证命令。\n严禁修改任何文件。",
      prompt_en: "Perform a read-only architecture tour of this repository focused on \"{{?Target module or question}}\":\n1. Core directories, entry points, and key data structures (with file:line);\n2. Primary call flow and state persistence locations;\n3. Existing tests and standard verification commands.\nDo not modify any files.",
      fields_zh: [{ name: "目标模块或问题", type: "text" }],
      fields_en: [{ name: "Target module or question", type: "text" }],
    },
    "pro-multi-translate": {
      label_zh: "多语种精翻", label_en: "Multi-language translate",
      prompt_zh: "请将选中内容翻译为「{{?目标语言}}」（风格：{{?风格}}）：\n1. 保留代码块、命令、路径、URL、API 字段与产品专有名词原文；\n2. 只输出可直接使用的译文正文。",
      prompt_en: "Translate the selected content into {{?Target language}} (style: {{?Style}}):\n1. Preserve code blocks, commands, file paths, URLs, API fields, and product terms verbatim;\n2. Output only the ready-to-use translation.",
      fields_zh: [
        { name: "目标语言", type: "select", options: ["英文", "简体中文", "日文", "韩文", "法文", "德文"], default: "英文" },
        { name: "风格", type: "select", options: ["自然专业", "简明口语", "正式书面"], default: "自然专业" },
      ],
      fields_en: [
        { name: "Target language", type: "select", options: ["English", "Simplified Chinese", "Japanese", "Korean", "French", "German"], default: "English" },
        { name: "Style", type: "select", options: ["Natural & professional", "Concise & conversational", "Formal written"], default: "Natural & professional" },
      ],
    },
    "pro-polish-draft": {
      label_zh: "润色当前草稿", label_en: "Polish current draft",
      prompt_zh: "请润色我输入框里的这段草稿，让表达更清晰、精炼、有条理：\n1. 保持原有立场、事实、数字和专有名词不变；\n2. 去掉重复赘述与模糊修饰；\n3. 直接输出改后版本，无需额外点评。",
      prompt_en: "Polish the draft currently in my composer so it is clearer, tighter, and better structured:\n1. Preserve the original stance, facts, numbers, and proper nouns;\n2. Remove repetition and vague filler;\n3. Output only the revised version with no extra commentary.",
    },
    "pro-team-brief": {
      label_zh: "转团队简报发飞书", label_en: "Team brief to Feishu",
      prompt_zh: "请把目标进展汇报改写成一份适合发给飞书（接收对象：{{?目标群或接收人}}）的团队简报草稿：\n1. 顶部一句话结论；\n2. 分「已完成 / 进行中 / 需协同或卡点」三段精简要点；\n3. 去掉内部调试细节和敏感路径；\n4. 仅在预览中展示正文并提醒我二次确认接收群/人后再发，严禁自动代发。",
      prompt_en: "Rewrite the target progress update into a concise team brief draft for Feishu (recipient: {{?Target group or recipient}}):\n1. One-sentence headline conclusion at the top;\n2. Three tight sections: Completed / In Progress / Coordination & Blockers;\n3. Strip internal debug details and sensitive paths;\n4. Show the draft in preview only and remind me to double-check the recipient before sending — never send automatically.",
      fields_zh: [{ name: "目标群或接收人", type: "text", optional: true }],
      fields_en: [{ name: "Target group or recipient", type: "text", optional: true }],
    },
    "pro-gif-intro": {
      label_zh: "制作四幕介绍动图发飞书", label_en: "4-scene intro GIF for Feishu",
      prompt_zh: "请基于目标消息规划一份面向飞书（接收对象：{{?目标群或接收人}}）的四幕介绍动图（GIF）分镜与文案草案：\n1. 第 1 幕「痛点/背景」、第 2 幕「核心解法」、第 3 幕「关键效果/数据」、第 4 幕「下一步/行动呼吁」，每幕给出画面元素与 ≤18 字大标题；\n2. 列出生成 GIF 所需的尺寸、帧率与配色建议；\n3. 仅在预览输出方案，等我选定接收群/人并二次确认后再制作或外发。",
      prompt_en: "Plan a 4-scene intro GIF storyboard and copy draft for Feishu (recipient: {{?Target group or recipient}}) based on the target message:\n1. Scene 1 \"Pain point / Context\", Scene 2 \"Core solution\", Scene 3 \"Key impact / Metrics\", Scene 4 \"Next step / Call to action\" — provide visual elements and a concise headline for each;\n2. Recommend dimensions, frame rate, and color palette for rendering the GIF;\n3. Output the plan in preview only until I confirm the target recipient.",
      fields_zh: [{ name: "目标群或接收人", type: "text", optional: true }],
      fields_en: [{ name: "Target group or recipient", type: "text", optional: true }],
    },
    "pro-compare-draft": {
      label_zh: "对比方案（草稿）", label_en: "Compare options (draft)",
      prompt_zh: "请把这里提到的多个备选方案做一次结构化对比：\n1. 用表格对比核心思路、适用场景、改动成本、主要风险与可逆性；\n2. 给出明确推荐项及唯一前提条件；\n3. 只做分析，先不要修改文件。",
      prompt_en: "Compare the candidate options mentioned here in a structured breakdown:\n1. Use a table comparing core approach, best fit, implementation cost, main risks, and reversibility;\n2. State a clear recommendation and its single key prerequisite;\n3. Analysis only — do not modify files.",
    },
    "pro-meeting-notes": {
      label_zh: "整理会议纪要", label_en: "Meeting minutes",
      prompt_zh: "请将这段讨论整理成结构化会议纪要：\n1. 会议议题与核心结论；\n2. 待决分歧与补充背景；\n3. 行动项表格（事项 | 负责人 | 截止时间，未提及标「待确认」）。\n严格基于原文，不要脑补。",
      prompt_en: "Distill this discussion into structured meeting minutes:\n1. Agenda topics and core decisions;\n2. Open disagreements and supporting context;\n3. Action-item table (Task | Owner | Due date; mark unspecified items as \"TBD\").\nStick strictly to the source text without inventing details.",
    },
    "pro-verify-source": {
      label_zh: "核实源码出处", label_en: "Verify against source",
      prompt_zh: "请只读核实引用内容里的技术论断是否准确：\n1. 到仓库源码或一手文档核对对应实现（附精确 file:line）；\n2. 明确标出哪些一致、哪些有出入、哪些缺少证据；\n3. 不要修改文件。",
      prompt_en: "Fact-check the technical claims in the quoted passage read-only:\n1. Verify against repository source code or primary docs (cite exact file:line);\n2. Clearly mark what matches, what differs, and what lacks evidence;\n3. Do not modify any files.",
    },
    "pro-ask-progress": {
      label_zh: "询问当前进度", label_en: "Ask status",
      prompt_zh: "请用 3–5 句话简短同步当前进度：已完成什么、正在做什么、有无卡点、预计下一步何时可验收。不要展开长日志。",
      prompt_en: "Give a brief 3–5 sentence status update: what is done, what is currently running, any blockers, and when the next milestone will be ready to verify. Skip raw logs.",
    },
    "pro-check-delivery": {
      label_zh: "完成后核对交付", label_en: "Verify delivery",
      prompt_zh: "请按交付验收标准对最新交付结果做一次只读核对：\n1. 对照初始需求逐条核对是否全部闭环；\n2. 检查是否附带实跑过的单测/构建/端到端命令与证据；\n3. 标出缺失项、遗留风险或待确认细节。",
      prompt_en: "Run a read-only acceptance check against the latest deliverable:\n1. Verify every initial requirement is closed;\n2. Confirm real unit, build, and E2E verification commands and results are attached;\n3. Flag any missing items, residual risks, or open details.",
    },
  };

  window.duomuPromptButtonsData = {
    DEFAULT_PRESETS,
    STARTER_EN,
    RETIRED_BUILTIN_IDS,
  };
})();

duomuApp.register(function* (shared) {
  "use strict";
  yield {
    get kbGroupCardHTML() { return kbGroupCardHTML; },
    get hydrateKBGroupCard() { return hydrateKBGroupCard; },
  };

  const { esc, ico } = shared;
  const PATH = "/api/super/kb/group";
  const DEPARTMENTS = "/api/super/asker-departments";
  const tt = (key, fallback, vars) => globalThis.DuomuI18n?.t(key, vars, fallback) ?? fallback;
  const lines = (text) => text.split("\n").map((line) => line.trim()).filter(Boolean);

  function listHTML(id, title, desc, placeholder) {
    return `<div class="kb-set-row set-row set-row-flush set-row-divided">
        <div class="set-row-main"><b class="set-row-title" id="${id}-title">${esc(title)}</b></div>
        <small class="set-row-desc" id="${id}-desc">${esc(desc)}</small>
        <textarea id="${id}" class="kb-group-list" rows="5" spellcheck="false" disabled
          aria-labelledby="${id}-title" aria-describedby="${id}-desc" placeholder="${esc(placeholder)}"></textarea>
      </div>`;
  }

  // The server says what is wrong in codes: the words are for the page's language.
  const problems = new Map([
    ["damaged", ["kb.groupProblemDamaged", "名单有误，现在搜什么都不给。改好后保存"]],
    ["takeover", ["kb.groupProblemTakeover", "主备切换过，两份名单都可能不是最新的，现在搜什么都不给。核对后保存名单"]],
  ]);
  const departmentProblems = new Map([
    ["damaged", ["kb.groupDepartmentsDamaged", "名单读不出来，现在谁都不放行"]],
    ["none", ["kb.groupDepartmentsNone", "还没有名单，现在谁都不放行"]],
  ]);
  const errors = new Map([
    ["changed", ["kb.groupErrorChanged", "名单刚在别处改过，核对后再试"]],
    ["empty_list", ["kb.groupErrorEmpty", "先填不给的名单，再打开"]],
    ["too_many_lines", ["kb.groupErrorTooMany", "不给的名单最多 500 行"]],
    ["line_too_long", ["kb.groupErrorLong", "「{line}」太长，最多 300 个字"]],
    ["line_too_short", ["kb.groupErrorShort", "「{line}」太短，写完整一点"]],
    ["line_link", ["kb.groupErrorLink", "「{line}」里的链接认不出。飞书文档链接写在「只挡这个名字」的行首，后面空一格再写说明"]],
    ["line_chat", ["kb.groupErrorChat", "「{line}」里的群 ID 认不出。群 ID 写在「只挡这个名字」的行首，后面空一格再写说明"]],
    ["line_unusable", ["kb.groupErrorUnusable", "「{line}」没法用来查找，换个写法"]],
  ]);
  const say = (known, vars) => tt(known[0], known[1].replace("{line}", vars?.line ?? ""), vars);
  // failure is what a request ended with; sent is the list it carried.
  function failureText(failure, sent, otherwise) {
    const known = errors.get(failure.code);
    if (!known) return otherwise;
    const text = sent?.[failure.data?.line - 1]?.text ?? "";
    return say(known, { line: text.length > 20 ? text.slice(0, 20) + "…" : text });
  }
  const loadFailed = () => tt("kb.groupLoadFailed", "读不到设置，稍后再打开看看");
  const saveFailed = () => tt("kb.groupSaveFailed", "没保存上，稍后再试");

  function kbGroupCardHTML() {
    return `<section class="card set-sec" id="kb-group-card">${bodyHTML()}</section>`;
  }

  function bodyHTML() {
    const title = tt("kb.groupTitle", "同事搜知识库");
    return `<header><div><h4>${ico("users")}${esc(title)}</h4>
        <p>${esc(tt("kb.groupDesc", "名单里的部门的人用他人唤起词提问时，群友助手可以搜整理好的项目进展、知识点和文档摘要。私聊、保密群、群里原话和密钥始终不给，每次查询都记在「自动化 → 事件 → 日志记录」。"))}</p></div></header>
      <div class="kb-set-row set-row set-row-flush">
        <div class="set-row-main">
          <b class="set-row-title">${esc(tt("kb.groupEnabled", "允许搜索"))}</b>
          <div class="set-row-ctrl">
            <button type="button" id="kb-group-enabled" class="switch" role="switch" aria-checked="false" disabled
              aria-label="${esc(title)}"></button>
          </div>
        </div>
      </div>
      <div class="kb-set-row set-row set-row-flush set-row-divided" id="kb-group-departments"></div>
      ${listHTML("kb-group-mentions", tt("kb.groupMentions", "提到就不给"),
        tt("kb.groupMentionsDesc", "每行一个词。标题、别名、正文、所属项目或来源群名里出现就不给，空格、大小写和横线不影响。"),
        tt("kb.groupMentionsPlaceholder", "例如：示例项目"))}
      ${listHTML("kb-group-names", tt("kb.groupNames", "只挡这个名字"),
        tt("kb.groupNamesDesc", "每行一个项目、主题、文档或群的完整名字。只挡它自己和来自它的内容，别处提到不受影响。行首写群的数字 ID 或文档链接就按它认，改名后也挡。"),
        tt("kb.groupNamesPlaceholder", "例如：示例项目周会群"))}
      <div class="kb-set-status set-row-field">
        <span class="set-row-acts">
          <button type="button" class="btn small primary" id="kb-group-save" disabled>${esc(tt("kb.groupSave", "保存名单"))}</button>
        </span>
        <span class="kb-group-status" role="status"></span>
      </div>`;
  }

  const nameList = (title, list) => list.length ? `<details class="kb-group-changes">
      <summary>${esc(title)}</summary><ul>${list.map((name) => `<li>${esc(name)}</li>`).join("")}</ul>
    </details>` : "";

  const day = (() => {
    let fmt, fmtTz = "";
    return (when) => {
      const d = new Date(when);
      if (isNaN(d)) return "Invalid Date";
      const tz = `${new Date(Date.UTC(2026, 0, 1, 12)).getTimezoneOffset()}|${new Date(Date.UTC(2026, 6, 1, 12)).getTimezoneOffset()}|${new Date().getTimezoneOffset()}`;
      if (!fmt || fmtTz !== tz) { fmtTz = tz; fmt = new Intl.DateTimeFormat("sv-SE"); }
      return fmt.format(d);
    };
  })();

  function departmentsHTML({ at, count, problem, proposed } = {}, error) {
    const known = departmentProblems.get(problem);
    const state = known ? say(known) : at ? tt("kb.groupDepartmentsNow", `${count} 个部门，${day(at)} 确认`, { count, day: day(at) }) : "";
    const change = proposed && `<small class="set-row-desc">${esc(tt("kb.groupDepartmentsProposed",
        `有一份新名单等你确认：共 ${proposed.count} 个部门，${day(proposed.at)} 提交。确认后替换现在的。`,
        { count: proposed.count, day: day(proposed.at) }))}</small>
      ${nameList(tt("kb.groupDepartmentsAdded", `新增 ${proposed.added.length} 个`, { n: proposed.added.length }), proposed.added)}
      ${nameList(tt("kb.groupDepartmentsRemoved", `去掉 ${proposed.removed.length} 个`, { n: proposed.removed.length }), proposed.removed)}
      <button type="button" class="btn small primary" id="kb-group-departments-confirm">${esc(tt("kb.groupDepartmentsConfirm", "确认新名单"))}</button>`;
    return `<div class="set-row-main"><b class="set-row-title">${esc(tt("kb.groupDepartments", "可看内部资料的部门"))}</b></div>
      <small class="set-row-desc${known ? " kb-set-err" : ""}">${esc(state)}</small>
      <div class="kb-group-more">${change || ""}
        ${error ? `<small class="set-row-desc kb-set-err" role="alert">${esc(error())}</small>` : ""}</div>`;
  }

  // Who counts as a colleague. Nothing changes until the very list shown here
  // is confirmed. changed hears of every new state.
  function hydrateDepartments(root, changed) {
    let view; // undefined while the list isn't there to look at
    let error; // makes the words, which can be wanted again in another language
    async function load() {
      view = error = undefined;
      changed();
      try {
        view = await shared.api(DEPARTMENTS);
      } catch {
        error = loadFailed;
      }
      draw();
      changed();
    }
    async function confirmProposed() {
      try {
        view = await shared.api(DEPARTMENTS, { body: { digest: view.proposed.digest } });
        error = undefined;
        shared.toast?.(tt("kb.saved", "已保存"));
      } catch (err) {
        if (err.status === 409) await load();
        if (view) error = () => failureText(err, null, saveFailed());
      }
      draw();
      changed();
    }
    function draw() {
      const row = root.querySelector("#kb-group-departments");
      row.innerHTML = departmentsHTML(view, error);
      const confirm = row.querySelector("#kb-group-departments-confirm");
      confirm?.addEventListener("click", () => {
        confirm.disabled = true;
        return confirmProposed();
      });
    }
    void load();
    return { draw, load, digest: () => view && (view.digest ?? ""), failed: () => Boolean(error) && !view };
  }

  let relabel = () => {};
  globalThis.DuomuI18n?.onChange?.(() => relabel());

  async function hydrateKBGroupCard(root) {
    let toggle, mentions, names, save, status;
    let cfg;
    let busy = false;
    let error; // as in hydrateDepartments
    let departments;

    const saved = (mention) => cfg.block.filter((b) => Boolean(b.mention) === mention).map((b) => b.text);
    const typed = () => [
      ...lines(mentions.value).map((text) => ({ text, mention: true })),
      ...lines(names.value).map((text) => ({ text })),
    ];
    const dirty = () => lines(mentions.value).join("\n") !== saved(true).join("\n") ||
      lines(names.value).join("\n") !== saved(false).join("\n");

    function bind() {
      toggle = root.querySelector("#kb-group-enabled");
      mentions = root.querySelector("#kb-group-mentions");
      names = root.querySelector("#kb-group-names");
      save = root.querySelector("#kb-group-save");
      status = root.querySelector(".kb-group-status");
      // The switch leaves an unsaved list alone.
      toggle.addEventListener("click", () => submit({ enabled: !cfg.enabled, block: cfg.block }));
      save.addEventListener("click", async () => {
        if (await submit({ enabled: cfg.enabled, block: typed() })) {
          fill();
          draw();
        }
      });
      for (const field of [mentions, names]) {
        field.addEventListener("input", () => {
          error = undefined;
          draw();
        });
      }
    }
    function fill() {
      mentions.value = saved(true).join("\n");
      names.value = saved(false).join("\n");
    }
    function draw() {
      const problem = problems.get(cfg?.problem);
      // Saving vouches for the list of departments too, so it has to be there.
      const unseen = cfg && departments.digest() === undefined;
      const text = error?.() || [problem && say(problem), unseen && (departments.failed()
        ? tt("kb.groupDepartmentsUnread", "部门名单没读到，现在不能保存，稍后再打开看看")
        : tt("kb.groupDepartmentsLoading", "正在读部门名单，读到后才能保存"))].filter(Boolean).join(tt("kb.groupAnd", "。"));
      toggle.setAttribute("aria-checked", String(cfg?.enabled === true));
      mentions.disabled = names.disabled = busy || !cfg;
      // A problem is put right by saving the list, not by the switch.
      toggle.disabled = busy || !cfg || unseen || Boolean(problem);
      save.disabled = busy || !cfg || unseen || !(problem || dirty());
      status.textContent = text;
      status.classList.toggle("kb-set-err", Boolean(text));
    }

    async function submit(next) {
      if (busy) return false;
      busy = true;
      error = undefined;
      draw();
      try {
        cfg = await shared.api(PATH, { body: { ...next, version: cfg.version, takeover: cfg.takeover, departments: departments.digest() } });
        shared.toast?.(tt("kb.saved", "已保存"));
      } catch (err) {
        error = () => failureText(err, next.block, saveFailed());
        // Another page saved first: keep what was typed here, on top of the newer version.
        if (err.status === 409) {
          cfg = await shared.api(PATH).catch(() => cfg);
          await departments.load();
        }
      }
      busy = false;
      draw();
      return !error;
    }

    bind();
    departments = hydrateDepartments(root, () => draw());
    relabel = () => {
      if (!root.isConnected) return;
      const kept = [mentions.value, names.value];
      root.innerHTML = bodyHTML();
      bind();
      [mentions.value, names.value] = kept;
      draw();
      departments.draw();
    };
    try {
      cfg = await shared.api(PATH);
      fill();
    } catch {
      error = loadFailed;
    }
    draw();
  }
});

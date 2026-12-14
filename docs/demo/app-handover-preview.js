/* The "Switch Agent" handover in two steps: pick the agent that takes over,
   then confirm what it receives — the editable first goal, the recent turns to
   keep and the note. It lives inside the shared #router-picker sheet; the
   submit state machine stays in app-handover-switch.js. */
collieApp.register(function* (shared) {
  "use strict";
  yield {
    get handoverPreviewHTML() { return handoverPreviewHTML; },
    get startHandoverPreview() { return startHandoverPreview; },
    get resetHandoverPreview() { return resetHandoverPreview; },
    get handoverSelectionUsable() { return handoverSelectionUsable; },
    get estimateHandoverChars() { return estimateHandoverChars; },
  };

  const tx = shared.tx;
  // Mirrors the per-turn prefix renderHandoverPrompt writes ("用户：…\n").
  const TURN_FRAME = 4;

  // Something must reach the new agent: a goal, a kept turn or the note.
  function handoverSelectionUsable(goal, turnCount, note) {
    return !!(String(goal || "").trim() || turnCount > 0 || String(note || "").trim());
  }

  // The server measured the full brief; adjust it for the edits so far.
  function estimateHandoverChars(brief, goal, kept, note) {
    const turns = brief.turns || [];
    const dropped = turns.reduce((n, t, i) => n + (kept.includes(i) ? 0 : t.text.length + TURN_FRAME), 0);
    const noteText = String(note || "").trim();
    return Math.max(0, (brief.chars || 0) + goal.length - (brief.goal || "").length - dropped + (noteText ? noteText.length + TURN_FRAME : 0));
  }

  function handoverPreviewHTML() {
    return `<p class="span2 handover-step-sum" hidden></p>
      <div class="span2 handover-brief" hidden>
        <p class="handover-stale" hidden><span>${shared.esc(tx("handover.previewStale", "会话有新内容，预览已过期"))}</span>
          <button type="button" class="btn small" data-preview-refresh>${shared.esc(tx("handover.previewRefresh", "刷新预览"))}</button></p>
        <div class="handover-brief-body"></div>
      </div>`;
  }

  function footCancel(form) { return form.querySelector('.sheet-foot .btn[value="cancel"]'); }

  // Any fresh open of the sheet (the Router's own switch too) starts clean.
  function resetHandoverPreview(form) {
    form._handoverPreview = null;
    form.closest("dialog")?.removeAttribute("data-handover-step");
    const note = form.querySelector("#router-picker-note");
    if (note) note.hidden = false;
    const cancel = footCancel(form);
    if (cancel?.hasAttribute("data-handover-back")) {
      cancel.removeAttribute("data-handover-back");
      cancel.textContent = tx("common.cancel", "取消");
    }
  }

  // Wires the preview for one open of the sheet. onChange re-evaluates the
  // primary button after every step or selection change.
  function startHandoverPreview(form, source, { onChange }) {
    resetHandoverPreview(form);
    const dialog = form.closest("dialog");
    const fields = form.querySelector(".set-grid");
    const sum = fields.querySelector(".handover-step-sum");
    const box = fields.querySelector(".handover-brief");
    const body = box.querySelector(".handover-brief-body");
    const stale = box.querySelector(".handover-stale");
    const noteField = fields.querySelector(".handover-note-field");
    const title = form.querySelector("#router-picker-title");
    const titleText = title.textContent;
    const agentName = shared.AGENT_LABEL[shared.shortKind(source.kind)] || "Agent";
    let loaded = null; // { brief, revision, max }
    let loading = null;
    let dirty = false;
    const ctl = {
      step: 1,
      goStep,
      selection,
      canSubmit,
      markStale() { stale.hidden = false; },
    };
    form._handoverPreview = ctl;
    noteField.hidden = true;

    const goal = () => body.querySelector('[name="handover_goal"]');
    const checks = () => [...body.querySelectorAll(".handover-turns input")];
    const kept = () => checks().filter((c) => c.checked).map((c) => Number(c.value));
    const noteValue = () => form.elements.handover_note?.value || "";

    function selection() {
      if (!loaded) return null;
      return { revision: loaded.revision, goal: goal().value, turns: kept() };
    }
    function canSubmit() {
      return ctl.step === 1 || (!!loaded && handoverSelectionUsable(goal().value, kept().length, noteValue()));
    }

    function render() {
      const { brief, max } = loaded;
      const turns = brief.turns || [];
      body.innerHTML = `<label>${shared.esc(tx("handover.previewGoal", "首轮目标"))}<textarea name="handover_goal" rows="3" maxlength="4000"></textarea></label>
        <div class="handover-brief-tools"><span data-turn-count></span>
          <button type="button" class="btn small ghost" data-turn-all></button></div>
        <div class="handover-turns">${turns.length ? turns.map((t, i) => `<label><input type="checkbox" checked value="${i}"><span><b>${shared.esc(t.role === "user" ? tx("chat.you", "你") : agentName)}</b>${shared.esc(t.text)}</span></label>`).join("")
          : `<p class="muted">${shared.esc(tx("handover.previewEmpty", "没有可用的近期对话，可以只填首轮目标或补充说明"))}</p>`}</div>
        <p class="handover-brief-foot" data-chars></p>`;
      goal().value = brief.goal || "";
      body.querySelector("[data-turn-all]").onclick = () => {
        const all = checks().every((c) => c.checked);
        checks().forEach((c) => { c.checked = !all; });
        dirty = true;
        update();
      };
      update();
    }

    function update() {
      if (loaded) {
        const total = checks().length;
        const on = kept().length;
        body.querySelector("[data-turn-count]").textContent = tx("handover.previewTurns", "近期对话 · {on}/{total}", { on, total });
        body.querySelector("[data-turn-all]").textContent = on === total ? tx("handover.previewNone", "全不选") : tx("handover.previewAll", "全选");
        body.querySelector("[data-turn-all]").hidden = !total;
        const chars = estimateHandoverChars(loaded.brief, goal().value, kept(), noteValue());
        body.querySelector("[data-chars]").textContent = tx("handover.previewChars", "约 {chars} 字，上限 {max}", {
          chars: chars.toLocaleString(), max: Number(loaded.max).toLocaleString(),
        });
      }
      onChange();
    }

    async function load() {
      const auth = shared.signOutVersion;
      loaded = null;
      body.innerHTML = `<p class="muted">${shared.esc(tx("handover.previewLoading", "正在整理交接内容…"))}</p>`;
      onChange();
      const run = loading = shared.api("/api/handover/preview", { body: shared.buildHandoverBody(source, {}, "", false) });
      try {
        const res = await run;
        if (run !== loading || auth !== shared.signOutVersion || !form.isConnected) return;
        loading = null;
        loaded = { brief: res.brief || {}, revision: res.revision, max: res.max_chars };
        dirty = false;
        stale.hidden = true;
        render();
      } catch (err) {
        if (run !== loading) return;
        loading = null;
        body.innerHTML = `<p class="form-error"></p><button type="button" class="btn small" data-preview-retry>${shared.esc(tx("handover.previewRetry", "重新读取"))}</button>`;
        body.querySelector(".form-error").textContent = err.message;
        body.querySelector("[data-preview-retry]").onclick = load;
        onChange();
      }
    }

    function goStep(n) {
      ctl.step = n;
      const two = n === 2;
      for (const el of fields.children) {
        if (el.matches(".handover-step-sum, .handover-brief, .handover-note-field") || el.type === "hidden") continue;
        el.hidden = two;
      }
      sum.hidden = box.hidden = noteField.hidden = !two;
      form.querySelector("#router-picker-note").hidden = two;
      const cancel = footCancel(form);
      if (two) {
        dialog.dataset.handoverStep = "2";
        const target = form.elements.router_kind?.selectedOptions?.[0]?.textContent?.trim() || "";
        sum.textContent = tx("handover.previewSum", "{from} → {to}，新 Agent 只收到下面保留的内容", { from: agentName, to: target });
        title.textContent = tx("handover.previewTitle", "确认交接内容");
        cancel.setAttribute("data-handover-back", "");
        cancel.textContent = tx("handover.back", "上一步");
        if (!loaded && !loading) void load();
      } else {
        dialog.removeAttribute("data-handover-step");
        title.textContent = titleText;
        cancel.removeAttribute("data-handover-back");
        cancel.textContent = tx("common.cancel", "取消");
      }
      onChange();
    }

    box.addEventListener("input", () => { dirty = true; update(); });
    box.addEventListener("change", () => { dirty = true; update(); });
    noteField.addEventListener("input", update);
    stale.querySelector("[data-preview-refresh]").onclick = async () => {
      // Refreshing re-reads the session and drops the edits; ask first.
      if (dirty && !(await shared.ask({
        title: tx("handover.refreshTitle", "刷新交接预览？"),
        text: tx("handover.refreshText", "会按最新会话重新整理，你改过的目标和勾选会被覆盖。"),
        ok: tx("handover.previewRefresh", "刷新预览"),
      }))) return;
      form.querySelector("#router-picker-error").hidden = true;
      await load();
    };
    return ctl;
  }
});

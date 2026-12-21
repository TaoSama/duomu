/* Duomu Web shell — mounts Phase 2 dialogs and main chat search/composer synchronously before i18n applyDOM. */
(() => {
  "use strict";
  if (typeof document === "undefined") return;
  document.body.insertAdjacentHTML("beforeend", `<dialog class="sheet" id="shortcuts-dialog" aria-labelledby="shortcuts-title">
    <form method="dialog">
      <header class="sheet-head">
        <h3 id="shortcuts-title" data-i18n="settings.shortcuts">快捷键</h3>
        <button class="icon-btn" data-i18n-title="common.close" data-i18n-aria="common.close" title="关闭" aria-label="关闭" autofocus><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 6l12 12M18 6 6 18"/></svg></button>
      </header>
      <div class="sheet-body"></div>
    </form>
  </dialog>`);
  const taskWrap = document.querySelector("#v-duomu .task-wrap");
  const duomuHead = document.querySelector("#v-duomu > header.d-head");
  const duomuView = document.getElementById("v-duomu");
  const wbSw = document.getElementById("wb-switcher");
  const wbEdit = document.getElementById("wb-edit");
  const ghSet = document.getElementById("github-settings");
  if (taskWrap) taskWrap.insertAdjacentHTML("beforeend", `          <dialog class="sheet ask" id="task-reminder" aria-labelledby="task-reminder-title">
            <form>
              <header class="sheet-head"><h3 id="task-reminder-title" data-i18n="collie.taskReminderTitle">改提醒时间</h3></header>
              <div class="sheet-body">
                <div class="field">
                  <label for="task-reminder-at" id="task-reminder-zone"></label>
                  <input id="task-reminder-at" type="datetime-local" required>
                </div>
                <p class="form-error" id="task-reminder-error" role="alert" hidden></p>
              </div>
              <footer class="sheet-foot">
                <button type="submit" class="btn primary" id="task-reminder-save" data-i18n="common.save">保存</button>
                <button type="button" class="btn" data-task-remind-cancel data-i18n="common.cancel">取消</button>
              </footer>
            </form>
          </dialog>`);
  if (duomuHead) duomuHead.insertAdjacentHTML("afterend", `      <search class="super-search" id="super-search" hidden>
        <div class="ss-bar">
          <div class="ss-field input-group">
            <label class="ss-ico" for="super-search-input">
              <svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="11" cy="11" r="6.5"/><path d="M16 16l4.2 4.2"/></svg>
              <span class="visually-hidden" data-i18n="collie.searchSr">搜索和 Duomu 的对话或 Worker 任务</span>
            </label>
            <input id="super-search-input" name="q" type="search" data-i18n-placeholder="collie.searchPlaceholder" placeholder="搜索对话、书签或任务（is:bookmark 只看书签）" autocomplete="off" autocorrect="off" autocapitalize="none" spellcheck="false" enterkeyhint="search" role="combobox" aria-autocomplete="list" aria-expanded="false" aria-controls="super-search-list">
            <span class="ss-meta" id="super-search-meta" hidden></span>
            <button type="button" class="ss-clear" id="super-search-clear" data-i18n-title="common.clearInput" data-i18n-aria="common.clearInput" title="清空输入" aria-label="清空输入" hidden>
              <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M8 8l8 8M16 8l-8 8"/></svg>
            </button>
          </div>
          <button type="button" class="icon-btn ss-close" id="super-search-close" data-i18n-title="collie.searchClose" data-i18n-aria="collie.searchCloseAria" title="关闭搜索 (Esc)" aria-label="关闭搜索">
            <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>
          </button>
        </div>
        <div class="ss-panel" id="super-search-panel" hidden>
          <div class="ss-head" id="super-search-head" hidden></div>
          <div class="ss-list" id="super-search-list" role="listbox" data-i18n-aria="collie.searchResults" aria-label="搜索结果"></div>
        </div>
      </search>`);
  if (duomuView) duomuView.insertAdjacentHTML("beforeend", `      <form class="composer" id="super-composer">
        <button type="button" class="super-jump" id="super-jump" data-i18n-title="collie.jumpLatest" data-i18n-aria="collie.jumpLatest" title="跳到最新消息" aria-label="跳到最新消息" hidden><span id="super-unread-count" aria-hidden="true" hidden></span><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 6.5v11M7.25 12.75L12 17.5l4.75-4.75"/></svg><span id="super-jump-label" aria-hidden="true" hidden></span></button>
        <div class="pending-wrap notify-stash-wrap" id="notify-stash-wrap" hidden>
          <div class="pending-list" id="notify-stash-list" hidden></div>
          <div class="pending-bar" id="notify-stash-bar"></div>
        </div>
        <div class="pending-wrap" id="pending-wrap" hidden>
          <div class="pending-list" id="pending-list" hidden></div>
          <div class="pending-bar" id="pending-bar"></div>
        </div>
        <div class="receipt-banner" id="receipt-banner" hidden></div>
        <div class="cbox">
          <div class="topic-draft" id="super-topic-draft" hidden></div>
          <div class="re-draft" id="re-draft" hidden><span class="re-who">Duomu</span><span class="re-topic" id="re-draft-topic" hidden></span><span class="re-t"></span><button type="button" data-i18n-title="common.cancelQuote" data-i18n-aria="common.cancelQuote" title="取消引用" aria-label="取消引用">×</button></div>
          <div class="opt-link-bar" id="opt-link-bar" hidden>
            <button type="button" class="opt-link-target" id="opt-link-target" data-i18n-title="chat.optLinkJumpTitle" title="定位到正在回复的选项卡片">
              <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 20h4L19 9a2.8 2.8 0 0 0-4-4L4 16z"/><path d="M13.5 6.5l4 4"/></svg>
              <span class="opt-link-label" data-i18n="chat.optLinkLabel">回复选项</span>
              <span class="opt-link-text" id="opt-link-text"></span>
            </button>
            <button type="button" class="opt-link-close" id="opt-link-close" data-i18n-title="common.collapse" data-i18n-aria="common.collapse" title="收起" aria-label="收起">
              <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>
            </button>
          </div>
          <div class="files" hidden></div>
          <div class="composer-editor">
            <div class="composer-link-preview" aria-hidden="true" hidden></div>
            <textarea id="super-input" rows="1" data-i18n-placeholder="collie.composerPlaceholder" placeholder="告诉 Duomu 你要做什么…"></textarea>
          </div>
          <div class="cbar">
            <button type="button" class="icon-btn attach" data-i18n-title="common.attach" data-i18n-aria="common.attach" title="添加图片或文件" aria-haspopup="menu" aria-expanded="false"><svg viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg></button>
            <div class="chips">
            <button type="button" class="pick chip" id="t-router" data-router-picker="switch" data-i18n-title="collie.switchMain" data-i18n-aria="collie.switchMain" title="切换 Duomu 的 Agent" aria-label="切换 Duomu 的 Agent"><span class="pv"><span class="pt">Duomu</span></span><svg class="pc" viewBox="0 0 24 24"><path d="M7 10l5 5 5-5"/></svg></button>
            <span class="cbar-label" data-i18n="collie.dispatch" data-i18n-title="collie.dispatchTitle" title="Duomu 把这条消息里的活派给谁：哪台电脑、哪个 agent、什么模型。Duomu 自己用的模型显示在页面顶部">派活</span>
            <select id="t-machine" data-pick="chip" data-i18n-pick-title="collie.pickMachine" data-i18n-title="collie.pickMachine" data-title="这次在哪台电脑上做" title="这次在哪台电脑上做"></select>
            <select id="t-kind" data-pick="chip" data-drill data-i18n-pick-title="collie.pickKind" data-i18n-title="collie.pickKind" data-title="这次派哪个 agent、用什么模型" title="这次派哪个 agent、用什么模型"></select>
            <select id="t-effort" data-pick="chip" data-icon="gauge" data-i18n-pick-title="collie.pickEffort" data-i18n-title="collie.pickEffort" data-title="思考强度" title="思考强度"></select>
            </div>
            <span class="spacer"></span>
            <button class="send has-circle" type="submit" data-i18n-title="common.send" data-i18n-aria="common.send" title="发送" aria-label="发送"><span class="send-circle" aria-hidden="true"><svg viewBox="0 0 24 24"><path d="M12 19V5M5 12l7-7 7 7"/></svg></span></button>
          </div>
        </div>
        <input type="file" multiple hidden>
      </form>`);
  if (wbSw) wbSw.insertAdjacentHTML("beforebegin", `<dialog class="sheet clear-pending-sheet" id="clear-pending-sheet" aria-labelledby="clear-pending-title">
    <div class="sheet-handle" aria-hidden="true"></div>
    <header class="sheet-head">
      <h3 id="clear-pending-title" data-i18n="chat.clearSheetTitle">清除待确认与待回复</h3>
      <button type="button" class="icon-btn" id="clear-pending-close" data-i18n-aria="common.close" data-i18n-title="common.close" aria-label="关闭" title="关闭"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg></button>
    </header>
    <div class="sheet-body" id="clear-pending-body"></div>
    <div class="sheet-safety" id="clear-pending-safety">
      <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 3l7 3v5c0 4.6-3 8.4-7 10-4-1.6-7-5.4-7-10V6l7-3z"/><path d="M9 12.2l2 2 4-4.2"/></svg>
      <span data-i18n="chat.clearSafetyBanner">本操作仅清理待办与未读提醒，不会自动批准任何权限审批，也不会替你发送任何外部消息。</span>
    </div>
    <footer class="sheet-foot">
      <button type="button" class="btn" id="clear-pending-cancel" data-i18n="common.cancel">取消</button>
      <button type="button" class="btn primary" id="clear-pending-confirm"></button>
    </footer>
  </dialog>`);
  if (wbSw) wbSw.insertAdjacentHTML("beforebegin", `<dialog class="sheet receipt-dialog" id="receipt-dialog" aria-labelledby="receipt-title">
  <form method="dialog">
    <div class="sheet-head"><h3 id="receipt-title"></h3><button type="submit" class="icon-btn" data-i18n-aria="common.close" aria-label="关闭">×</button></div>
    <div class="sheet-body"></div>
    <div class="sheet-foot"></div>
  </form>
</dialog>

<dialog class="sheet ask" id="ask" aria-labelledby="ask-title">
  <form method="dialog" id="ask-form">
    <header class="sheet-head">
      <h3 id="ask-title"></h3>
    </header>
    <div class="sheet-body">
      <p class="ask-text" id="ask-text"></p>
      <div id="archive-delete-details" hidden></div>
      <p id="archive-delete-status" class="archive-delete-announcement" role="status"></p>
      <div class="field" id="ask-field"><input id="ask-input" autocomplete="off" autocorrect="off" autocapitalize="off" spellcheck="false"></div>
    </div>
    <footer class="sheet-foot">
      <button class="btn primary" id="ask-ok" value="ok" data-i18n="common.ok">确定</button>
      <button type="button" class="btn" data-ask-cancel data-i18n="common.cancel">取消</button>
    </footer>
  </form>
</dialog>`);
  if (wbEdit) wbEdit.insertAdjacentHTML("afterend", `<!-- ───────────── launcher ───────────── -->
<dialog class="sheet" id="router-picker" aria-labelledby="router-picker-title">
  <form method="dialog" id="router-picker-form">
    <header class="sheet-head">
      <h3 id="router-picker-title"></h3>
      <button class="icon-btn" value="cancel" formnovalidate data-i18n-title="common.close" data-i18n-aria="common.close" title="关闭"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg></button>
    </header>
    <div class="sheet-body">
      <p class="sheet-note muted" id="router-picker-note"></p>
      <div class="set-grid" id="router-picker-fields"></div>
      <p class="form-error" id="router-picker-error" role="alert" hidden></p>
    </div>
    <footer class="sheet-foot">
      <button class="btn" value="cancel" formnovalidate data-i18n="common.cancel">取消</button>
      <button class="btn primary" value="launch" id="router-picker-go"></button>
    </footer>
  </form>
</dialog>

<dialog class="sheet" id="launch">
  <form method="dialog" id="launch-form">
    <header class="sheet-head">
      <h3 id="launch-title" data-i18n="launch.title">新建</h3>
      <button class="icon-btn" value="cancel" formnovalidate data-i18n-title="common.close" data-i18n-aria="common.close" title="关闭"><svg viewBox="0 0 24 24"><path d="M6 6l12 12M18 6L6 18"/></svg></button>
    </header>
    <div class="sheet-body">
      <p class="sheet-note muted" id="launch-note" data-i18n="launch.note">想让 Duomu 拆解并派活？直接在「和 Duomu 对话」里说就行。这里是手动启动一个独立的 agent，或开一个终端。</p>
      <div class="field">
        <label data-i18n="launch.type">类型</label>
        <div class="kinds" id="kinds">
          <label class="kind-card"><input type="radio" name="kind" value="claude" checked>
            <svg viewBox="0 0 24 24"><path fill="#D97757" stroke="none" d="m4.7144 15.9555 4.7174-2.6471.079-.2307-.079-.1275h-.2307l-.7893-.0486-2.6956-.0729-2.3375-.0971-2.2646-.1214-.5707-.1215-.5343-.7042.0546-.3522.4797-.3218.686.0608 1.5179.1032 2.2767.1578 1.6514.0972 2.4468.255h.3886l.0546-.1579-.1336-.0971-.1032-.0972L6.973 9.8356l-2.55-1.6879-1.3356-.9714-.7225-.4918-.3643-.4614-.1578-1.0078.6557-.7225.8803.0607.2246.0607.8925.686 1.9064 1.4754 2.4893 1.8336.3643.3035.1457-.1032.0182-.0728-.164-.2733-1.3539-2.4467-1.445-2.4893-.6435-1.032-.17-.6194c-.0607-.255-.1032-.4674-.1032-.7285L6.287.1335 6.6997 0l.9957.1336.419.3642.6192 1.4147 1.0018 2.2282 1.5543 3.0296.4553.8985.2429.8318.091.255h.1579v-.1457l.1275-1.706.2368-2.0947.2307-2.6957.0789-.7589.3764-.9107.7468-.4918.5828.2793.4797.686-.0668.4433-.2853 1.8517-.5586 2.9021-.3643 1.9429h.2125l.2429-.2429.9835-1.3053 1.6514-2.0643.7286-.8196.85-.9046.5464-.4311h1.0321l.759 1.1293-.34 1.1657-1.0625 1.3478-.8804 1.1414-1.2628 1.7-.7893 1.36.0729.1093.1882-.0183 2.8535-.607 1.5421-.2794 1.8396-.3157.8318.3886.091.3946-.3278.8075-1.967.4857-2.3072.4614-3.4364.8136-.0425.0304.0486.0607 1.5482.1457.6618.0364h1.621l3.0175.2247.7892.522.4736.6376-.079.4857-1.2142.6193-1.6393-.3886-3.825-.9107-1.3113-.3279h-.1822v.1093l1.0929 1.0686 2.0035 1.8092 2.5075 2.3314.1275.5768-.3218.4554-.34-.0486-2.2039-1.6575-.85-.7468-1.9246-1.621h-.1275v.17l.4432.6496 2.3436 3.5214.1214 1.0807-.17.3521-.6071.2125-.6679-.1214-1.3721-1.9246L14.38 17.959l-1.1414-1.9428-.1397.079-.674 7.2552-.3156.3703-.7286.2793-.6071-.4614-.3218-.7468.3218-1.4753.3886-1.9246.3157-1.53.2853-1.9004.17-.6314-.0121-.0425-.1397.0182-1.4328 1.9672-2.1796 2.9446-1.7243 1.8456-.4128.164-.7164-.3704.0667-.6618.4008-.5889 2.386-3.0357 1.4389-1.882.929-1.0868-.0062-.1579h-.0546l-6.3385 4.1164-1.1293.1457-.4857-.4554.0608-.7467.2307-.2429 1.9064-1.3114Z"/></svg><b>Claude</b><small>claude</small></label>
          <label class="kind-card"><input type="radio" name="kind" value="codex">
            <svg viewBox="179 179 358 358"><path fill="currentColor" stroke="none" d="M508.749 317.399C516.777 287.314 508.991 253.884 485.389 230.282C461.788 206.681 428.36 198.895 398.273 206.923C376.231 184.928 343.39 174.956 311.148 183.596C278.906 192.234 255.45 217.292 247.36 247.361C217.291 255.451 192.233 278.91 183.595 311.149C174.957 343.391 184.927 376.232 206.924 398.274C198.896 428.359 206.683 461.789 230.284 485.391C253.885 508.992 287.313 516.779 317.401 508.75C339.442 530.745 372.286 540.717 404.525 532.079C436.767 523.441 460.223 498.384 468.313 468.315C498.383 460.224 523.44 436.766 532.078 404.526C540.716 372.285 530.747 339.443 508.749 317.402V317.399ZM470.899 244.776C486.892 260.77 493.488 282.601 490.687 303.412L415.577 260.046C412.411 258.218 408.509 258.218 405.345 260.046L317.401 310.82V277.526C317.401 275.191 318.652 273.005 320.676 271.837L387.644 233.174C414.178 218.353 448.346 222.223 470.901 244.776H470.899ZM357.837 311.144L398.275 334.491V381.185L357.837 404.532L317.398 381.185V334.491L357.837 311.144ZM264.776 269.693C265.207 239.305 285.644 211.649 316.453 203.393C338.3 197.54 360.505 202.744 377.127 215.573L302.014 258.937C298.848 260.764 296.898 264.144 296.898 267.798V369.346L268.065 352.699C266.043 351.531 264.776 349.353 264.776 347.017V269.691V269.693ZM203.391 316.454C209.244 294.608 224.854 277.978 244.276 269.999V356.73C244.276 360.384 246.226 363.763 249.392 365.591L337.337 416.365L308.503 433.013C306.481 434.181 303.961 434.188 301.939 433.02L234.971 394.357C208.868 378.789 195.138 347.261 203.391 316.454ZM244.775 470.9C228.781 454.906 222.186 433.075 224.986 412.264L300.096 455.63C303.263 457.457 307.164 457.457 310.328 455.63L398.273 404.856V438.149C398.273 440.485 397.022 442.671 394.997 443.839L328.029 482.502C301.495 497.322 267.327 493.452 244.772 470.9H244.775ZM450.897 445.982C450.466 476.371 430.029 504.027 399.22 512.283C377.373 518.136 355.168 512.932 338.547 500.102L413.659 456.738C416.826 454.911 418.775 451.532 418.775 447.877V346.329L447.609 362.977C449.631 364.145 450.897 366.323 450.897 368.659V445.985V445.982ZM512.282 399.221C506.429 421.068 490.819 437.697 471.397 445.676V358.946C471.397 355.292 469.448 351.912 466.281 350.085L378.336 299.311L407.17 282.663C409.192 281.495 411.712 281.487 413.734 282.655L480.702 321.318C506.805 336.887 520.536 368.415 512.282 399.221Z"/></svg><b>Codex</b><small>codex</small></label>
          <label class="kind-card"><input type="radio" name="kind" value="antigravity">
            <svg viewBox="0 0 24 24"><image href="data:image/svg+xml;base64,PHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciIHZpZXdCb3g9IjExLjUgMTMuMiA4OCA4OCIgZmlsbD0ibm9uZSI+PGc+PHBhdGggZD0iTTg5LjY5OTIgOTMuNjk1Qzk0LjM2NTkgOTcuMTk1IDEwMS4zNjYgOTQuODYxNyA5NC45NDkyIDg4LjQ0NUM3NS42OTkyIDY5Ljc3ODMgNzkuNzgyNSAxOC40NDUgNTUuODY1OSAxOC40NDVDMzEuOTQ5MiAxOC40NDUgMzYuMDMyNSA2OS43NzgzIDE2Ljc4MjUgODguNDQ1QzkuNzgyNTEgOTUuNDQ1IDE3LjM2NTggOTcuMTk1IDIyLjAzMjUgOTMuNjk1QzQwLjExNTkgODEuNDQ1IDM4Ljk0OTIgNTkuODYxNyA1NS44NjU5IDU5Ljg2MTdDNzIuNzgyNSA1OS44NjE3IDcxLjYxNTkgODEuNDQ1IDg5LjY5OTIgOTMuNjk1WiIgZmlsbD0iIzMxODZGRiIvPjxtYXNrIGlkPSJhZ19mYXZfbSIgc3R5bGU9Im1hc2stdHlwZTphbHBoYSIgbWFza1VuaXRzPSJ1c2VyU3BhY2VPblVzZSIgeD0iMTMiIHk9IjE4IiB3aWR0aD0iODUiIGhlaWdodD0iNzgiPjxwYXRoIGQ9Ik04OS42OTkyIDkzLjY5NUM5NC4zNjU5IDk3LjE5NSAxMDEuMzY2IDk0Ljg2MTcgOTQuOTQ5MiA4OC40NDVDNzUuNjk5MiA2OS43NzgzIDc5Ljc4MjUgMTguNDQ1IDU1Ljg2NTkgMTguNDQ1QzMxLjk0OTIgMTguNDQ1IDM2LjAzMjUgNjkuNzc4MyAxNi43ODI1IDg4LjQ0NUM5Ljc4MjUxIDk1LjQ0NSAxNy4zNjU4IDk3LjE5NSAyMi4wMzI1IDkzLjY5NUM0MC4xMTU5IDgxLjQ0NSAzOC45NDkyIDU5Ljg2MTcgNTUuODY1OSA1OS44NjE3QzcyLjc4MjUgNTkuODYxNyA3MS42MTU5IDgxLjQ0NSA4OS42OTkyIDkzLjY5NVoiIGZpbGw9ImJsYWNrIi8+PC9tYXNrPjxnIG1hc2s9InVybCgjYWdfZmF2X20pIj48ZyBmaWx0ZXI9InVybCgjYWdfZmF2X2YwKSI+PGVsbGlwc2UgY3g9IjIyLjc4NzMiIGN5PSIyNi44MDk4IiByeD0iMjIuNzg3MyIgcnk9IjI2LjgwOTgiIHRyYW5zZm9ybT0ibWF0cml4KC0wLjExMjc4NCAwLjk5MzYyIC0wLjk5MzYyIC0wLjExMjc4MSA2Ni4yNDczIC0xNS41MzQ0KSIgZmlsbD0iI0ZGRTQzMiIvPjwvZz48ZyBmaWx0ZXI9InVybCgjYWdfZmF2X2YxKSI+PGVsbGlwc2UgY3g9Ijk2LjQ5MSIgY3k9IjM1LjEyMzEiIHJ4PSIyOS41MDA3IiByeT0iMzAuMTQ5MiIgdHJhbnNmb3JtPSJyb3RhdGUoNzYuOTI0MyA5Ni40OTEgMzUuMTIzMSkiIGZpbGw9IiNGQzQxM0QiLz48L2c+PGcgZmlsdGVyPSJ1cmwoI2FnX2Zhdl9mMikiPjxlbGxpcHNlIGN4PSI5LjAyOTg4IiBjeT0iNDEuNjY0NyIgcng9IjMwLjgzMiIgcnk9IjM5Ljk0MTciIHRyYW5zZm9ybT0icm90YXRlKDc0LjEyNTcgOS4wMjk4OCA0MS42NjQ3KSIgZmlsbD0iIzAwQjk1QyIvPjwvZz48ZyBmaWx0ZXI9InVybCgjYWdfZmF2X2YzKSI+PGVsbGlwc2UgY3g9IjExLjIyMTIiIGN5PSI0Mi44OTE1IiByeD0iMzAuMjIiIHJ5PSIzMy4yNjk1IiB0cmFuc2Zvcm09InJvdGF0ZSg0NS42MDY1IDExLjIyMTIgNDIuODkxNSkiIGZpbGw9IiMwMEI5NUMiLz48L2c+PGcgZmlsdGVyPSJ1cmwoI2FnX2Zhdl9mNCkiPjxlbGxpcHNlIGN4PSI3NS43NTQ2IiBjeT0iMTA0LjgyMiIgcng9IjI5LjAxNzciIHJ5PSIyNy45NDMiIHRyYW5zZm9ybT0icm90YXRlKDc2LjkyNDMgNzUuNzU0NiAxMDQuODIyKSIgZmlsbD0iIzMxODZGRiIvPjwvZz48ZyBmaWx0ZXI9InVybCgjYWdfZmF2X2Y1KSI+PGVsbGlwc2UgY3g9IjMzLjU2NjEiIGN5PSIzNS40MDQzIiByeD0iMzMuNTY2MSIgcnk9IjM1LjQwNDMiIHRyYW5zZm9ybT0ibWF0cml4KC0wLjQwOTUzOSAwLjkxMjI5MyAtMC45MTIyOTQgLTAuNDA5NTM3IDEwMS4yNSAtMTUuMTY3NCkiIGZpbGw9IiNGQkJDMDQiLz48L2c+PGcgZmlsdGVyPSJ1cmwoI2FnX2Zhdl9mNikiPjxwYXRoIGQ9Ik0yLjU2ODAyIDE0OS42OTVDLTE1LjgxMTYgMTQyLjQ4IDE1LjU5ODcgODMuMTE2MyAyMy40MDkzIDYzLjIyMDNDMzEuMjIgNDMuMzI0NCA1Mi40NTE0IDMzLjA0NDcgNzAuODMxIDQwLjI2Qzg5LjIxMDcgNDcuNDc1MyAxMTAuOTk2IDg3LjIxNjIgMTAzLjE4NSAxMDcuMTEyQzk1LjM3NDIgMTI3LjAwOCAyMC45NDc3IDE1Ni45MSAyLjU2ODAyIDE0OS42OTVaIiBmaWxsPSIjMzE4NkZGIi8+PC9nPjxnIGZpbHRlcj0idXJsKCNhZ19mYXZfZjcpIj48cGF0aCBkPSJNMTEzLjkzNCA3NS44MDc5QzEwOS4wMTMgODEuNTUwOSA5Ni4xNzI0IDc4LjYyMjQgODUuMjUzIDY5LjI2NjdDNzQuMzMzNSA1OS45MTEgNjkuNDcwNCA0Ny42NzExIDc0LjM5MSA0MS45MjhDNzkuMzExNiAzNi4xODUgOTIuMTUyNSAzOS4xMTM2IDEwMy4wNzIgNDguNDY5MkMxMTMuOTkxIDU3LjgyNDkgMTE4Ljg1NSA3MC4wNjQ4IDExMy45MzQgNzUuODA3OVoiIGZpbGw9IiM3NDlCRkYiLz48L2c+PGcgZmlsdGVyPSJ1cmwoI2FnX2Zhdl9mOCkiPjxlbGxpcHNlIGN4PSI5Mi42MTEiIGN5PSIyMy43OTYyIiByeD0iNDQuMjQxMSIgcnk9IjI3LjUwMTYiIHRyYW5zZm9ybT0icm90YXRlKDM0LjA3NjMgOTIuNjExIDIzLjc5NjIpIiBmaWxsPSIjRkM0MTNEIi8+PC9nPjxnIGZpbHRlcj0idXJsKCNhZ19mYXZfZjkpIj48ZWxsaXBzZSBjeD0iMjMuNDk0OSIgY3k9IjI5LjU4ODciIHJ4PSIyMy43MDcxIiByeT0iMTMuNzg2OSIgdHJhbnNmb3JtPSJyb3RhdGUoMTEyLjUxNiAyMy40OTQ5IDI5LjU4ODcpIiBmaWxsPSIjRkZFRTQ4Ii8+PC9nPjwvZz48L2c+PGRlZnM+PGZpbHRlciBpZD0iYWdfZmF2X2YwIiB4PSIyLjQ5MzQ4IiB5PSItMjYuNTQyMyIgd2lkdGg9IjY5LjA4OTkiIGhlaWdodD0iNjEuMjUyNSIgZmlsdGVyVW5pdHM9InVzZXJTcGFjZU9uVXNlIiBjb2xvci1pbnRlcnBvbGF0aW9uLWZpbHRlcnM9InNSR0IiPjxmZUdhdXNzaWFuQmx1ciBzdGREZXZpYXRpb249IjMuODkwMzQiLz48L2ZpbHRlcj48ZmlsdGVyIGlkPSJhZ19mYXZfZjEiIHg9IjI4Ljc1MjQiIHk9Ii0zMi4wMzMzIiB3aWR0aD0iMTM1LjQ3NyIgaGVpZ2h0PSIxMzQuMzEzIiBmaWx0ZXJVbml0cz0idXNlclNwYWNlT25Vc2UiIGNvbG9yLWludGVycG9sYXRpb24tZmlsdGVycz0ic1JHQiI+PGZlR2F1c3NpYW5CbHVyIHN0ZERldmlhdGlvbj0iMTguODA3OCIvPjwvZmlsdGVyPjxmaWx0ZXIgaWQ9ImFnX2Zhdl9mMiIgeD0iLTYyLjI4ODQiIHk9Ii0yMS45MjUzIiB3aWR0aD0iMTQyLjYzNyIgaGVpZ2h0PSIxMjcuMTgiIGZpbHRlclVuaXRzPSJ1c2VyU3BhY2VPblVzZSIgY29sb3ItaW50ZXJwb2xhdGlvbi1maWx0ZXJzPSJzUkdCIj48ZmVHYXVzc2lhbkJsdXIgc3RkRGV2aWF0aW9uPSIxNS45ODg0Ii8+PC9maWx0ZXI+PGZpbHRlciBpZD0iYWdfZmF2X2YzIiB4PSItNTIuNTY5NyIgeT0iLTIwLjgzNDYiIHdpZHRoPSIxMjcuNTgyIiBoZWlnaHQ9IjEyNy40NTIiIGZpbHRlclVuaXRzPSJ1c2VyU3BhY2VPblVzZSIgY29sb3ItaW50ZXJwb2xhdGlvbi1maWx0ZXJzPSJzUkdCIj48ZmVHYXVzc2lhbkJsdXIgc3RkRGV2aWF0aW9uPSIxNS45ODg0Ii8+PC9maWx0ZXI+PGZpbHRlciBpZD0iYWdfZmF2X2Y0IiB4PSIxNy4zNjE5IiB5PSI0NS40NjQ2IiB3aWR0aD0iMTE2Ljc4NiIgaGVpZ2h0PSIxMTguNzE1IiBmaWx0ZXJVbml0cz0idXNlclNwYWNlT25Vc2UiIGNvbG9yLWludGVycG9sYXRpb24tZmlsdGVycz0ic1JHQiI+PGZlR2F1c3NpYW5CbHVyIHN0ZERldmlhdGlvbj0iMTUuMTkzNyIvPjwvZmlsdGVyPjxmaWx0ZXIgaWQ9ImFnX2Zhdl9mNSIgeD0iLTcuNDQ3NjUiIHk9Ii02MC40NzM3IiB3aWR0aD0iMTI1LjMwMyIgaGVpZ2h0PSIxMjIuODU4IiBmaWx0ZXJVbml0cz0idXNlclNwYWNlT25Vc2UiIGNvbG9yLWludGVycG9sYXRpb24tZmlsdGVycz0ic1JHQiI+PGZlR2F1c3NpYW5CbHVyIHN0ZERldmlhdGlvbj0iMTMuNzY5OCIvPjwvZmlsdGVyPjxmaWx0ZXIgaWQ9ImFnX2Zhdl9mNiIgeD0iLTI3LjcwODYiIHk9IjEzLjM1OTciIHdpZHRoPSIxNTcuMTE5IiBoZWlnaHQ9IjE2Mi4wMjkiIGZpbHRlclVuaXRzPSJ1c2VyU3BhY2VPblVzZSIgY29sb3ItaW50ZXJwb2xhdGlvbi1maWx0ZXJzPSJzUkdCIj48ZmVHYXVzc2lhbkJsdXIgc3RkRGV2aWF0aW9uPSIxMi4yOTciLz48L2ZpbHRlcj48ZmlsdGVyIGlkPSJhZ19mYXZfZjciIHg9IjUwLjQ2MzgiIHk9IjE2Ljk4MSIgd2lkdGg9Ijg3LjM5NzMiIGhlaWdodD0iODMuNzczOCIgZmlsdGVyVW5pdHM9InVzZXJTcGFjZU9uVXNlIiBjb2xvci1pbnRlcnBvbGF0aW9uLWZpbHRlcnM9InNSR0IiPjxmZUdhdXNzaWFuQmx1ciBzdGREZXZpYXRpb249IjExLjAwMzYiLz48L2ZpbHRlcj48ZmlsdGVyIGlkPSJhZ19mYXZfZjgiIHg9IjM0LjI2MDQiIHk9Ii0yOC40NTciIHdpZHRoPSIxMTYuNzAxIiBoZWlnaHQ9IjEwNC41MDYiIGZpbHRlclVuaXRzPSJ1c2VyU3BhY2VPblVzZSIgY29sb3ItaW50ZXJwb2xhdGlvbi1maWx0ZXJzPSJzUkdCIj48ZmVHYXVzc2lhbkJsdXIgc3RkRGV2aWF0aW9uPSI5LjI5Mzg1Ii8+PC9maWx0ZXI+PGZpbHRlciBpZD0iYWdfZmF2X2Y5IiB4PSItMTUuMTUyMiIgeT0iLTE1Ljk0OTMiIHdpZHRoPSI3Ny4yOTQxIiBoZWlnaHQ9IjkxLjA3NiIgZmlsdGVyVW5pdHM9InVzZXJTcGFjZU9uVXNlIiBjb2xvci1pbnRlcnBvbGF0aW9uLWZpbHRlcnM9InNSR0IiPjxmZUdhdXNzaWFuQmx1ciBzdGREZXZpYXRpb249IjExLjUwMjciLz48L2ZpbHRlcj48L2RlZnM+PC9zdmc+" width="24" height="24"/></svg><b>Antigravity</b><small>agy</small></label>
          <label class="kind-card"><input type="radio" name="kind" value="shell">
            <svg viewBox="0 0 32 32"><rect x="4" y="6" width="24" height="20" rx="3"/><path d="M9 13l4 3-4 3M15 20h7"/></svg><b data-i18n="launch.shell">终端</b><small>shell</small></label>
        </div>
      </div>
      <div class="field" id="l-machine-field" hidden>
        <label for="l-machine" data-i18n="launch.machine">在哪台电脑上</label>
        <select id="l-machine" data-pick="compact" data-i18n-pick-title="launch.machine" data-title="在哪台电脑上"></select>
      </div>
      <div class="field agent-only">
        <label for="l-model" data-i18n-lead="launch.model">模型 <span class="muted" data-i18n="common.optional">可选</span></label>
        <div class="model-row"><select id="l-alias" data-pick="compact" data-i18n-pick-title="launch.aliasTitle" data-title="用哪个 alias 启动" hidden></select><select id="l-model"></select><select id="l-effort" data-pick="compact" data-icon="gauge" data-i18n-pick-title="set.effort" data-i18n-title="set.effort" data-title="思考强度" title="思考强度"></select></div>
      </div>
      <div class="field agent-only">
        <label for="l-name" data-i18n-lead="launch.name">名字 <span class="muted" data-i18n="common.optional">可选</span></label>
        <input id="l-name" pattern="[a-z][a-z0-9_\\-]{0,31}" data-i18n-placeholder="launch.namePlaceholder" placeholder="不填就用会话自己的标题" autocomplete="off" autocorrect="off" autocapitalize="off" spellcheck="false">
        <small class="muted" data-i18n="launch.nameHint">想用命令行或让 Duomu 按名字找它时再起，小写字母开头，可含数字、- 和 _</small>
      </div>
      <div class="field">
        <label for="l-cwd" data-i18n="launch.cwd">目录</label>
        <div class="dir">
          <input id="l-cwd" class="mono" value="~" autocomplete="off" autocorrect="off" autocapitalize="off" spellcheck="false">
          <button type="button" class="icon-btn" id="dir-up" data-i18n-title="launch.dirUp" data-i18n-aria="launch.dirUp" title="上一级"><svg viewBox="0 0 24 24"><path d="M12 19V5M6 11l6-6 6 6"/></svg></button>
        </div>
        <div class="recent" id="recent"></div>
        <ul class="dirs" id="dirs"></ul>
      </div>
      <div class="field agent-only">
        <label for="l-prompt" data-i18n-lead="launch.prompt">第一个任务 <span class="muted" data-i18n="common.optionalParens">（可选）</span></label>
        <textarea id="l-prompt" rows="3" data-i18n-placeholder="launch.promptPlaceholder" placeholder="例如：跑一遍测试，修掉失败的用例"></textarea>
      </div>
      <p class="form-error" id="launch-error"></p>
    </div>
    <footer class="sheet-foot">
      <button class="btn" value="cancel" formnovalidate data-i18n="common.cancel">取消</button>
      <button class="btn primary" id="launch-go" value="go" data-i18n="common.start">启动</button>
    </footer>
  </form>
</dialog>

<!-- ───────────── image lightbox ───────────── -->
<dialog class="lightbox" id="lightbox" closedby="any" aria-labelledby="lb-name">
  <header class="lb-bar">
    <div class="lb-info">
      <div class="lb-title-row">
        <h2 class="lb-name" id="lb-name" data-i18n="lb.title">图片预览</h2>
        <span class="lb-count" id="lb-count" hidden></span>
      </div>
      <div class="lb-meta" id="lb-meta"></div>
    </div>
    <div class="lb-actions">
      <button type="button" class="lb-btn" id="lb-edit" data-i18n-aria="common.edit" data-i18n-title="common.edit" aria-label="编辑" title="编辑" hidden disabled>
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 20h4L19 9l-4-4L4 16z"/><path d="M13.5 6.5l4 4"/></svg>
      </button>
      <button type="button" class="lb-btn lb-zoom-btn" id="lb-zoom" data-i18n-aria="lb.zoomIn" data-i18n-title="lb.zoomIn" aria-label="放大查看细节" title="放大查看细节" aria-pressed="false" disabled>
        <svg class="ic-zoom-in" viewBox="0 0 24 24" aria-hidden="true"><circle cx="11" cy="11" r="6.5"/><path d="M16 16l4.2 4.2M11 8.5v5M8.5 11h5"/></svg>
        <svg class="ic-zoom-out" viewBox="0 0 24 24" aria-hidden="true"><circle cx="11" cy="11" r="6.5"/><path d="M16 16l4.2 4.2M8.5 11h5"/></svg>
        <span class="lb-zoom-pct" id="lb-zoom-pct">1x</span>
      </button>
      <a class="lb-btn" id="lb-open" href="#" target="_blank" rel="noopener" data-i18n-aria="lb.openOrig" data-i18n-title="lb.openOrig" aria-label="在新标签页打开原图" title="在新标签页打开原图" aria-disabled="true">
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M14 5h5v5M10 14L19 5M19 14v4a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V7a2 2 0 0 1 2-2h4"/></svg>
      </a>
      <a class="lb-btn" id="lb-dl" href="#" download data-i18n-aria="lb.downloadOrig" data-i18n-title="lb.downloadOrig" aria-label="下载原图" title="下载原图" aria-disabled="true">
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 4v11M7.5 10.5L12 15l4.5-4.5M5 19h14"/></svg>
      </a>
      <button type="button" class="lb-btn lb-close" id="lb-close" autofocus data-i18n-aria="lb.closeAria" data-i18n-title="common.closeEsc" aria-label="关闭大图预览" title="关闭 (Esc)">
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>
      </button>
    </div>
  </header>
  <div class="lb-stage" id="lb-stage">
    <div class="lb-status" id="lb-status" hidden></div>
    <img class="lb-img" id="lb-img" alt="" draggable="false" hidden>
  </div>
  <button type="button" class="lb-nav prev" id="lb-prev" data-i18n-aria="lb.prevAria" data-i18n-title="lb.prevTitle" aria-label="上一张图片" title="上一张 (←)" hidden>
    <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 18l-6-6 6-6"/></svg>
  </button>
  <button type="button" class="lb-nav next" id="lb-next" data-i18n-aria="lb.nextAria" data-i18n-title="lb.nextTitle" aria-label="下一张图片" title="下一张 (→)" hidden>
    <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M9 6l6 6-6 6"/></svg>
  </button>
</dialog>

<!-- ───────────── image editor (an attached picture, from its preview) ───────────── -->
<dialog class="imgedit" id="imgedit" data-i18n-aria="ie.aria" aria-label="编辑图片">
  <header class="ie-bar">
    <button type="button" class="ie-text" data-ie="cancel" data-i18n="common.cancel">取消</button>
    <div class="ie-hist">
      <button type="button" class="lb-btn" data-ie="undo" data-i18n-aria="common.undo" data-i18n-title="ie.undoTitle" aria-label="撤销" title="撤销 (⌘Z)">
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M9 14L4 9l5-5"/><path d="M4 9h10.5a5.5 5.5 0 0 1 0 11H11"/></svg>
      </button>
      <button type="button" class="lb-btn" data-ie="redo" data-i18n-aria="common.redo" data-i18n-title="ie.redoTitle" aria-label="重做" title="重做 (⇧⌘Z)">
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M15 14l5-5-5-5"/><path d="M20 9H9.5a5.5 5.5 0 0 0 0 11H13"/></svg>
      </button>
    </div>
    <button type="button" class="ie-done" data-ie="done" data-i18n="common.done">完成</button>
  </header>
  <div class="ie-stage">
    <canvas></canvas>
    <div class="lb-status loading" data-i18n="ie.loading" hidden>读取图片中…</div>
  </div>
  <footer class="ie-tools">
    <div class="ie-row ie-marks">
      <span class="ie-inks"></span>
      <select data-ie="width" data-pick="compact" data-i18n-pick-title="ie.width" data-i18n-title="ie.width" data-title="粗细" title="粗细"><option value="0" data-i18n="ie.widthThin">细</option><option value="1" data-i18n="ie.widthMed">中</option><option value="2" data-i18n="ie.widthThick">粗</option></select>
    </div>
    <div class="ie-row ie-crop" hidden>
      <button type="button" class="ie-tool" data-ie="rotate">
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 4v5h5"/><path d="M4.6 9A8 8 0 1 1 4 13"/></svg><span data-i18n="ie.rotate">旋转</span>
      </button>
      <select data-ie="shape" data-pick="compact" data-i18n-pick-title="ie.ratio" data-i18n-title="ie.ratio" data-title="比例" title="比例">
        <option value="free" data-i18n="ie.ratioFree">自由</option><option value="original" data-i18n="ie.ratioOrig">原始比例</option><option value="square" data-i18n="ie.ratioSquare">正方形</option>
        <option value="4:3">4:3</option><option value="3:4">3:4</option><option value="16:9">16:9</option><option value="9:16">9:16</option>
      </select>
      <span class="ie-gap"></span>
      <button type="button" class="ie-tool" data-ie="reset"><span data-i18n="common.reset">还原</span></button>
    </div>
    <div class="ie-row">
      <button type="button" class="ie-tool" data-tool="pen">
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 20h4L19 9l-4-4L4 16z"/><path d="M13.5 6.5l4 4"/></svg><span data-i18n="ie.pen">画笔</span>
      </button>
      <button type="button" class="ie-tool" data-tool="box">
        <svg viewBox="0 0 24 24" aria-hidden="true"><rect x="4.5" y="4.5" width="15" height="15" rx="2"/></svg><span data-i18n="ie.box">框选</span>
      </button>
      <button type="button" class="ie-tool" data-tool="crop">
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 2v14a2 2 0 0 0 2 2h14"/><path d="M18 22V8a2 2 0 0 0-2-2H2"/></svg><span data-i18n="ie.crop">裁剪</span>
      </button>
      <span class="ie-gap"></span>
      <button type="button" class="lb-btn ie-round" data-ie="clear" data-i18n-aria="ie.clear" data-i18n-title="ie.clear" aria-label="清除" title="清除">
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 7h16M10 11v6M14 11v6M6 7l1 12a2 2 0 0 0 2 2h6a2 2 0 0 0 2-2l1-12M9 7V4h6v3"/></svg>
      </button>
    </div>
  </footer>
</dialog>

<!-- ───────────── a computer's camera, for 拍照 in the "+" menu ───────────── -->
<dialog class="imgedit cam" id="cam" data-i18n-aria="cam.aria" aria-label="拍照">
  <header class="ie-bar">
    <button type="button" class="ie-text" data-cam="cancel" data-i18n="common.cancel">取消</button>
    <span></span>
    <button type="button" class="ie-done" data-cam="shoot" data-i18n="cam.shoot">拍照</button>
  </header>
  <div class="ie-stage"><video autoplay playsinline muted></video></div>
</dialog>

<dialog class="sheet share-sheet" id="share-sheet" aria-labelledby="share-title">
  <div class="sh-grab" aria-hidden="true"></div>
  <header class="sheet-head sh-head">
    <h3 id="share-title" data-i18n="share.title">放进会话草稿</h3>
    <button type="button" class="icon-btn sh-x" data-share="cancel" data-i18n-aria="share.cancel" data-i18n-title="share.cancel" aria-label="取消分享" title="取消分享" autofocus>
      <svg viewBox="0 0 24 24"><path d="M6 6l12 12M18 6L6 18"/></svg>
    </button>
  </header>
  <p class="sheet-note sh-note" id="share-note"></p>
  <div class="sh-items" id="share-items"></div>
  <div class="sh-main" id="share-main">
    <label class="sh-search input-group">
      <svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="11" cy="11" r="6.5"/><path d="M16 16l4.5 4.5"/></svg>
      <input class="native-search-clear" id="share-search" type="search" data-i18n-aria="share.searchPlaceholder" data-i18n-placeholder="share.searchPlaceholder" aria-label="搜索会话、项目或电脑" placeholder="搜索会话、项目或电脑" autocomplete="off">
    </label>
    <div class="sh-list" id="share-list" role="group" data-i18n-aria="share.selectSession" aria-label="选择会话"></div>
  </div>
  <div class="sh-gate" id="share-gate" hidden>
    <svg viewBox="0 0 24 24" aria-hidden="true"><rect x="5" y="10.5" width="14" height="9.5" rx="2"/><path d="M8.5 10.5V8a3.5 3.5 0 0 1 7 0v2.5"/></svg>
    <h4 data-i18n="share.gateTitle">先登录 Duomu</h4>
    <p id="share-gate-note"></p>
    <button type="button" class="btn primary" data-share="login" data-i18n="share.login">登录</button>
    <button type="button" class="btn ghost small" data-share="cancel" data-i18n="share.dismiss">不放了</button>
  </div>
  <footer class="sh-foot" id="share-foot">
    <div class="sh-dest" id="share-dest" aria-live="polite"></div>
    <button type="button" class="btn primary sh-go" id="share-go" data-share="go" data-i18n="share.submit" disabled>放进草稿</button>
  </footer>
</dialog>`);
  if (ghSet) ghSet.insertAdjacentHTML("afterend", `<dialog class="sheet task-delivery" id="task-delivery" closedby="any" aria-labelledby="task-delivery-title" aria-describedby="task-delivery-name">
  <header class="sheet-head">
    <h3 id="task-delivery-title" data-i18n="collie.deliveryTitle">交付</h3>
    <button type="button" class="icon-btn" data-delivery-close data-i18n-aria="common.close" aria-label="关闭" autofocus>
      <svg viewBox="0 0 24 24" aria-hidden="true"><path d="m18 6-12 12M6 6l12 12"/></svg>
    </button>
  </header>
  <p class="sheet-note muted" id="task-delivery-name"></p>
  <div class="sheet-body task-delivery-body"></div>
</dialog>
<dialog id="share-card-modal" class="sc-sheet" closedby="any" aria-labelledby="sc-modal-title">
  <header class="sc-head">
    <h2 id="sc-modal-title" data-i18n="shareCard.modalTitle">生成回复分享图</h2>
    <button type="button" class="icon-btn" id="sc-modal-close" autofocus data-i18n-aria="shareCard.modalCloseAria" data-i18n-title="common.closeEsc" aria-label="关闭分享图弹窗" title="关闭 (Esc)">
      <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M6 6l12 12M18 6L6 18"/></svg>
    </button>
  </header>
  <div class="sc-body">
    <aside class="sc-controls" data-i18n-aria="shareCard.modalTitle" aria-label="生成回复分享图">
      <div class="sc-group sc-appearance">
        <div class="sc-appearance-row">
          <span class="sc-label" data-i18n="shareCard.layoutLabel">版式</span>
          <div class="sc-seg cols-2" role="group" data-i18n-aria="shareCard.layoutLabel" aria-label="版式">
            <button type="button" class="sc-seg-btn" data-sc-appearance="layout" value="page" aria-pressed="false" data-i18n="shareCard.layoutPage">宽版印页</button>
            <button type="button" class="sc-seg-btn" data-sc-appearance="layout" value="frame" aria-pressed="false" data-i18n="shareCard.layoutFrame">柔雾画框</button>
          </div>
        </div>
        <div class="sc-appearance-row">
          <span class="sc-label" data-i18n="shareCard.toneLabel">明暗</span>
          <div class="sc-seg" role="group" data-i18n-aria="shareCard.toneLabel" aria-label="明暗">
            <button type="button" class="sc-seg-btn" data-sc-appearance="tone" value="follow" aria-pressed="false" data-i18n="shareCard.toneFollow">跟随界面</button>
            <button type="button" class="sc-seg-btn" data-sc-appearance="tone" value="light" aria-pressed="false" data-i18n="shareCard.toneLight">浅色</button>
            <button type="button" class="sc-seg-btn" data-sc-appearance="tone" value="dark" aria-pressed="false" data-i18n="shareCard.toneDark">深色</button>
          </div>
        </div>
        <div class="sc-appearance-options" id="sc-page-options" hidden>
        <div class="sc-appearance-row">
          <span class="sc-label" data-i18n="shareCard.surfaceLabel">底色</span>
          <div class="sc-seg" role="group" data-i18n-aria="shareCard.surfaceLabel" aria-label="底色">
            <button type="button" class="sc-seg-btn" data-sc-appearance="pageSurface" value="white" aria-pressed="false" data-i18n="shareCard.surfaceWhite">宣纸白</button>
            <button type="button" class="sc-seg-btn" data-sc-appearance="pageSurface" value="cream" aria-pressed="false" data-i18n="shareCard.surfaceCream">暖米</button>
            <button type="button" class="sc-seg-btn" data-sc-appearance="pageSurface" value="charcoal" aria-pressed="false" data-i18n="shareCard.surfaceCharcoal">石墨</button>
          </div>
        </div>
        <div class="sc-appearance-row">
          <span class="sc-label" data-i18n="shareCard.fontLabel">字体</span>
          <div class="sc-seg cols-2" role="group" data-i18n-aria="shareCard.fontLabel" aria-label="字体">
            <button type="button" class="sc-seg-btn" data-sc-appearance="pageFont" value="sans" aria-pressed="false" data-i18n="shareCard.fontSans">无衬线</button>
            <button type="button" class="sc-seg-btn" data-sc-appearance="pageFont" value="serif" aria-pressed="false" data-i18n="shareCard.fontSerif">宋体</button>
          </div>
        </div>
        </div>
        <div class="sc-appearance-options" id="sc-frame-options">
        <div class="sc-appearance-row">
          <span class="sc-label" data-i18n="shareCard.surfaceLabel">底色</span>
          <div class="sc-seg cols-2" role="group" data-i18n-aria="shareCard.surfaceLabel" aria-label="底色">
            <button type="button" class="sc-seg-btn" data-sc-appearance="frameSurface" value="plain" aria-pressed="false" data-i18n="shareCard.surfacePlain">纯净</button>
            <button type="button" class="sc-seg-btn" data-sc-appearance="frameSurface" value="mist" aria-pressed="false" data-i18n="shareCard.surfaceMist">柔雾灰</button>
            <button type="button" class="sc-seg-btn" data-sc-appearance="frameSurface" value="paper" aria-pressed="false" data-i18n="shareCard.surfacePaper">暖宣纸</button>
            <button type="button" class="sc-seg-btn" data-sc-appearance="frameSurface" value="aurora" aria-pressed="false" data-i18n="shareCard.surfaceAurora">淡岚光</button>
          </div>
        </div>
        </div>
      </div>
      <div class="sc-group">
        <div class="sc-label"><span data-i18n="shareCard.ctxLabel">上下文范围</span></div>
        <div class="sc-seg" id="sc-context-seg" role="group" data-i18n-aria="shareCard.ctxLabel" aria-label="上下文范围">
          <button type="button" class="sc-seg-btn is-active" data-sc-ctx="with-q" aria-pressed="true" data-i18n="shareCard.ctxWithQ">含提问</button>
          <button type="button" class="sc-seg-btn" data-sc-ctx="reply-only" aria-pressed="false" data-i18n="shareCard.ctxReplyOnly">仅回复</button>
          <button type="button" class="sc-seg-btn" data-sc-ctx="multi" aria-pressed="false" data-i18n="shareCard.ctxMulti">连选多条</button>
        </div>
        <div class="sc-multi-box" id="sc-multi-box" hidden>
          <p class="sc-multi-hint" id="sc-multi-hint"></p>
          <div class="sc-multi-list" id="sc-multi-list"></div>
        </div>
        <div class="sc-block-scope" id="sc-block-scope" hidden>
          <div class="sc-block-scope-info">
            <span class="sc-block-scope-kind" id="sc-block-kind"></span>
            <span class="sc-block-scope-title" id="sc-block-title"></span>
          </div>
          <button type="button" class="sc-link-btn" id="sc-to-full-reply" data-i18n="shareCard.switchFull">切回整条</button>
        </div>
        <label class="sc-toggle">
          <span class="sc-toggle-txt">
            <span class="sc-toggle-title" data-i18n="shareCard.optEyebrow">显示话题</span>
          </span>
          <span class="sc-switch">
            <input type="checkbox" id="sc-opt-eyebrow" checked>
            <span class="sc-switch-track"></span>
          </span>
        </label>
      </div>
      <div class="sc-group">
        <div class="sc-label">
          <span data-i18n="shareCard.widthLabel">画布宽度</span>
          <span class="sc-label-val" id="sc-width-val">600 px</span>
        </div>
        <div class="sc-seg cols-4" id="sc-width-seg" role="group" data-i18n-aria="shareCard.widthLabel" aria-label="画布宽度">
          <button type="button" class="sc-seg-btn" data-card-width="420" aria-pressed="false" data-i18n="shareCard.widthPhone">手机</button>
          <button type="button" class="sc-seg-btn is-active" data-card-width="600" aria-pressed="true" data-i18n="shareCard.widthStandard">标准</button>
          <button type="button" class="sc-seg-btn" data-card-width="760" aria-pressed="false" data-i18n="shareCard.widthWide">宽版</button>
          <button type="button" class="sc-seg-btn" data-card-width="920" aria-pressed="false" data-i18n="shareCard.widthUltra">超宽</button>
        </div>
        <div class="sc-slider-row">
          <span class="sc-slider-bound">380</span>
          <input type="range" class="sc-slider" id="sc-width-slider" min="380" max="960" step="20" value="600" data-i18n-aria="shareCard.widthAria" aria-label="精细调节画布宽度">
          <span class="sc-slider-bound">960</span>
        </div>
      </div>
      <div class="sc-group">
        <div class="sc-label"><span data-i18n="shareCard.privacyLabel">隐私保护与删减</span></div>
        <label class="sc-toggle" id="sc-hide-user-row">
          <span class="sc-toggle-txt">
            <span class="sc-toggle-title" data-i18n="shareCard.optHideUser">隐藏提问者与时间</span>
          </span>
          <span class="sc-switch">
            <input type="checkbox" id="sc-opt-hide-user">
            <span class="sc-switch-track"></span>
          </span>
        </label>
        <label class="sc-toggle">
          <span class="sc-toggle-txt">
            <span class="sc-toggle-title" data-i18n="shareCard.optSanitize">自动脱敏路径与敏感词</span>
            <span class="sc-toggle-sub" data-i18n="shareCard.optSanitizeSub">自动遮蔽 Token、密钥、IP、邮箱与私有路径</span>
          </span>
          <span class="sc-switch">
            <input type="checkbox" id="sc-opt-sanitize" checked>
            <span class="sc-switch-track"></span>
          </span>
        </label>
        <div class="sc-redact-bar" hidden>
          <span id="sc-trim-counter"></span>
          <span class="sc-redact-bar-acts">
            <button type="button" class="sc-link-btn" id="sc-trim-reset" disabled data-i18n="shareCard.trimReset">还原全部</button>
          </span>
        </div>
        <div class="sc-redact-bar" hidden>
          <span id="sc-redact-counter"></span>
          <span class="sc-redact-bar-acts">
            <button type="button" class="sc-link-btn" id="sc-redact-reset" disabled data-i18n="shareCard.redactReset">重置</button>
          </span>
        </div>
      </div>
      <div class="sc-group">
        <label class="sc-toggle">
          <span class="sc-toggle-txt">
            <span class="sc-toggle-title" data-i18n="shareCard.optStamp">显示 Duomu 底栏</span>
          </span>
          <span class="sc-switch">
            <input type="checkbox" id="sc-opt-stamp" checked>
            <span class="sc-switch-track"></span>
          </span>
        </label>
      </div>
    </aside>
    <div class="sc-stage">
      <div class="sc-stage-top">
        <div class="sc-seg sc-stage-seg" id="sc-mode-seg" role="tablist" data-i18n-aria="shareCard.modeAria" aria-label="画布操作模式">
          <button type="button" class="sc-seg-btn is-active" data-sc-mode="preview" role="tab" aria-selected="true" data-i18n="shareCard.modePreview">成图预览</button>
          <button type="button" class="sc-seg-btn" data-sc-mode="trim" role="tab" aria-selected="false" data-i18n="shareCard.modeTrim">删减段落</button>
          <button type="button" class="sc-seg-btn" data-sc-mode="redact" role="tab" aria-selected="false" data-i18n="shareCard.modeRedact">局部打码</button>
        </div>
        <div class="sc-stage-bar">
          <span class="sc-stage-acts">
            <button type="button" class="sc-link-btn" id="sc-stage-trim-reset" hidden data-i18n="shareCard.trimReset">还原全部</button>
            <button type="button" class="sc-link-btn" id="sc-stage-redact-reset" hidden data-i18n="shareCard.redactReset">重置</button>
          </span>
        </div>
      </div>
      <div class="sc-png-view" id="sc-png-view">
        <p class="sc-png-notice" id="sc-png-notice" role="status" aria-live="polite" hidden></p>
        <img class="sc-png-img" id="sc-png-img" alt="Duomu 对话分享图预览">
      </div>
      <div class="sc-card-viewport" id="sc-card-viewport" hidden>
        <div class="sc-card-scaler" id="sc-card-scaler">
          <article class="sc-card" id="sc-live-card" data-i18n-aria="shareCard.modalTitle" aria-label="生成回复分享图" hidden></article>
        </div>
      </div>
      <div class="sc-png-meta"><span id="sc-png-meta">—</span></div>
    </div>
  </div>
  <footer class="sc-foot">
    <div class="sc-foot-acts">
      <button type="button" class="btn small" id="sc-download-btn">
        <svg viewBox="0 0 24 24" aria-hidden="true"><path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><polyline points="7 10 12 15 17 10"/><line x1="12" y1="15" x2="12" y2="3"/></svg>
        <span data-i18n="shareCard.downloadBtn">下载 PNG</span>
      </button>
      <button type="button" class="btn primary small" id="sc-copy-btn">
        <svg class="ic-copy" viewBox="0 0 24 24" aria-hidden="true"><rect x="9" y="9" width="13" height="13" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>
        <svg class="ic-ok" viewBox="0 0 24 24" aria-hidden="true"><path d="M20 6 9 17l-5-5"/></svg>
        <span id="sc-copy-btn-label" data-i18n="shareCard.copyBtn">复制图片</span>
      </button>
    </div>
  </footer>
</dialog>`);
})();

// Example agenda, module summaries, and daily brief fixtures for the offline demo.
(() => {
  const fetchDemo = window.fetch.bind(window);
  const json = (data, status = 200) => new Response(JSON.stringify(data), { status, headers: { "Content-Type": "application/json" } });

  const pad2 = (n) => String(n).padStart(2, "0");
  const localDateKey = (d) => `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;

  const dismissedKinds = new Set();
  let refreshedTodayAt = null;
  let demoDaySummaryRev = 1;
  const initBriefModelParam = () => new URLSearchParams(location.search).get("wbBriefModel") || "";
  const isOldHubDemo = () => new URLSearchParams(location.search).get("wbOldHub") === "1";
  let demoBriefModel = (() => {
    const mode = initBriefModelParam();
    if (mode === "selected") return { provider_id: "sm_demo_fast", model: "GPT-6 Luna" };
    if (mode === "invalid") return { provider_id: "sm_removed", model: "old-lite-v1" };
    if (mode === "invalid_model") return { provider_id: "sm_demo_fast", model: "removed-model" };
    return { provider_id: "", model: "" };
  })();
  let demoBriefModelTouched = false;

  function demoBriefPayload(dateStr, lang) {
    const isEn = lang === "en";
    const now = new Date();
    const todayKey = localDateKey(now);
    const isToday = dateStr === todayKey;
    const finalizedDate = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 4, 0, 0);
    const defaultTodayAt = new Date(now.getFullYear(), now.getMonth(), now.getDate(), 14, 15, 0);

    const todaySummary = isEn ? {
      lang: "en",
      at: (refreshedTodayAt || defaultTodayAt).toISOString(),
      text: "Wrapped up light and dark theme verification this morning; afternoon focus is on order pagination checks and build cache follow-up.",
      points: [
        { kind: "done", title: "Light and dark theme verification", href: "#/auto/memory?file=tasks%2Fdone%2Fdark-mode-fix.md", text: "passed visual regression." },
        { kind: "doing", title: "Order pagination regression", href: "#/collie?entry=e9001", text: "rechecking cursor boundaries." },
        { kind: "decide", title: "Confirm release rollout window", href: "#/d/e109", text: "" },
      ],
    } : {
      lang: "zh",
      at: (refreshedTodayAt || defaultTodayAt).toISOString(),
      text: "上午完成了浅色与深色主题验收，下午重心在订单分页回归复查与构建缓存验证。",
      points: [
        { kind: "done", title: "浅色与深色主题验收", href: "#/auto/memory?file=tasks%2Fdone%2Fdark-mode-fix.md", text: "已通过视觉回归。" },
        { kind: "doing", title: "订单分页回归复查", href: "#/collie?entry=e9001", text: "正在核对游标边界。" },
        { kind: "decide", title: "确认今晚发布放量窗口", href: "#/d/e109", text: "" },
      ],
    };

    const yestSummary = isEn ? {
      lang: "en",
      at: finalizedDate.toISOString(),
      text: "Finished theme polish and order list regression review; all recorded tasks closed.",
      points: [
        { kind: "done", title: "Light and dark theme fix", href: "#/auto/memory?file=tasks%2Fdone%2Fdark-mode-fix.md", text: "merged and verified." },
        { kind: "done", title: "Order list regression review", href: "#/collie?entry=e9003", text: "confirmed clean across viewports." },
        { kind: "done", title: "Build cache baseline check", href: "#/auto/memory?file=tasks%2Fdone%2Fci-cache.md", text: "archived summary notes." },
      ],
    } : {
      lang: "zh",
      at: finalizedDate.toISOString(),
      text: "昨天完成主题细节打磨与订单列表回归复查，当日事项已全部闭环。",
      points: [
        { kind: "done", title: "浅色与深色主题修复", href: "#/auto/memory?file=tasks%2Fdone%2Fdark-mode-fix.md", text: "已合入并验收通过。" },
        { kind: "done", title: "订单列表回归复查", href: "#/collie?entry=e9003", text: "多端检查无异常。" },
        { kind: "done", title: "构建缓存基线核对", href: "#/auto/memory?file=tasks%2Fdone%2Fci-cache.md", text: "已归档记录。" },
      ],
    };

    if (!isToday) {
      return {
        date: dateStr,
        state: "final",
        summary: yestSummary,
        finalized_at: finalizedDate.toISOString(),
        notice: null,
        can_refresh: false,
      };
    }

    const demoState = new URLSearchParams(location.search).get("wbBriefState") || "";
    if (demoState === "none") {
      return { date: dateStr, state: "none", summary: null, finalized_at: null, notice: null, can_refresh: true };
    }
    if (demoState === "writing") {
      return { date: dateStr, state: "writing", summary: null, finalized_at: null, notice: null, can_refresh: true };
    }
    if (demoState === "quiet") {
      return { date: dateStr, state: "quiet", summary: null, finalized_at: finalizedDate.toISOString(), notice: null, can_refresh: false };
    }
    if (demoState === "no_model" && !(demoBriefModel.provider_id && demoBriefModel.model)) {
      const notice = dismissedKinds.has("unconfigured") ? null : {
        kind: "unconfigured",
        code: "no_model",
        text: isEn ? "Choose a small model for auto briefs" : "选好小模型后，可自动写简报",
        href: "#/wb/_/settings#wb-brief-model-card",
      };
      return { date: dateStr, state: "unconfigured", summary: null, finalized_at: null, notice, can_refresh: false };
    }
    if (demoState === "unconfigured" && !demoBriefModelTouched) {
      const notice = dismissedKinds.has("unconfigured") ? null : {
        kind: "unconfigured",
        code: "off",
        text: isEn ? "Set up Small Model for auto briefs" : "配置小模型后，可自动写简报",
        href: "#/auto/hooks/ext/small-model",
      };
      return { date: dateStr, state: "unconfigured", summary: null, finalized_at: null, notice, can_refresh: false };
    }
    if (demoState === "failed") {
      const notice = dismissedKinds.has("failed") ? null : {
        kind: "failed",
        code: "balance",
        text: isEn ? "Small Model quota reached" : "小模型额度已用完",
        href: "#/auto/hooks/ext/small-model",
      };
      return { date: dateStr, state: "failed", summary: todaySummary, finalized_at: null, notice, can_refresh: true };
    }

    return {
      date: dateStr,
      state: "ready",
      summary: todaySummary,
      finalized_at: null,
      notice: null,
      can_refresh: true,
    };
  }

  window.fetch = async (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href);
    if (url.pathname === "/api/super" && (!init?.method || init.method === "GET")) {
      const res = await fetchDemo(input, init);
      if (isOldHubDemo() || !res.ok) return res;
      try {
        const data = await res.json();
        return json({ ...data, day_summary_rev: demoDaySummaryRev }, res.status);
      } catch {
        return res;
      }
    }
    if (url.pathname.endsWith("/api/wb/home-summaries") && url.searchParams.get("source") === "feed") {
      const isEn = !!window.DuomuI18n?.isEn?.();
      return json({ summaries: {
        books: { text: isEn ? "5 notes · 2 archived this week" : "5 条便签 · 近 7 天新增" },
        ledger: { text: isEn ? "12 entries · 2 renewals due" : "共 12 条记录 · 2 项近期续费" },
      } });
    }
    if (isOldHubDemo() && url.pathname.startsWith("/api/wb/day-summary")) {
      return json({ error: "not found" }, 404);
    }
    if (url.pathname.endsWith("/api/wb/day-summary/model")) {
      const mode = initBriefModelParam();
      const demoProviders = mode === "single"
        ? [{ id: "sm_demo_fast", name: "轻量网关（演示）", models: ["GPT-6 Luna"] }]
        : (mode === "off" || mode === "no_key")
          ? []
          : [
              { id: "sm_demo_fast", name: "轻量网关（演示）", models: ["GPT-6 Luna", "DeepSeek V4.1 Flash", "豆包 2.1 lite"] },
              { id: "sm_demo_alt", name: "备用推理网关（演示）", models: ["DeepSeek V4.1 Flash", "豆包 2.1 lite"] },
            ];
      const buildModelPayload = () => {
        if (mode === "off" || mode === "no_key") {
          return { provider_id: "", model: "", state: "unset", code: mode, providers: [] };
        }
        const { provider_id, model } = demoBriefModel;
        if (!provider_id && !model) {
          return { provider_id: "", model: "", state: "unset", code: "no_model", providers: demoProviders };
        }
        const prov = demoProviders.find((p) => p.id === provider_id);
        const valid = Boolean(prov && prov.models.includes(model));
        return {
          provider_id,
          model,
          state: valid ? "ready" : "unavailable",
          code: valid ? "" : "no_model",
          providers: demoProviders,
        };
      };
      if (init?.method === "POST") {
        let body = {};
        try { body = JSON.parse(init?.body || "{}"); } catch {}
        const pid = String(body.provider_id || "").trim();
        const model = String(body.model || "").trim();
        if ((pid && !model) || (!pid && model)) {
          return json({ error: "提供方和模型需同时选择或同时清空" }, 400);
        }
        if (pid && model) {
          const prov = demoProviders.find((p) => p.id === pid);
          if (!prov || !prov.models.includes(model)) {
            return json({ error: "所选提供方或模型不在可用列表中" }, 400);
          }
        }
        demoBriefModel = { provider_id: pid, model };
        demoBriefModelTouched = Boolean(pid && model);
        demoDaySummaryRev++;
        return json(buildModelPayload());
      }
      return json(buildModelPayload());
    }
    if (url.pathname.endsWith("/api/wb/day-summary")) {
      const dateStr = url.searchParams.get("date") || localDateKey(new Date());
      const lang = url.searchParams.get("lang") || (window.DuomuI18n?.isEn?.() ? "en" : "zh");
      return json(demoBriefPayload(dateStr, lang));
    }
    if (url.pathname.endsWith("/api/wb/day-summary/refresh")) {
      let body = {};
      try { body = JSON.parse(init?.body || "{}"); } catch {}
      const dateStr = body.date || localDateKey(new Date());
      const lang = body.lang || (window.DuomuI18n?.isEn?.() ? "en" : "zh");
      refreshedTodayAt = new Date();
      return json(demoBriefPayload(dateStr, lang));
    }
    if (url.pathname.endsWith("/api/wb/day-summary/dismiss")) {
      let body = {};
      try { body = JSON.parse(init?.body || "{}"); } catch {}
      if (body.kind) dismissedKinds.add(body.kind);
      const dateStr = body.date || localDateKey(new Date());
      const lang = body.lang || (window.DuomuI18n?.isEn?.() ? "en" : "zh");
      return json(demoBriefPayload(dateStr, lang));
    }
    if (!url.pathname.endsWith("/api/wb/agenda")) return fetchDemo(input, init);

    const from = new Date(url.searchParams.get("from"));
    const at = (hour) => {
      const date = new Date(from);
      date.setHours(hour);
      return date.toISOString();
    };
    const isEn = !!window.DuomuI18n?.isEn?.();
    const history = url.searchParams.get("mode") === "history";
    const rows = history ? [
      { title: isEn ? "Verify light and dark themes" : "验收浅色与深色主题", kind: "done", source: isEn ? "Task · Done" : "任务 · 已结案", at: at(10), href: "#/auto/memory?file=tasks%2Fdone%2Fdark-mode-fix.md" },
      { title: isEn ? "Review order list regression" : "核对订单列表回归结果", kind: "done", source: isEn ? "Leader · Done" : "Leader · 已完成", at: at(14), href: "#/duomu" },
    ] : [
      { title: isEn ? "Recheck order pagination regression" : "复查订单分页回归结果", kind: "event", source: isEn ? "Timer" : "定时", sourceKind: "timer", link: "auto:timers", at: at(9), href: "#/auto" },
      { title: isEn ? "Follow up on build cache check" : "跟进构建缓存验证", kind: "event", source: isEn ? "Task follow-up" : "任务跟进", sourceKind: "followup", at: at(15), href: "#/auto/memory?file=tasks%2Fdone%2Fci-cache.md" },
    ];
    return json({ rows });
  };
})();

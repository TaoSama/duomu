// Example agenda and module summaries for the offline demo.
(() => {
  const fetchDemo = window.fetch.bind(window);
  const json = (data) => new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });

  window.fetch = (input, init) => {
    const url = new URL(typeof input === "string" ? input : input.url, location.href);
    if (url.pathname.endsWith("/api/wb/home-summaries") && url.searchParams.get("source") === "feed") {
      const isEn = !!window.DuomuI18n?.isEn?.();
      return Promise.resolve(json({ summaries: {
        books: { text: isEn ? "5 notes · 2 archived this week" : "5 条便签 · 近 7 天新增" },
        ledger: { text: isEn ? "12 entries · 2 renewals due" : "共 12 条记录 · 2 项近期续费" },
      } }));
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
      { title: isEn ? "Review order list regression" : "核对订单列表回归结果", kind: "done", source: isEn ? "Leader · Done" : "Leader · 已完成", at: at(14), href: "#/collie" },
    ] : [
      { title: isEn ? "Recheck order pagination regression" : "复查订单分页回归结果", kind: "event", source: isEn ? "Timer" : "定时", link: "auto:timers", at: at(9), href: "#/auto" },
      { title: isEn ? "Follow up on build cache check" : "跟进构建缓存验证", kind: "event", source: isEn ? "Task follow-up" : "任务跟进", at: at(15), href: "#/auto/memory?file=tasks%2Fdone%2Fci-cache.md" },
    ];
    return Promise.resolve(json({ rows }));
  };
})();

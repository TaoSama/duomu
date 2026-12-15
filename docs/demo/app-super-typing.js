// Typing and attachment-upload heartbeat for the main Duomu composer.
duomuApp.register(function* (shared) {
  yield {
    get superTyping() { return superTyping; },
  };

  const superTyping = (() => {
    const tabId = typeof crypto !== "undefined" && typeof crypto.randomUUID === "function"
      ? crypto.randomUUID()
      : Array.from(crypto.getRandomValues(new Uint8Array(12)), (b) => b.toString(16).padStart(2, "0")).join("");
    let lastWebSayAt = 0;
    let sentActive = false;
    let lastPingAt = 0;
    let idleTimer = 0;
    let uploadTimer = 0;
    const composer = (0, shared.$)("#super-composer");
    const input = (0, shared.$)("#super-input");
    const hasActiveUpload = () => (composer?._activeFiles?.() || []).some((f) => f && !f.path && !f.err);
    const withinWindow = (now = Date.now()) => {
      if (lastWebSayAt > 0 && now - lastWebSayAt <= 8500) return true;
      const list = shared.sup?.entries;
      if (!list?.length) return false;
      const last = list[list.length - 1];
      if (!last || last.role !== "user" || !last.at) return false;
      const ts = Date.parse(last.at);
      return Number.isFinite(ts) && now - ts >= 0 && now - ts <= 8500;
    };
    const post = (active, uploading = false) => {
      if ((0, shared.$)("#app")?.hidden) return;
      sentActive = active;
      if (active) lastPingAt = Date.now();
      const signal = typeof AbortSignal !== "undefined" && typeof AbortSignal.timeout === "function" ? AbortSignal.timeout(3000) : undefined;
      (0, shared.api)("/api/super/typing", {
        body: uploading ? { tab_id: tabId, active: true, uploading: true } : { tab_id: tabId, active },
        keepalive: !active,
        signal,
      }).catch(() => {});
    };
    const clear = (sendStop = false) => {
      if (idleTimer) { clearTimeout(idleTimer); idleTimer = 0; }
      if (uploadTimer) { clearTimeout(uploadTimer); uploadTimer = 0; }
      if (sendStop && sentActive) post(false);
      else sentActive = false;
    };
    const pulse = (opts = {}) => {
      const uploading = !!opts.uploading || hasActiveUpload();
      const hasDraft = !!opts.hasDraft;
      const now = Date.now();
      if (!withinWindow(now) || (!hasDraft && !uploading)) {
        if (sentActive) clear(true);
        return;
      }
      if (!sentActive || now - lastPingAt >= 1100) post(true, uploading);
      if (idleTimer) { clearTimeout(idleTimer); idleTimer = 0; }
      if (uploadTimer) { clearTimeout(uploadTimer); uploadTimer = 0; }
      if (uploading) {
        uploadTimer = setTimeout(() => {
          uploadTimer = 0;
          pulse({ hasDraft: !!input?.value?.trim(), uploading: hasActiveUpload() });
        }, 1150);
      } else {
        idleTimer = setTimeout(() => {
          idleTimer = 0;
          if (!hasActiveUpload()) clear(true);
        }, 1050);
      }
    };
    input?.addEventListener?.("input", () => pulse({ hasDraft: !!input.value.trim() }));
    for (const evName of ["change", "paste", "drop"]) {
      composer?.addEventListener?.(evName, () => {
        queueMicrotask(() => pulse({ hasDraft: !!input?.value?.trim(), uploading: hasActiveUpload() }));
      });
    }
    window.addEventListener?.("pagehide", () => { if (sentActive) clear(true); });
    document.addEventListener?.("visibilitychange", () => { if (document.hidden && sentActive) clear(true); });
    return {
      tabId,
      isUploading: hasActiveUpload,
      beforeSend(pick) {
        if (pick) return;
        if (hasActiveUpload()) {
          pulse({ uploading: true });
          return;
        }
        lastWebSayAt = Date.now();
        clear(false);
      },
      beforeSubmit(pick) {
        if (pick) return;
        lastWebSayAt = Date.now();
        if (!hasActiveUpload()) clear(false);
      },
      afterAbort(pick) {
        if (pick) return;
        pulse({ hasDraft: !!input?.value?.trim(), uploading: hasActiveUpload() });
      },
      afterSend(pick) {
        if (pick) return;
        if (hasActiveUpload()) {
          post(true, true);
          pulse({ uploading: true });
        }
      },
    };
  })();
});

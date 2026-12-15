/* What a Feishu document only names by ID, filled in after it is drawn:
 * people's names in the reader's language and their pictures, group cards'
 * pictures and whether the user is in the group, and the document's owner
 * and last change. Names and groups come first and land in one pass (the
 * page settles once, keeping the reading position); pictures follow, a
 * batch at a time, into avatars whose size never changes. Answers are kept
 * for the page's life so re-drawing a tab shows them at once. Loaded after
 * app-lark-artifact-core.js; installs createLookup on that namespace. */
(() => {
  "use strict";
  const C = globalThis.collieLarkCore;
  if (!C) return;

  const ENDPOINT = "/api/super/lark-artifact/lookup";
  // The hub's batch limit for people and for groups (lark_artifact_people.go).
  const MAX_BATCH = 30;
  const DAY_MS = 864e5;

  const chunks = (list, size) => {
    const out = [];
    for (let i = 0; i < list.length; i += size) out.push(list.slice(i, i + size));
    return out;
  };

  function defaultPost(body) {
    return fetch(ENDPOINT, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      credentials: "same-origin",
      cache: "no-store",
      body: JSON.stringify(body),
    }).then((res) => (res.ok ? res.json() : Promise.reject(Object.assign(new Error(res.statusText), { status: res.status }))));
  }

  function createLookup({ post = defaultPost, lang = () => "zh", tx, now = () => Date.now() / 1000,
    currentBody = () => null, currentScroller = () => null } = {}) {
    // Per language: answers, and what this page already asked for.
    const known = new Map();
    const langKey = () => (lang() === "en" ? "en" : "zh");

    function cache() {
      const key = langKey();
      if (!known.has(key)) known.set(key, { users: new Map(), chats: new Map(), docs: new Map(), pictured: new Set(), asked: new Set() });
      return known.get(key);
    }

    function setAvatar(holder, src) {
      // Asked once per avatar, whether it is still loading or failed.
      if (!src || holder.dataset.lkAvatarSrc === src) return;
      holder.dataset.lkAvatarSrc = src;
      const img = holder.ownerDocument.createElement("img");
      img.alt = "";
      img.decoding = "async";
      img.dataset.lkAvatar = "";
      // A picture that does not load leaves the initials or icon showing; one
      // that does covers them without changing the avatar's layout.
      img.addEventListener("load", () => {
        holder.querySelector("img")?.remove();
        holder.append(img);
        holder.classList.add("has-pic");
      }, { once: true });
      img.src = src;
    }

    // Days count in the reader's own time zone; another year shows its year.
    function modified(at) {
      const d = new Date(at * 1000), cur = new Date(now() * 1000);
      const midnight = (x) => new Date(x.getFullYear(), x.getMonth(), x.getDate());
      const days = Math.round((midnight(cur) - midnight(d)) / DAY_MS);
      const sameYear = d.getFullYear() === cur.getFullYear();
      const when = sameYear && days <= 0 ? tx("common.today", "今天") : sameYear && days === 1 ? tx("common.yesterday", "昨天")
        : d.toLocaleDateString(langKey() === "en" ? "en-US" : "zh-CN",
          { ...(sameYear ? {} : { year: "numeric" }), month: "long", day: "numeric" });
      return tx("larkReader.modified", "修改于{when}", { when });
    }

    function personChip(doc, id, person) {
      const chip = doc.createElement("span");
      chip.className = "lk-meta-person";
      const avatar = doc.createElement("span");
      avatar.className = "lk-avatar";
      avatar.textContent = C.initials(person.name);
      const name = doc.createElement("span");
      name.className = "lk-mention-name"; // a name that arrives later lands here too
      name.textContent = person.name || "";
      chip.dataset.lkUser = id;
      chip.append(avatar, name);
      if (person.avatar) setAvatar(avatar, person.avatar);
      return chip;
    }

    // Write what is known into the drawn body; returns whether names changed.
    function apply(body) {
      const c = cache();
      let renamed = false;
      for (const el of body.querySelectorAll("[data-lk-user]")) {
        const p = c.users.get(el.dataset.lkUser);
        if (!p) continue;
        const name = el.querySelector(".lk-mention-name");
        if (name && p.name && name.textContent !== p.name) {
          name.textContent = p.name;
          el.title = p.name;
          renamed = true;
        }
        const avatar = el.querySelector(".lk-avatar");
        if (avatar && p.avatar) setAvatar(avatar, p.avatar);
      }
      for (const el of body.querySelectorAll("[data-lk-chat]")) {
        const g = c.chats.get(el.dataset.lkChat);
        if (!g) continue;
        const avatar = el.querySelector(".lk-chat-avatar");
        if (avatar && g.avatar) setAvatar(avatar, g.avatar);
        const label = el.querySelector("[data-lk-chat-label]");
        if (label && g.joined) label.textContent = tx("larkReader.groupCardJoined", "群名片（已加入）");
      }
      const meta = body.querySelector("[data-lk-doc-meta]");
      const m = meta && c.docs.get(meta.dataset.lkDocMeta);
      if (m && !meta.childElementCount) {
        const doc = meta.ownerDocument;
        // Someone contact search cannot find (left, or hidden) gets no empty chip.
        for (const id of new Set([m.owner, m.modifier])) {
          const person = c.users.get(id);
          if (person?.name) meta.append(personChip(doc, id, person));
        }
        if (m.modified_at) {
          const when = doc.createElement("span");
          when.className = "lk-meta-time";
          when.textContent = modified(m.modified_at);
          meta.append(when);
        }
      }
      return renamed;
    }

    // Keep the block at the top of the reading pane where it was while text
    // above it changes; at the very top the page simply grows downwards.
    function keepPlace(scroller, change) {
      if (!scroller || scroller.scrollTop <= 0) {
        change();
        return;
      }
      const top = scroller?.getBoundingClientRect?.().top ?? 0;
      const anchor = scroller && [...scroller.querySelectorAll("[data-lk-block]")]
        .find((el) => el.getBoundingClientRect().bottom > top);
      const before = anchor?.getBoundingClientRect().top;
      change();
      if (anchor && before != null) scroller.scrollTop += anchor.getBoundingClientRect().top - before;
    }

    // What the hub could not get this time is asked for again by a later
    // drawing; what it answered, found or not, is kept.
    function store(c, res, pictures = false) {
      for (const [id, p] of Object.entries(res?.users || {})) c.users.set(id, { ...c.users.get(id), ...p });
      for (const [id, g] of Object.entries(res?.chats || {})) c.chats.set(id, g);
      const retry = res?.retry || {};
      for (const id of retry.users || []) c.asked.delete(`${pictures ? "picture" : "name"}:${id}`);
      for (const id of retry.chats || []) c.asked.delete(`chat:${id}`);
      return retry;
    }

    let queue = Promise.resolve();

    // Ask for what the drawn body names and nobody asked for yet. Requests run
    // one after another; each answer lands in whatever body is shown then.
    function fill() {
      const body = currentBody();
      if (!body) return;
      apply(body);
      const c = cache(), language = langKey(), mine = [];
      const fresh = (kind, id) => {
        const key = `${kind}:${id}`;
        if (c.asked.has(key)) return false;
        c.asked.add(key);
        mine.push(key);
        return true;
      };
      const users = [...new Set([...body.querySelectorAll("[data-lk-user]")].map((el) => el.dataset.lkUser))];
      const chats = [...new Set([...body.querySelectorAll("[data-lk-chat]")].map((el) => el.dataset.lkChat))];
      const docId = body.querySelector("[data-lk-doc-meta]")?.dataset.lkDocMeta || "";
      const unnamed = users.filter((id) => !c.users.has(id) && fresh("name", id));
      const unknownChats = chats.filter((id) => !c.chats.has(id) && fresh("chat", id));
      const doc = docId && !c.docs.has(docId) && fresh("doc", docId) ? docId : "";
      queue = queue.then(() => lookUp(c, language, { users, unnamed, unknownChats, doc, docId, fresh, mine }));
    }

    async function lookUp(c, language, { users, unnamed, unknownChats, doc, docId, fresh, mine }) {
      try {
        // Names (with the owner) and groups, then one pass over the page.
        const nameBatches = chunks(unnamed, MAX_BATCH), chatBatches = chunks(unknownChats, MAX_BATCH);
        const rounds = Math.max(nameBatches.length, chatBatches.length, doc ? 1 : 0);
        for (let i = 0; i < rounds; i++) {
          const res = await post({ users: nameBatches[i] || [], chats: chatBatches[i] || [], doc: i === 0 ? doc : "", lang: language });
          const retry = store(c, res);
          if (res?.doc && doc) c.docs.set(doc, res.doc);
          if (retry.doc && doc) c.asked.delete(`doc:${doc}`);
        }
        if (rounds) {
          const body = currentBody();
          if (body) keepPlace(currentScroller(), () => apply(body));
        }
        // Pictures, a batch at a time; avatars keep their size.
        const meta = c.docs.get(docId);
        const unpictured = [...new Set([...users, meta?.owner, meta?.modifier].filter(Boolean))]
          .filter((id) => !c.pictured.has(id) && fresh("picture", id));
        for (const batch of chunks(unpictured, MAX_BATCH)) {
          const res = await post({ users: batch, lang: language, pictures: true });
          const retry = new Set(store(c, res, true).users || []);
          for (const id of batch) if (!retry.has(id)) c.pictured.add(id);
          const body = currentBody();
          if (body) apply(body);
        }
      } catch (err) {
        // The page keeps the document's own names and the placeholders; a
        // later drawing may ask again for what this request did not get.
        for (const key of mine) c.asked.delete(key);
        if (err?.status !== 404) console.warn("lark lookup", err);
      }
    }

    return { apply, fill };
  }

  Object.assign(C, { createLookup });
})();

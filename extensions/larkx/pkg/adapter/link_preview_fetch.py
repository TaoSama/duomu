"""Optional preview lookups run outside message delivery and history reads."""
import logging
import threading
from concurrent.futures import ThreadPoolExecutor

import message_view
from card_view import DEFAULT_LOCALE, locale_key
from link_preview import (
    BATCH_SIZE, CACHE_MAX, LinkCache, _cache_key, _extract_message_links, _fallback_info, _link_card_node,
    _parse_doc_entry, _parse_preview_entity, classify_url, collect_links, render_links,
)

log = logging.getLogger("larkx")

MISS_TTL = 30  # give empty or failed lookups a break from inbox polling
MAX_CARD_URLS = BATCH_SIZE  # links one link_cards call resolves


def _has_title(entry):
    return isinstance(entry, dict) and bool((entry.get("title") or "").strip())


def _put_preserve_title(cache, key, value, *, ttl=None):
    if hasattr(cache, "put_if_absent"):
        cache.put_if_absent(key, value, ttl=ttl, keep_if=_has_title)
        return
    existing = cache.get(key)
    if existing is None or not _has_title(existing):
        cache.put(key, value, ttl=ttl)


class LinkPreviews:
    """One login's preview cache and bounded lookup queue."""

    def __init__(self, adapter, client):
        self._U = adapter.U
        self.client = client
        self._names = adapter.names
        self.cache = LinkCache()
        self._pending = set()
        self._lock = threading.Lock()
        self._pool = ThreadPoolExecutor(max_workers=1)

    def close(self):
        with self._lock:
            if self._pool is not None:
                self._pool.shutdown(wait=False, cancel_futures=True)
                self._pool = None

    def enrich(self, pairs, *, include_fallback=False, locale=DEFAULT_LOCALE):
        locale = "en_US" if locale_key(locale) == "en_us" else DEFAULT_LOCALE
        found = collect_links(self._U, pairs)
        if not found:
            return False
        with self._lock:
            if self._pool is None:
                return False
            if self.client is None:
                render_links(self._U, self.cache, found, include_fallback, locale)
                return False
            keys, work = set(), []
            pending = False
            for msg, _, links, emb_eid, emb_url in found:
                missing = []
                for u, pid, eid, base in links:
                    key = _cache_key(u, locale)
                    if (emb_eid.get(eid) or emb_url.get(u) or {}).get("title"):
                        continue
                    if key in self._pending:
                        pending = True
                        continue
                    if self.cache.get(key) is not None:
                        continue
                    has_lookup = base["supports_doc_api"] or pid or (
                        not msg.get("url_previews") and str(msg.get("msg_id") or "").isdigit())
                    if has_lookup:
                        keys.add(key)
                        missing.append((u, pid, base))
                if missing:
                    # The gateway can fill missing hang points without mutating the delivered message.
                    work.append((dict(msg), missing))
            render_links(self._U, self.cache, found, include_fallback, locale)
            if keys and len(keys | self._pending) <= CACHE_MAX:
                self._pending.update(keys)
                self._pool.submit(self._lookup, self.client, work, keys, locale)
                pending = True
            return pending

    def cards(self, urls):
        """Inbox link-card nodes for Feishu cloud-doc links outside any message, looked up now.

        The same cache and gateway lookup as message previews. Only settled answers come back (a
        title, or no permission / deleted): a miss, a failed lookup or one the inbox has in flight
        is left out, so the asker tries again later."""
        found = []
        for u in dict.fromkeys(urls):
            base = classify_url(u)
            if base and base["family"] == "doc" and len(found) < MAX_CARD_URLS:
                found.append((u, base))
        missing = [(u, "", base) for u, base in found
                   if base["supports_doc_api"] and self.cache.get(_cache_key(u)) is None]
        with self._lock:
            client = self.client if self._pool is not None else None
            missing = [m for m in missing if _cache_key(m[0]) not in self._pending]
            keys = {_cache_key(u) for u, _, _ in missing} if client is not None else set()
            self._pending.update(keys)
        if keys:
            self._lookup(client, [({}, missing)], keys)
        out = []
        for u, _ in found:
            info = self.cache.get(_cache_key(u)) or {}
            if info.get("title") or info.get("no_perm") or info.get("deleted"):
                out.append(dict(_link_card_node(u, _fallback_info(u, info)), resolved=bool(info.get("title"))))
        return out

    def _lookup(self, client, per_msg, keys, locale=DEFAULT_LOCALE):
        """Resolve keys this login marked pending; a miss cools down before it is asked again."""
        try:
            _resolve(self._U, client, self.cache, per_msg, keys,
                     lambda uid: self._names.peek("user:" + str(uid)) or "", locale)
        except Exception:
            log.exception("resolving link previews")
        finally:
            with self._lock:
                for key in keys:
                    if hasattr(self.cache, "put_if_absent"):
                        self.cache.put_if_absent(key, {}, ttl=MISS_TTL)
                    elif self.cache.get(key) is None:
                        self.cache.put(key, {}, ttl=MISS_TTL)
                self._pending.difference_update(keys)


def _resolve(U, client, cache, per_msg, keys, user_peek, locale):
    url_to_base, pids_to_fetch = {}, {}
    msgs_needing_hp = []
    for msg, missing in per_msg:
        for u, pid, base in missing:
            if base["supports_doc_api"]:
                url_to_base[u] = base
            if pid:
                pids_to_fetch.setdefault(pid, (u, base))
        if any(not base["supports_doc_api"] and not pid for _, pid, base in missing):
            msgs_needing_hp.append(msg)

    # A live push can lack the hang points that map Meego/minutes URLs to preview IDs.
    if msgs_needing_hp:
        mids = list(dict.fromkeys(str(m["msg_id"]) for m in msgs_needing_hp))[:BATCH_SIZE]
        try:
            pulled = (client.api("messages.PullMessagesByIdsRequest", {"messageIds": mids}) or {}).get("messages") or {}
        except Exception as e:
            log.debug("link preview pull messages: %s", e)
            pulled = {}
        for m in msgs_needing_hp:
            raw_m = message_view.obj(pulled.get(str(m["msg_id"])))
            if hp := message_view.obj(raw_m.get("urlPreviewHangPointMap")):
                m["url_previews"] = hp
                for u, pid, _, base in _extract_message_links(U, m):
                    if pid and _cache_key(u, locale) in keys:
                        pids_to_fetch.setdefault(pid, (u, base))

    # Resolve cloud docs before trying generic URL previews.
    resolved_fresh = {}  # cache_key -> info
    if url_to_base:
        urls_list = list(url_to_base)
        for i in range(0, len(urls_list), BATCH_SIZE):
            chunk = urls_list[i:i + BATCH_SIZE]
            try:
                resp = client.api("docs.PullDocByURLsRequest", {"urls": chunk}) or {}
            except Exception as e:
                log.warning("docs.PullDocByURLsRequest: %s", e)
                continue
            for u, doc_obj in message_view.obj(resp.get("docs")).items():
                base = url_to_base.get(u) or classify_url(u)
                if base and isinstance(doc_obj, dict):
                    info = _parse_doc_entry(doc_obj, base)
                    ck = _cache_key(u, locale)
                    resolved_fresh[ck] = info
                    if _has_title(info):
                        cache.put(ck, info)
                    else:
                        _put_preserve_title(cache, ck, info)
            for u in list(message_view.seq(resp.get("noPermUrls"))) + list(message_view.seq(resp.get("noPermUrlsV2"))):
                ck = _cache_key(u, locale)
                if ck not in resolved_fresh and u in url_to_base:
                    info = dict(url_to_base[u], no_perm=True)
                    resolved_fresh[ck] = info
                    _put_preserve_title(cache, ck, info)
            for u in message_view.seq(resp.get("deletedUrlsV2")):
                ck = _cache_key(u, locale)
                if ck not in resolved_fresh and u in url_to_base:
                    info = dict(url_to_base[u], deleted=True)
                    resolved_fresh[ck] = info
                    _put_preserve_title(cache, ck, info)

    seen_preview_cks = set()
    remaining_pids = {}
    for pid, (u, base) in pids_to_fetch.items():
        ck = _cache_key(u, locale)
        if ck in seen_preview_cks or (resolved_fresh.get(ck) or {}).get("title") or cache.get(ck) is not None:
            continue
        seen_preview_cks.add(ck)
        remaining_pids[pid] = (u, base)
    if remaining_pids:
        pid_list = list(remaining_pids.keys())
        for i in range(0, len(pid_list), BATCH_SIZE):
            chunk = pid_list[i:i + BATCH_SIZE]
            try:
                resp = client.api("url_preview.GetPreviewRequest",
                                  {"appId": 1, "previewIds": chunk, "locale": locale}) or {}
            except Exception as e:
                log.warning("url_preview.GetPreviewRequest: %s", e)
                continue
            pmap = message_view.obj(resp.get("previewEntityMap"))
            for pid in chunk:
                ent = message_view.obj(pmap.get(pid))
                if not ent:
                    continue
                u, base = remaining_pids[pid]
                info = _parse_preview_entity(ent, base, user_lookup=user_peek, locale=locale)
                ck = _cache_key(u, locale)
                if _has_title(info):
                    cache.put(ck, info)
                else:
                    _put_preserve_title(cache, ck, info)

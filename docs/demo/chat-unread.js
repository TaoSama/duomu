// Shared read position for the main conversation. IDs can have gaps because
// other threads and event rows also consume entry numbers.
//
// The server snapshot (`read`) only carries the persisted cursor, while `seen`
// is the single local reading cursor: it may sit on an intermediate entry while
// the user scrolls through unread messages. A held `skipped` anchor remembers
// unread rows that stayed above the fold when a sent message jumps to the
// bottom, so sending never erases them.
(() => {
  const number = (id) => Number(id?.match(/^e(\d+)$/)?.[1] || 0);
  const atOrAfter = (id, target) => number(id) >= number(target);
  const isTalk = (e) => !!e && !e.removed && (e.role === "user" || e.role === "collie");

  function create() {
    let read = null, jumped = false, seen = "", skipped = null;
    const unread = () => atOrAfter(seen, read?.latest) ? 0 : read?.unread || 0;
    // Precise waterline from the rendered entries. The server snapshot stays
    // authoritative until the local cursor has genuinely advanced past it, and
    // a window that does not cover the whole remaining unread range can never
    // be counted locally (truncated tail window, history slice).
    function waterline(entries) {
      if (!read) return { firstUnread: "", unread: 0 };
      if (atOrAfter(seen, read.latest)) return { firstUnread: "", unread: 0 };
      if (!read.unread) return { firstUnread: "", unread: 0 };
      const seenN = number(seen), readIdN = number(read.id), latestN = number(read.latest);
      // No local advance past the server cursor yet: the snapshot is the only
      // valid waterline, and a row at or below it must never count as unread.
      if (seenN <= readIdN) return { firstUnread: read.first_unread, unread: read.unread || 0 };
      if (!Array.isArray(entries) || !entries.length) {
        return { firstUnread: read.first_unread, unread: read.unread || 0 };
      }
      // Local counting needs a window covering both edges of the remaining
      // range: a talk row at/below the cursor and one reaching the latest id.
      let coversSeen = false, coversLatest = false, count = 0, first = "";
      for (const e of entries) {
        if (!isTalk(e) || !e.id) continue;
        const n = number(e.id);
        if (n <= seenN) coversSeen = true;
        if (n >= latestN) coversLatest = true;
        if (n > seenN && n <= latestN) {
          first ||= e.id;
          count++;
        }
      }
      if (!coversSeen || !coversLatest) {
        return { firstUnread: read.first_unread, unread: read.unread || 0 };
      }
      return { firstUnread: first, unread: count };
    }
    return {
      // localProgress marks a snapshot echoed back from the user's own
      // progressive read POST: it advances the persisted cursor but must not
      // reset jumped (the #super-jump arrow stays "to latest" while reading)
      // and must not move the unread separator on screen.
      receive(next, { localProgress = false } = {}) {
        if (!next || (read && (!atOrAfter(next.id, read.id) || !atOrAfter(next.latest, read.latest)))) return false;
        if (read && next.id === read.id && next.latest === read.latest &&
            next.first_unread === read.first_unread && next.unread === read.unread) return false;
        if (!localProgress && next.first_unread !== read?.first_unread) jumped = false;
        read = next;
        // Another tab may have advanced the server cursor; the local cursor can
        // never sit below it, or already-read rows would count as unread again.
        if (next.id && !atOrAfter(seen, next.id)) seen = next.id;
        if (!next.unread || atOrAfter(seen, next.latest)) skipped = null;
        else if (skipped && next.first_unread && !atOrAfter(skipped.unreadFirstId, next.first_unread)) {
          skipped = { anchorId: next.id || next.first_unread, unreadFirstId: next.first_unread };
        }
        return true;
      },
      get read() { return read; },
      get unread() { return unread(); },
      get pending() { return atOrAfter(read?.id, seen) ? "" : seen; },
      // Move the local cursor to an intermediate entry the user scrolled past.
      advanceTo(id) {
        const n = number(id);
        if (!n || !read) return false;
        // The server cursor is a hard floor: scrolling over an already-read row
        // must never write it into the local cursor and inflate the unread count.
        if (n <= Math.max(number(seen), number(read.id)) || n > number(read.latest)) return false;
        seen = id;
        if (atOrAfter(seen, read.latest)) skipped = null;
        return true;
      },
      // Keep unread rows reachable after a send scrolls to the bottom.
      holdSkipped(anchorId, firstUnreadId = anchorId) {
        if (!anchorId) return;
        skipped = { anchorId, unreadFirstId: firstUnreadId || anchorId };
      },
      clearSkipped() { skipped = null; },
      get skippedUnread() { return skipped; },
      seeLatest() {
        if (!unread() || skipped) return false;
        seen = read.latest;
        return true;
      },
      reopen() { jumped = false; },
      jump() { jumped = true; },
      stage() {
        if (skipped && unread()) return "unread-return";
        return unread() && !jumped ? "unread" : "bottom";
      },
      waterline,
      follow(previous, atBottom) {
        return !!(atBottom && unread() && !skipped && previous &&
          (previous.id === previous.latest || atOrAfter(seen, previous.latest)));
      },
    };
  }

  window.duomuChatUnread = { create, atOrAfter };
})();

package duomu

import "strings"

// convNames resolves extension conversation ids ("<ext>:<chat>", optionally
// carrying a "#topic" suffix from convKey) to their display names in one pass.
// It only reads the cached store and issues no RPC. Feishu task folder rows
// use the name as their source-conversation subtitle. The result keeps the
// original full id as its key so callers can look it up by Worker.Conv.
func (h *extHost) convNames(ids []string) map[string]string {
	if h == nil || h.store == nil || len(ids) == 0 {
		return nil
	}
	out := make(map[string]string, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		// Topic workers store Conv as "<conv>#<topic>"; the display name lives
		// on the base conversation, so strip the suffix before the lookup.
		base := id
		if i := strings.IndexByte(id, extTopicSep[0]); i >= 0 {
			base = id[:i]
		}
		if c, ok := h.store.conv(base); ok && c.Name != "" {
			out[id] = c.Name
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

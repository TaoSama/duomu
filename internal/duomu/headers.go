package duomu

import (
	"net/http"
	"strings"
)

func legacyHeaderName(name string) string {
	if rest, ok := strings.CutPrefix(name, "X-Duomu-"); ok {
		return "X-Collie-" + rest
	}
	return ""
}

// setDualHeader writes X-Duomu-* and its X-Collie-* bridge alias so mixed-version
// hubs, nodes, web tabs, and mobile apps interoperate during rolling upgrades.
func setDualHeader(h http.Header, name, value string) {
	h.Set(name, value)
	if old := legacyHeaderName(name); old != "" {
		h.Set(old, value)
	}
}

// getDualHeader reads X-Duomu-* first, falling back to its X-Collie-* alias.
func getDualHeader(h http.Header, name string) string {
	if v := h.Get(name); v != "" {
		return v
	}
	if old := legacyHeaderName(name); old != "" {
		return h.Get(old)
	}
	return ""
}

// delDualHeader removes both X-Duomu-* and its X-Collie-* bridge alias.
func delDualHeader(h http.Header, name string) {
	h.Del(name)
	if old := legacyHeaderName(name); old != "" {
		h.Del(old)
	}
}

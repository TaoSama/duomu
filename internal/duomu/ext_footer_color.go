package duomu

import (
	"log"
	"maps"
)

// footerColorKey is the program config key an extension declares to draw reply
// footers in the color chosen in 唤起与回复. Duomu fills it in.
const (
	footerColorKey     = "footer_color"
	footerColorDefault = "default"
	footerColorRainbow = "rainbow"
)

func (m *ExtManifest) paintsFooter() bool {
	_, ok := m.Configuration.propertyOK(footerColorKey)
	return ok
}

func (h *extHost) footerColor() string {
	h.sp.mu.Lock()
	defer h.sp.mu.Unlock()
	return h.sp.st.Settings.ExtFooterColor
}

// adoptFooterColor takes over, once, the color chosen back when it was a
// setting of the Feishu extension.
func (h *extHost) adoptFooterColor() {
	h.mu.Lock()
	color := footerColorDefault
	if h.sets[larkxID].Config[footerColorKey] == footerColorRainbow {
		color = footerColorRainbow
	}
	h.mu.Unlock()
	h.sp.mu.Lock()
	defer h.sp.mu.Unlock()
	if h.sp.st.Settings.ExtFooterColor == "" {
		h.sp.st.Settings.ExtFooterColor = color
		h.sp.changed()
	}
}

// withFooterColor is cfg with the color m's program is to use. The stored copy
// also lets a hub that predates the shared setting keep the choice.
func (m *ExtManifest) withFooterColor(cfg map[string]any, color string) map[string]any {
	if !m.paintsFooter() {
		return cfg
	}
	cfg = maps.Clone(cfg)
	ensureMap(&cfg)
	cfg[footerColorKey] = color
	return cfg
}

// pushFooterColor hands a changed color to the extensions that draw it, each
// after any update of it in progress.
func (h *extHost) pushFooterColor() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id := range h.sets {
		if m := h.cat[id]; m == nil || !m.paintsFooter() {
			continue
		}
		go func() {
			lock := h.updateLock(id)
			lock.Lock()
			defer lock.Unlock()
			if _, err := h.configure(id, func(*ExtSetting) {}); err != nil {
				log.Printf("ext %s: footer color: %v", id, err)
			}
		}()
	}
}

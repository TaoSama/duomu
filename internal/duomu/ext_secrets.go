package duomu

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
)

// Config fields marked x-secret (extensions/README.md §6): kept on the hub in
// DUOMU_HOME/ext/<id>/config-secrets.json (0600), apart from the config in
// the database, never sent back to a page; a program gets them in
// initialize.config.

func (h *extHost) configSecretsFile(id string) string {
	return filepath.Join(extDir(h.home, id), "config-secrets.json")
}

func (h *extHost) configSecrets(id string) map[string]string {
	out := map[string]string{}
	b, err := os.ReadFile(h.configSecretsFile(id))
	if err != nil {
		return out
	}
	if err := json.Unmarshal(b, &out); err != nil {
		log.Printf("ext %s: config secrets: %v", id, err)
	}
	return out
}

func (h *extHost) removeLegacyGitHubWebhook(secrets map[string]string) {
	if _, exists := secrets["router_webhook"]; !exists {
		return
	}
	delete(secrets, "router_webhook")
	if err := writePrivate(h.configSecretsFile(managedGitHubID), secrets); err != nil {
		log.Printf("ext github: remove obsolete webhook config: %v", err)
	}
}

// setConfigSecrets saves the x-secret fields given ("" leaves one as it is)
// and clears the ones named in clear, reporting whether any value changed.
func (h *extHost) setConfigSecrets(m *ExtManifest, set map[string]any, clear []string) (bool, error) {
	if m.Configuration == nil {
		return false, nil
	}
	cur := h.configSecrets(m.ID)
	changed := false
	for k, p := range m.Configuration.Properties {
		if !p.Secret {
			continue
		}
		if v, ok := set[k].(string); ok && v != "" && cur[k] != v {
			cur[k], changed = v, true
		}
		if slices.Contains(clear, k) {
			if _, ok := cur[k]; ok {
				delete(cur, k)
				changed = true
			}
		}
	}
	if !changed {
		return false, nil
	}
	return true, writePrivate(h.configSecretsFile(m.ID), cur)
}

// extConfigSecret is an x-secret config value of an extension that is on.
func (s *Server) extConfigSecret(extID, key string) (string, error) {
	extHost := s.currentExt()
	if extHost == nil {
		return "", fmt.Errorf("extensions run on the hub")
	}
	m := extHost.manifest(extID)
	if m == nil || !extHost.setting(extID).Enabled {
		return "", fmt.Errorf("extension %s is not on", extID)
	}
	if p, ok := m.Configuration.propertyOK(key); !ok || !p.Secret {
		return "", fmt.Errorf("%s has no secret %q", extID, key)
	}
	v, ok := extHost.configSecrets(extID)[key]
	if !ok {
		return "", fmt.Errorf("%s: %s is not set", extID, key)
	}
	return v, nil
}

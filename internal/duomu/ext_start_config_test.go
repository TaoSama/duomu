package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// captureStart returns the packet a run opens its connection to a node with:
// everything the process there, and the extension program, get to start from.
func captureStart(t *testing.T, sp *Super, h *extHost) func(*ExtManifest, map[string]any) (extStartHeader, string) {
	t.Helper()
	const remote = "test-node"
	return func(m *ExtManifest, saved map[string]any) (extStartHeader, string) {
		t.Helper()
		client, server := net.Pipe()
		defer server.Close()
		defer client.Close()
		sp.s.herdr.mu.Lock()
		sp.s.herdr.remote[remote] = &Machine{ID: remote, Online: true,
			ext: func(context.Context) (net.Conn, error) { return client, nil }}
		sp.s.herdr.mu.Unlock()
		r := &extRun{h: h, man: m, set: ExtSetting{ID: m.ID, Machine: remote, Config: saved}}
		done := make(chan error, 1)
		go func() { done <- r.session(t.Context()) }()
		if err := server.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		var raw json.RawMessage
		var hdr extStartHeader
		if err := json.NewDecoder(server).Decode(&raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &hdr); err != nil {
			t.Fatal(err)
		}
		if err := server.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, io.EOF) {
			t.Fatalf("session ended with %v, want EOF", err)
		}
		return hdr, string(raw)
	}
}

func TestExtStartConfigUsesManifestDefaults(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	start := captureStart(t, sp, h)
	capture := func(m *ExtManifest, saved map[string]any) map[string]any {
		t.Helper()
		hdr, _ := start(m, saved)
		return hdr.Config
	}

	m := fakeManifest("defaults", "actions")
	props := map[string]ExtConfigProp{
		"key": {Type: "string", Secret: true, Default: "unused"},
	}
	m.Configuration = &ExtConfig{Type: "object", Properties: props}
	check := func(saved map[string]any, want string) {
		t.Helper()
		cfg := capture(m, saved)
		if len(cfg) != 1 || cfg["mode"] != want || !sameJSON(cfg, m.programConfig(saved)) {
			t.Errorf("start config = %v, want only mode %q", cfg, want)
		}
	}
	props["mode"] = ExtConfigProp{Type: "string", Default: "first"}
	check(nil, "first")
	props["mode"] = ExtConfigProp{Type: "string", Default: "second", Enum: []string{"first", "second"}}
	check(nil, "second")
	check(map[string]any{"mode": "retired"}, "second")
	check(map[string]any{"mode": "first"}, "first")

	if _, err := h.setConfigSecrets(m, map[string]any{"key": "stored"}, nil); err != nil {
		t.Fatal(err)
	}
	if cfg := capture(m, nil); cfg["key"] != "stored" || cfg["mode"] != "second" {
		t.Fatal("stored secret and current default must both reach the process")
	}
}

// Settings the hub keeps for itself are in no packet, whatever is saved, and
// so do not make a reconnecting hub look like one with a new config.
func TestExtStartConfigLeavesOutHubOnlySettings(t *testing.T) {
	const local, site = "http://127.0.0.1:8123", "https://home.example.org"
	sp, h, _ := newExtTestHub(t)
	start := captureStart(t, sp, h)
	m := fakeManifest(wbHomeAssistantExtension, "actions")
	m.Configuration = &ExtConfig{Type: "object", Properties: map[string]ExtConfigProp{
		"base_url": {Type: "string", Default: local}, wbHomeAssistantWebURL: {Type: "string", Default: "", CollieOnly: true},
	}}
	before, _ := start(m, map[string]any{"base_url": local})
	for _, saved := range []map[string]any{
		{"base_url": local, wbHomeAssistantWebURL: site},
		{"base_url": local, wbHomeAssistantWebURL: site}, // connected again
		{wbHomeAssistantWebURL: ""},
	} {
		hdr, raw := start(m, saved)
		if _, sent := hdr.Config[wbHomeAssistantWebURL]; sent || strings.Contains(raw, site) {
			t.Fatalf("the packet has the web address: %v", hdr.Config)
		}
		if len(hdr.Config) != 1 || hdr.Config["base_url"] != local {
			t.Fatalf("config = %v, want only the reading address", hdr.Config)
		}
		if extKey(hdr) != extKey(before) {
			t.Fatal("the node would start the program again")
		}
	}
}

package duomu

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

func TestExtStartConfigUsesManifestDefaults(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	const remote = "test-node"
	capture := func(m *ExtManifest, saved map[string]any) map[string]any {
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
		var hdr extStartHeader
		if err := json.NewDecoder(server).Decode(&hdr); err != nil {
			t.Fatal(err)
		}
		if err := server.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-done; !errors.Is(err, io.EOF) {
			t.Fatalf("session ended with %v, want EOF", err)
		}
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

package duomu

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestOtherTriggerWord(t *testing.T) {
	for _, tc := range []struct {
		name, raw, main, want string
	}{
		{name: "default", main: "/ai", want: defaultOtherTrigger},
		{name: "custom", raw: "/wt", main: "/ai", want: "/wt"},
		{name: "same", raw: "/ai", main: "/ai"},
		{name: "case insensitive", raw: "/AI", main: "/ai"},
		{name: "ascii colon", raw: "/ai:wt", main: "/ai"},
		{name: "wide colon", raw: "/ai：wt", main: "/ai"},
		{name: "space", raw: "/ai q", main: "/ai"},
		{name: "too long", raw: strings.Repeat("词", triggerMostLen+1), main: "/ai"},
		{name: "default conflicts with custom main", main: defaultOtherTrigger},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := otherTriggerWord(tc.raw, tc.main); got != tc.want {
				t.Fatalf("otherTriggerWord(%q, %q) = %q, want %q", tc.raw, tc.main, got, tc.want)
			}
		})
	}
}

func TestExtOtherTriggerSettingsValidateAndPersist(t *testing.T) {
	srv := &Server{}
	sp, _, _ := newExtTestHubOn(t, srv)
	post := func(body string) (int, map[string]any) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/ext/settings", strings.NewReader(body))
		srv.extSaveSettings(w, r)
		var got map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response %q: %v", w.Body.String(), err)
		}
		return w.Code, got
	}

	code, got := post(`{"trigger":"/ai","other_trigger_enabled":true,"other_trigger":"/wt","footer":"done"}`)
	if code != http.StatusOK || got["other_trigger_enabled"] != true || got["other_trigger"] != "/wt" {
		t.Fatalf("save settings = %d %+v", code, got)
	}
	sp.flush()
	loaded, err := loadState(sp.db)
	if err != nil {
		t.Fatal(err)
	}
	if !loaded.Settings.ExtOtherTriggerEnabled || loaded.Settings.ExtOtherTrigger != "/wt" || loaded.Settings.ExtFooter != "done" {
		t.Fatalf("settings did not survive reload: %+v", loaded.Settings)
	}

	for _, body := range []string{
		`{"other_trigger":"/ai"}`,
		`{"other_trigger":"/AI:other"}`,
		`{"other_trigger":"/ai：other"}`,
		`{"other_trigger":"two words"}`,
		`{"trigger":"/wt"}`,
	} {
		if code, got := post(body); code != http.StatusBadRequest || got["error"] == "" {
			t.Errorf("invalid settings %s = %d %+v", body, code, got)
		}
	}
	if sp.st.Settings.ExtTrigger != "/ai" || sp.st.Settings.ExtOtherTrigger != "/wt" || !sp.st.Settings.ExtOtherTriggerEnabled {
		t.Fatalf("a rejected update partially changed settings: %+v", sp.st.Settings)
	}

	if code, got := post(`{"other_trigger_enabled":false,"other_trigger":"/ai"}`); code != http.StatusOK || got["other_trigger_enabled"] != false {
		t.Fatalf("disabling the feature must restore legacy settings behavior: %d %+v", code, got)
	}
	if code, _ := post(`{"other_trigger_enabled":true}`); code != http.StatusBadRequest {
		t.Fatalf("enabling an already conflicting word = %d, want 400", code)
	}
	if code, got := post(`{"other_trigger_enabled":true,"other_trigger":"/aiq"}`); code != http.StatusOK || got["other_trigger_enabled"] != true {
		t.Fatalf("save a safe word before enabling = %d %+v", code, got)
	}
	if code, _ := post(`{"trigger":"/aiq","other_trigger":""}`); code != http.StatusBadRequest {
		t.Fatalf("default other word conflicting with the main word = %d, want 400", code)
	}
}

func TestLarkxReplySettingsSentToAdapter(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	sp.mu.Lock()
	sp.st.Settings.ExtTrigger = "/ai"
	sp.st.Settings.ExtOtherTriggerEnabled = true
	sp.st.Settings.ExtOtherTrigger = "/wt"
	sp.st.Settings.ExtWorkingReaction = "DONE"
	sp.mu.Unlock()

	man := fakeManifest(larkxID, "receive")
	man.Contributes.Connector.Capabilities = append(man.Contributes.Connector.Capabilities, capWorking)
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	local := extproto.NewPeer(left, left, "hub", nil, nil)
	type call struct {
		method string
		args   extproto.ChannelSettings
	}
	calls := make(chan call, 1)
	remote := extproto.NewPeer(right, right, "larkx", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		var args extproto.ChannelSettings
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, err
		}
		calls <- call{method: method, args: args}
		return map[string]any{}, nil
	}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	go local.Serve(ctx)
	go remote.Serve(ctx)
	r := &extRun{h: h, man: man, peer: local, proc: extProcState{State: extRunning}}
	r.sendSettings(ctx)
	select {
	case got := <-calls:
		if got.method != extproto.MChannelSettings || got.args.Trigger != "/ai" ||
			!got.args.OtherTriggerEnabled || got.args.OtherTrigger != "/wt" || got.args.WorkingReaction != "DONE" {
			t.Fatalf("adapter settings = %+v %+v", got.method, got.args)
		}
	case <-ctx.Done():
		t.Fatal("adapter did not receive channel.settings")
	}
}

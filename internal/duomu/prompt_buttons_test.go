package duomu

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPromptButtonsEnablementAndAsideIsolation(t *testing.T) {
	s, _ := newHandoverTestEnv(t)
	s.ext = newExtHost(s, s.sup, s.home)

	assertEnabled := func(want bool) {
		t.Helper()
		if v := s.ext.view(featurePromptButtons); v.Manifest == nil || v.Setting.Enabled != want {
			t.Fatalf("extension enabled = %v, want %v", v.Setting.Enabled, want)
		}
		if s.superStateSnapshot(false, false, nil).PromptButtons != want ||
			s.superCompactState(false).PromptButtons != want {
			t.Fatalf("extension snapshot should report enabled = %v", want)
		}
	}
	preview := func(body string, want int) {
		t.Helper()
		reply := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/api/super/aside", strings.NewReader(body))
		s.superAside(reply, req)
		if reply.Code != want {
			t.Fatalf("aside status = %d, want %d, body = %s", reply.Code, want, reply.Body)
		}
	}
	toggle := func(body string) {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/ext/prompt-buttons", strings.NewReader(body))
		req.SetPathValue("id", featurePromptButtons)
		reply := httptest.NewRecorder()
		s.extConfigure(reply, req)
		if reply.Code != http.StatusOK {
			t.Fatalf("toggle status = %d, body = %s", reply.Code, reply.Body)
		}
	}

	assertEnabled(true)
	toggle(`{"enabled":false}`)
	s.ext = newExtHost(s, s.sup, s.home)
	assertEnabled(false)
	preview(`{"preview":true,"quote":"方案甲和乙","question":"对比方案"}`, http.StatusForbidden)
	preview(`{"quote":"","question":"侧边聊天"}`, http.StatusBadRequest)
	toggle(`{"enabled":true}`)
	assertEnabled(true)

	fakeAsideBin(t, `cat >/dev/null; echo '{"result":"| 维度 | 方案甲 |"}'`)
	before := len(s.sup.st.Entries)
	preview(`{"preview":true,"quote":"方案甲和乙","question":"对比方案"}`, http.StatusOK)
	if len(s.sup.st.Entries) != before {
		t.Fatal("preview added to the main transcript")
	}
}

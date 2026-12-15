package duomu

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExtBotProfileUpload(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	h.mu.Lock()
	m := h.cat["fake"]
	m.Contributes.Connector.Capabilities = append(m.Contributes.Connector.Capabilities, capBotProfile)
	h.mu.Unlock()

	submit := func(name, avatar string, want int) {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		if err := form.WriteField("name", name); err != nil {
			t.Fatal(err)
		}
		if avatar != "" {
			file, err := form.CreateFormFile("avatar", "profile.png")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(file, avatar); err != nil {
				t.Fatal(err)
			}
		}
		if err := form.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/ext/fake/bot-profile", &body)
		req.SetPathValue("id", "fake")
		req.Header.Set("Content-Type", form.FormDataContentType())
		res := httptest.NewRecorder()
		sp.s.extBotProfile(res, req)
		if res.Code != want {
			t.Fatalf("status = %d, want %d: %s", res.Code, want, res.Body)
		}
		if avatar == "unexpected" && strings.TrimSpace(res.Body.String()) != `{"error":"unexpected profile"}` {
			t.Fatalf("error includes a protocol code or lacks its message: %s", res.Body)
		}
	}

	submit("资料名称", "profile-image", http.StatusConflict)
	startExt(t, h, "fake")
	submit("", "", http.StatusBadRequest)
	submit("资料名称", strings.Repeat("x", maxBotAvatarBytes+1), http.StatusBadRequest)
	submit("资料名称", "unexpected", http.StatusBadRequest)
	submit(" 资料名称 ", "profile-image", http.StatusOK)
}

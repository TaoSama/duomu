package duomu

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFsCompleteReadErrorDoesNotExposeHostPath(t *testing.T) {
	tr := newFsCompleteTree(t)
	tr.write(t, "not-a-directory.txt", "content")
	rec := httptest.NewRecorder()
	fsTestServer(tr).fsComplete(rec, httptest.NewRequest(http.MethodGet, fsCompletePath+"?path=not-a-directory.txt", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if body := rec.Body.String(); strings.Contains(body, tr.anchor) || strings.Contains(body, "not-a-directory.txt") {
		t.Fatalf("internal error exposed host path: %s", body)
	}
	if !strings.Contains(rec.Body.String(), "文件读取失败") {
		t.Fatalf("missing stable user-facing error: %s", rec.Body.String())
	}
}

package duomu

import (
	"context"
	"net/url"
	"testing"
)

func TestCodeReadNeedsLocalConfiguration(t *testing.T) {
	r := newKBGroupReadRig(t, kbGroupAllows)
	for _, raw := range []string{"", "http://code.example.test", "https://user@code.example.test", "https://code.example.test/project", "https://code.example.test?x=1", "https://code.example.test/#fragment"} {
		t.Setenv(codeWebEnv, raw)
		if codeWebURL() != "" {
			t.Errorf("accepted %q", raw)
		}
		r.read(url.Values{"repo": {"group/app"}})
	}
	t.Setenv(codeWebEnv, "https://code.example.test/")
	if got := codeWebURL(); got != "https://code.example.test/" {
		t.Fatalf("repository URL = %q", got)
	}
	for _, command := range []string{"", "reader --flag", "../reader"} {
		t.Setenv(codeCLIEnv, command)
		r.read(url.Values{"repo": {"group/app"}})
	}
	if len(*r.reads) != 0 {
		t.Fatalf("unconfigured read: %q", *r.reads)
	}
}

func TestCodeReaderNodeUsesLocalCommandOnly(t *testing.T) {
	t.Setenv(codeWebEnv, "")
	t.Setenv(codeCLIEnv, "example-reader")
	var calls int
	s := &Server{codeReadRun: func(context.Context, []string) ([]byte, error) {
		calls++
		return nil, nil
	}}
	if _, err := s.localCodeRead(t.Context(), []string{"repo", "list"}); err != nil || calls != 1 {
		t.Fatalf("local reader: calls=%d err=%v", calls, err)
	}
}

func TestCodeReadRejectsPartialAndUnknownFiles(t *testing.T) {
	for _, f := range []codeEntry{
		{Type: codeEntryFile, Truncated: true, Content: "part"},
		{Type: codeEntryFile, Encoding: "unknown", Content: "part"},
		{Type: "unknown", Content: "part"},
	} {
		if text, err := f.text(); err == nil || text != "" {
			t.Errorf("file %+v returned %q, %v", f, text, err)
		}
	}
}

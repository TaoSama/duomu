package duomu

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// localPath is where a release's binary can be put beforehand.
func (p *packageTarget) localPath(t *testing.T) string {
	t.Helper()
	path := filepath.Join(p.home, "incoming", "duomu-"+runtime.GOOS+"-"+runtime.GOARCH)
	must(t, os.MkdirAll(filepath.Dir(path), 0o700))
	return path
}

func TestUpdateUsesTheLocalPackage(t *testing.T) {
	p, data := packageTargets(t)[0], packagePayload(t)
	p.publish(data)
	local := p.localPath(t)
	must(t, os.WriteFile(local, data, 0o600))
	said := captureUsageLogs(t)
	must(t, p.fetch(t.Context()))
	p.check(t, data)
	if !strings.Contains(said.String(), "v2026.1216.99 comes from the local package "+local) {
		t.Errorf("the log does not say so: %s", said.String())
	}
	if n := p.host.requests.Load(); n != 0 {
		t.Errorf("%d downloads", n)
	}
	if _, err := os.Stat(local); !os.IsNotExist(err) {
		t.Errorf("the used package is still there: %v", err)
	}
}

// Whatever else is there is removed, and the release is downloaded as ever.
func TestUpdateRefusesAWrongLocalPackage(t *testing.T) {
	p, data := packageTargets(t)[0], packagePayload(t)
	p.publish(data)
	changed := bytes.Clone(data)
	changed[len(changed)-1] ^= 1
	content := func(b []byte) func(string) {
		return func(path string) { must(t, os.WriteFile(path, b, 0o600)) }
	}
	for name, put := range map[string]func(path string){
		"none":        func(string) {},
		"changed":     content(changed),
		"cut off":     content(data[:len(data)/2]),
		"longer":      content(append(bytes.Clone(data), "more"...)),
		"old version": content([]byte("#!/bin/sh\necho duomu v2026.1216.98\n")),
		"link": func(path string) {
			good := filepath.Join(t.TempDir(), "good")
			must(t, os.WriteFile(good, data, 0o600))
			must(t, os.Symlink(good, path))
		},
		"too large": func(path string) {
			content(data)(path)
			must(t, os.Truncate(path, releaseAssetMost+1))
		},
	} {
		t.Run(name, func(t *testing.T) {
			p.host.reset()
			local := p.localPath(t)
			put(local)
			must(t, p.fetch(t.Context()))
			p.check(t, data)
			if n := p.host.requests.Load(); n != 1 {
				t.Errorf("%d downloads", n)
			}
			if _, err := os.Lstat(local); !os.IsNotExist(err) {
				t.Errorf("still there: %v", err)
			}
		})
	}
}

// The release's own checksum decides; without a proper one nothing is used.
func TestUpdateLocalPackageNeedsTheReleaseDigest(t *testing.T) {
	p, data := packageTargets(t)[0], packagePayload(t)
	p.publish(data)
	p.digest("NOT_A_VALID_SHA256")
	must(t, os.WriteFile(p.localPath(t), data, 0o600))
	if err := p.fetch(t.Context()); err == nil {
		t.Error("installed")
	}
	p.check(t, nil)
}

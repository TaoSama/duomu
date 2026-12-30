package duomu

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"
)

const shellBundleLimit = 384 << 10

var (
	bundleTag    = regexp.MustCompile(`^(?:<script src="/([a-z0-9_-]+\.js)"></script>|<link rel="stylesheet" href="/([a-z0-9_-]+\.css)">)$`)
	scopedScript = regexp.MustCompile(`^(?:(?://[^\n]*\n|(?s:/\*.*?\*/))\s*)*(?:duomuApp\.register\(|\(\(\) => \{)`)
)

func bundleSource(fsys fs.FS, name string) []byte {
	// Shared design tokens are also used by standalone pages.
	if name == "app.css" || name == "skins.css" {
		return nil
	}
	source, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil
	}
	if strings.HasSuffix(name, ".js") {
		if !scopedScript.Match(bytes.TrimSpace(source)) || bytes.Contains(source, []byte("document.currentScript")) {
			return nil
		}
	} else {
		lower := bytes.ToLower(source)
		for _, rule := range []string{"@import", "@charset", "@namespace"} {
			if bytes.Contains(lower, []byte(rule)) {
				return nil
			}
		}
	}
	return source
}

// Only adjacent plain tags at the root can share a bundle. This preserves
// execution order, stylesheet attributes and the base URL of relative assets.
func bundleWebShell(fsys fs.FS, page []byte) ([]byte, map[string][]byte) {
	type asset struct {
		line, source []byte
	}
	var out bytes.Buffer
	bundles := make(map[string][]byte)
	var group []asset
	var ext string
	var size int
	flush := func() {
		if len(group) == 1 {
			out.Write(group[0].line)
		}
		if len(group) > 1 {
			var body bytes.Buffer
			for i, file := range group {
				if i > 0 && ext == ".js" {
					body.WriteString(";\n")
				}
				body.Write(file.source)
				body.WriteByte('\n')
			}
			sum := sha256.Sum256(body.Bytes())
			name := "_shell-" + hex.EncodeToString(sum[:16]) + ext
			bundles[name] = body.Bytes()
			if ext == ".js" {
				out.WriteString(`<script src="/` + name + `"></script>` + "\n")
			} else {
				out.WriteString(`  <link rel="stylesheet" href="/` + name + `">` + "\n")
			}
		}
		group, size = group[:0], 0
	}
	for _, line := range bytes.SplitAfter(page, []byte("\n")) {
		tag := bundleTag.FindSubmatch(bytes.TrimSpace(line))
		if tag != nil {
			name := string(tag[1]) + string(tag[2])
			if source := bundleSource(fsys, name); len(source) > 0 {
				suffix := path.Ext(name)
				if suffix != ext || size+len(source) > shellBundleLimit {
					flush()
				}
				ext = suffix
				size += len(source)
				group = append(group, asset{line, source})
				continue
			}
		}
		flush()
		out.Write(line)
	}
	flush()
	return out.Bytes(), bundles
}

// prioritizeScripts asks for the page's scripts together with its stylesheets.
// Chrome otherwise holds back scripts at the end of the body until the head's
// stylesheets arrive, which costs a cold open one more round trip.
func prioritizeScripts(page []byte) []byte {
	return bytes.ReplaceAll(page, []byte(`<script src="/`), []byte(`<script fetchpriority="high" src="/`))
}

func serveWebBundle(w http.ResponseWriter, r *http.Request, name string, body []byte) {
	w.Header().Set("Content-Type", mime.TypeByExtension(path.Ext(name)))
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("ETag", `"`+name+`"`)
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(body))
}

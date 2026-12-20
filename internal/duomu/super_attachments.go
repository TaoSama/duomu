package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Files added in Collie's chat are saved on the computer Collie itself runs
// on, so it reads them directly. When it hands their paths to a worker on
// another computer, the hub copies them there and rewrites the paths.

// Below the CLI's 30s request timeout, so a slow copy keeps the original path.
const workerUploadCopyTimeout = 15 * time.Second

// uploadPathRe matches a file newUpload made: <any>/uploads/<day>/<token>-<name>.
var uploadPathRe = regexp.MustCompile(`/[^\s"'<>()\[\]` + "`" + `]*?/uploads/[0-9]{8}/[0-9a-f]{6}-[\p{L}\p{N}._-]*[\p{L}\p{N}_]`)

// localizeUploads copies the uploads named in text from the Router's computer
// (or from the hub when the file lives in the hub's uploads folder) to machine
// ("" = the hub) and returns text with their paths there. A path that can't be
// copied (e.g. already on machine) stays as it is.
func (s *Server) localizeUploads(ctx context.Context, machine, text string) string {
	return s.localizeUploadsFrom(ctx, s.sup.routerOn(), machine, text)
}

// localizeUploadsFrom copies the uploads named in text to dst ("" = the hub)
// and returns text with their paths there. A path that lives in this hub's
// local uploads folder is always sourced from the hub ("") regardless of
// defaultSrc; other paths are copied from defaultSrc.
func (s *Server) localizeUploadsFrom(ctx context.Context, defaultSrc, dst, text string) string {
	if defaultSrc == "" && dst == "" {
		return text
	}
	paths := uploadPathRe.FindAllString(text, -1)
	if len(paths) == 0 {
		return text
	}
	ctx, cancel := context.WithTimeout(ctx, workerUploadCopyTimeout)
	defer cancel()
	copied := map[string]string{}
	for _, p := range paths {
		if _, done := copied[p]; done {
			continue
		}
		if filepath.Clean(p) != p {
			copied[p] = p
			continue
		}
		pathSrc := defaultSrc
		if _, ok := hubUploadPath(p); ok {
			pathSrc = ""
		}
		if pathSrc == dst {
			copied[p] = p
			continue
		}
		to, err := s.copyUpload(ctx, pathSrc, dst, p)
		if err != nil {
			log.Printf("copy upload %s from %q to %q: %v", p, pathSrc, dst, err)
			to = p
		}
		copied[p] = to
	}
	return uploadPathRe.ReplaceAllStringFunc(text, func(p string) string { return copied[p] })
}

// copyUpload copies an upload from computer src to a new upload on dst
// ("" = the hub) and returns the new path.
func (s *Server) copyUpload(ctx context.Context, src, dst, p string) (string, error) {
	var body io.ReadCloser
	if src == "" {
		local, ok := hubUploadPath(p)
		if !ok {
			return "", fmt.Errorf("not an upload on the hub")
		}
		f, err := os.Open(local)
		if err != nil {
			return "", err
		}
		body = f
	} else {
		client, err := s.herdr.Client(src)
		if err != nil {
			return "", err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://node/api/file?download=1&uploads=1&path="+url.QueryEscape(p), nil)
		if err != nil {
			return "", err
		}
		resp, err := client.Do(req)
		if err != nil {
			return "", err
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return "", fmt.Errorf("read on %s: %s", src, resp.Status)
		}
		body = resp.Body
	}
	defer body.Close()
	// One byte over the limit makes a too-big file fail instead of arriving cut.
	in := io.LimitReader(body, maxUpload+1)
	name := filepath.Base(p)
	if dst == "" {
		f, err := newUpload(name)
		if err != nil {
			return "", err
		}
		n, err := io.Copy(f, in)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil && n > maxUpload {
			err = fmt.Errorf("larger than %d bytes", maxUpload)
		}
		if err != nil {
			os.Remove(f.Name())
			return "", err
		}
		return f.Name(), nil
	}
	client, err := s.herdr.Client(dst)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://node/api/uploads?name="+url.QueryEscape(name), in)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("upload on %s: %s %s", dst, resp.Status, strings.TrimSpace(nodeErrorBody(resp, 512)))
	}
	var out struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if out.Path == "" {
		return "", fmt.Errorf("upload on %s returned no path", dst)
	}
	return out.Path, nil
}

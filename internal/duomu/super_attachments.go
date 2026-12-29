package duomu

import (
	"context"
	"encoding/json"
	"errors"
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

// Files added in Duomu's chat are saved on the computer Duomu itself runs
// on, so it reads them directly. When it hands their paths to a worker on
// another computer, the hub copies them there and rewrites the paths.

// Bounds single-shot legacy copies; chunked copies time out per chunk instead.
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

func nodeXferDo(client *http.Client) func(context.Context, string, string, io.Reader, int64, map[string]string) (*http.Response, error) {
	return func(ctx context.Context, method, path string, body io.Reader, size int64, headers map[string]string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, "http://node"+path, body)
		if err != nil {
			return nil, err
		}
		if size >= 0 {
			req.ContentLength = size
		}
		req.Header.Set(xferOwnerHeader, "internal:hub-copy")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		return client.Do(req)
	}
}

func legacyPushUploadToNode(ctx context.Context, client *http.Client, dst, name string, r io.Reader, size int64) (string, error) {
	callCtx, cancel := context.WithTimeout(ctx, workerUploadCopyTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, "http://node/api/uploads?name="+url.QueryEscape(name), io.LimitReader(r, maxUpload+1))
	if err != nil {
		return "", err
	}
	if size >= 0 && size <= maxUpload {
		req.ContentLength = size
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

func pushLocalFileToNode(ctx context.Context, client *http.Client, dst, filePath, name, sha string, size int64) (string, error) {
	if size > xferDirectUploadMax {
		pushClient := xferPushClient{
			do:     nodeXferDo(client),
			prefix: uploadXferPath,
		}
		res, err := pushClient.pushFile(ctx, filePath, "", name, sha)
		if err == nil {
			if outPath, ok := res["path"].(string); ok && outPath != "" {
				return outPath, nil
			}
			return "", fmt.Errorf("upload on %s returned no path", dst)
		}
		if !errors.Is(err, errXferUnsupported) {
			return "", err
		}
		// Old node without chunked upload route: fall back if within legacy limit.
		if size > maxUpload {
			return "", fmt.Errorf("upload on %s: file (%d bytes) exceeds legacy node limit (%d bytes)", dst, size, maxUpload)
		}
	}
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return legacyPushUploadToNode(ctx, client, dst, name, f, size)
}

// copyUpload copies an upload from computer src to a new upload on dst
// ("" = the hub) and returns the new path. Files larger than xferChunk use
// resumable Range pulls and chunked pushes with automatic fallback for older
// nodes; small files use the single-request fast path.
func (s *Server) copyUpload(ctx context.Context, src, dst, p string) (string, error) {
	name := filepath.Base(p)
	if src == "" {
		local, ok := hubUploadPath(p)
		if !ok {
			return "", fmt.Errorf("not an upload on the hub")
		}
		fi, err := os.Stat(local)
		if err != nil {
			return "", err
		}
		if fi.Size() > xferUploadMax {
			return "", fmt.Errorf("larger than %d bytes", xferUploadMax)
		}
		client, err := s.herdr.Client(dst)
		if err != nil {
			return "", err
		}
		return pushLocalFileToNode(ctx, client, dst, local, name, "", fi.Size())
	}

	srcClient, err := s.herdr.Client(src)
	if err != nil {
		return "", err
	}
	stageDir, err := filepath.Abs(filepath.Join(collieDir(), ".xfer", "copy"))
	if err != nil {
		return "", err
	}
	pullURL := "http://node/api/file?download=1&uploads=1&path=" + url.QueryEscape(p)
	pullPartPath, _ := xferPullKeys(stageDir, "copy:"+src, pullURL)
	pullID := strings.TrimSuffix(filepath.Base(pullPartPath), ".part")
	releaseCopy, err := s.xferUploads.acquire(ctx, stageDir+"\x00"+pullID)
	if err != nil {
		return "", err
	}
	defer releaseCopy()

	partPath, size, sha, err := xferPullToFileManaged(ctx, &s.xferUploads, srcClient, pullURL, stageDir, "copy:"+src, xferUploadMax)
	if err != nil {
		return "", err
	}
	if dst == "" {
		dstPath, err := publishStagedUpload(partPath, name)
		if err != nil {
			_ = os.Remove(partPath)
			return "", err
		}
		return dstPath, nil
	}
	dstClient, err := s.herdr.Client(dst)
	if err != nil {
		_ = os.Remove(partPath)
		return "", err
	}
	outPath, err := pushLocalFileToNode(ctx, dstClient, dst, partPath, name, sha, size)
	if err != nil {
		return "", err
	}
	_ = os.Remove(partPath)
	return outPath, nil
}

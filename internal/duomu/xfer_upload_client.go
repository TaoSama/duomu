package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
)

// xferPushClient drives the chunked upload protocol from Go callers (CLI
// reply-files and inter-node copyUpload).
type xferPushClient struct {
	do     func(ctx context.Context, method, path string, body io.Reader, size int64, headers map[string]string) (*http.Response, error)
	prefix string // e.g. "/api/uploads/xfer/" or "/api/super/reply-files/xfer/"
	query  string // optional query string (without leading ?)
}

func (c xferPushClient) endpoint(sub, extraQuery string) string {
	u := c.prefix + sub
	q := c.query
	if extraQuery != "" {
		if q != "" {
			q += "&" + extraQuery
		} else {
			q = extraQuery
		}
	}
	if q != "" {
		u += "?" + q
	}
	return u
}

func isXferMissingRoute(resp *http.Response) bool {
	return (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed) &&
		!strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json")
}

func isXferSessionGone(resp *http.Response) bool {
	return resp.StatusCode == http.StatusNotFound &&
		strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json")
}

func isXferRetryableStatus(code int) bool {
	return code == http.StatusBadGateway ||
		code == http.StatusServiceUnavailable ||
		code == http.StatusGatewayTimeout ||
		(code >= 520 && code <= 530) ||
		code == http.StatusRequestTimeout ||
		code == http.StatusTooManyRequests
}

var errXferSessionRestart = errors.New("upload session missing on server, restarting")

func (c xferPushClient) pushFile(ctx context.Context, filePath, key, name, sha string) (map[string]any, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := fi.Size()
	if sha == "" {
		sha, err = xferDigest(ctx, f)
		if err != nil {
			return nil, err
		}
	}
	if key == "" {
		key = sha
	}

	// If a Hub failover or staging expiry removes the in-progress session on
	// the server mid-upload, recreate it cleanly and restart from byte 0.
	for restart := range 3 {
		res, err := c.pushFileOnce(ctx, f, size, key, name, sha)
		if err == nil {
			return res, nil
		}
		if errors.Is(err, errXferSessionRestart) && restart < 2 {
			continue
		}
		return nil, err
	}
	return nil, errXferSessionRestart
}

func (c xferPushClient) pushFileOnce(ctx context.Context, f *os.File, size int64, key, name, sha string) (map[string]any, error) {
	var sess struct {
		ID        string         `json:"id"`
		Offset    int64          `json:"offset"`
		ChunkSize int64          `json:"chunk_size"`
		Committed bool           `json:"committed"`
		Result    map[string]any `json:"result"`
	}
	createPayload, err := json.Marshal(map[string]any{
		"key":    key,
		"name":   name,
		"size":   size,
		"sha256": sha,
	})
	if err != nil {
		return nil, err
	}
	err = xferRetry(ctx, func(attemptCtx context.Context) error {
		resp, err := c.do(attemptCtx, http.MethodPost, c.endpoint("sessions", ""), bytes.NewReader(createPayload), int64(len(createPayload)), map[string]string{
			"Content-Type": "application/json",
		})
		if err != nil {
			return &xferNetworkError{err}
		}
		defer resp.Body.Close()
		if isXferMissingRoute(resp) {
			return errXferUnsupported
		}
		if resp.StatusCode != http.StatusOK {
			err := fmt.Errorf("create upload session: %s %s", resp.Status, strings.TrimSpace(nodeErrorBody(resp, 512)))
			if isXferRetryableStatus(resp.StatusCode) {
				return &xferNetworkError{err}
			}
			return err
		}
		return json.NewDecoder(resp.Body).Decode(&sess)
	})
	if err != nil {
		return nil, err
	}
	if sess.Committed && sess.Result != nil {
		return sess.Result, nil
	}
	if sess.ID == "" {
		return nil, errors.New("server returned empty upload session id")
	}

	off := sess.Offset
	resets := 0
	for off < size {
		n := min(int64(xferChunk), size-off)
		var nextOff int64
		err := xferRetry(ctx, func(attemptCtx context.Context) error {
			sum, err := xferDigest(attemptCtx, io.NewSectionReader(f, off, n))
			if err != nil {
				return err
			}
			resp, err := c.do(attemptCtx, http.MethodPut, c.endpoint("sessions/"+sess.ID, "offset="+strconv.FormatInt(off, 10)),
				io.NewSectionReader(f, off, n), n, map[string]string{
					"Content-Type": "application/octet-stream",
					xferHashHeader: sum,
				})
			if err != nil {
				return &xferNetworkError{err}
			}
			defer resp.Body.Close()
			if isXferSessionGone(resp) {
				return errXferSessionRestart
			}
			if resp.StatusCode == http.StatusOK {
				var out struct {
					Offset int64 `json:"offset"`
				}
				if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
					return &xferNetworkError{err}
				}
				nextOff = out.Offset
				return nil
			}
			if resp.StatusCode == http.StatusConflict {
				var out struct {
					ExpectedOffset *int64         `json:"expected_offset"`
					Committed      bool           `json:"committed"`
					Result         map[string]any `json:"result"`
				}
				if json.NewDecoder(resp.Body).Decode(&out) == nil {
					if out.Committed && out.Result != nil {
						sess.Committed = true
						sess.Result = out.Result
						nextOff = size
						return nil
					}
					if out.ExpectedOffset != nil {
						nextOff = *out.ExpectedOffset
						return nil
					}
				}
			}
			errMsg := strings.TrimSpace(nodeErrorBody(resp, 512))
			httpErr := fmt.Errorf("upload chunk at %d: %s %s", off, resp.Status, errMsg)
			if resp.StatusCode == http.StatusUnprocessableEntity || isXferRetryableStatus(resp.StatusCode) {
				return &xferNetworkError{httpErr}
			}
			return httpErr
		})
		if err != nil {
			return nil, err
		}
		if sess.Committed && sess.Result != nil {
			return sess.Result, nil
		}
		if nextOff <= off {
			resets++
			if resets > 3 {
				return nil, fmt.Errorf("upload stalled at offset %d", off)
			}
		} else {
			resets = 0
		}
		off = nextOff
	}

	commitPayload, err := json.Marshal(map[string]any{"sha256": sha})
	if err != nil {
		return nil, err
	}
	var result map[string]any
	err = xferRetry(ctx, func(attemptCtx context.Context) error {
		resp, err := c.do(attemptCtx, http.MethodPost, c.endpoint("sessions/"+sess.ID+"/commit", ""), bytes.NewReader(commitPayload), int64(len(commitPayload)), map[string]string{
			"Content-Type": "application/json",
		})
		if err != nil {
			return &xferNetworkError{err}
		}
		defer resp.Body.Close()
		if isXferSessionGone(resp) {
			return errXferSessionRestart
		}
		if resp.StatusCode != http.StatusOK {
			err := fmt.Errorf("commit upload: %s %s", resp.Status, strings.TrimSpace(nodeErrorBody(resp, 512)))
			if isXferRetryableStatus(resp.StatusCode) {
				return &xferNetworkError{err}
			}
			return err
		}
		return json.NewDecoder(resp.Body).Decode(&result)
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

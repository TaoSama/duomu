package duomu

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var (
	marketAPI = "https://api.github.com"
	marketRaw = "https://raw.githubusercontent.com"
	marketWeb = "https://github.com"
)

type marketFetchResult struct {
	body           []byte
	etag           string
	statusCode     int
	notModified    bool
	rateLimited    bool
	rateLimitReset time.Time
}

func marketRepoPath(repo string) string {
	owner, name, _ := strings.Cut(marketRepoName(repo), "/")
	return url.PathEscape(owner) + "/" + url.PathEscape(name)
}

func marketGET(ctx context.Context, endpoint, accept, token string, maxBytes int64) ([]byte, error) {
	result, err := marketGETConditional(ctx, endpoint, accept, token, maxBytes, "")
	return result.body, err
}

func marketGETConditional(ctx context.Context, endpoint, accept, token string, maxBytes int64, ifNoneMatch string) (marketFetchResult, error) {
	var b bytes.Buffer
	result, err := marketGETTo(ctx, endpoint, accept, token, maxBytes, ifNoneMatch, &b)
	result.body = b.Bytes()
	return result, err
}

func marketGETTo(ctx context.Context, endpoint, accept, token string, maxBytes int64, ifNoneMatch string, dst io.Writer) (marketFetchResult, error) {
	ctx, cancel := context.WithTimeout(ctx, marketWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return marketFetchResult{}, err
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return marketFetchResult{}, err
	}
	defer resp.Body.Close()
	result := marketFetchResult{etag: resp.Header.Get("ETag"), statusCode: resp.StatusCode}
	if resp.StatusCode == http.StatusNotModified {
		result.notModified = true
		return result, nil
	}
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		result.rateLimited = resp.Header.Get("X-RateLimit-Remaining") == "0"
		if reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil && reset > 0 {
			result.rateLimitReset = time.Unix(reset, 0)
		}
	}
	if resp.StatusCode != http.StatusOK {
		return result, marketHTTPError(resp, token == "")
	}
	n, err := io.Copy(dst, io.LimitReader(resp.Body, maxBytes+1))
	if err == nil && n > maxBytes {
		err = fmt.Errorf("超过 %d 字节", maxBytes)
	}
	return result, err
}

func marketHTTPError(resp *http.Response, anonymous bool) error {
	switch resp.StatusCode {
	case http.StatusForbidden, http.StatusTooManyRequests:
		if anonymous && resp.Header.Get("X-RateLimit-Remaining") == "0" {
			reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64)
			if err == nil && reset > 0 {
				return fmt.Errorf("GitHub 匿名额度用完，约 %s 恢复（hub 时间）", time.Unix(reset, 0).Format("15:04"))
			}
			return fmt.Errorf("GitHub 匿名额度用完，请稍后重试")
		}
	case http.StatusNotFound, http.StatusUnauthorized:
		return fmt.Errorf("%s（私有仓库要填 token）", resp.Status)
	}
	return fmt.Errorf("%s", resp.Status)
}

package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// handoverNodePost calls a JSON endpoint on a remote node through its tunnel.
// It returns the HTTP status and decoded JSON body (IDs suffixed by the
// caller when needed). A missing route on an old node is reported as an
// upgrade requirement instead of a generic failure.
func (s *Server) handoverNodePost(ctx context.Context, machine, path string, body any) (int, map[string]any, *handoverError) {
	client, err := s.herdr.Client(machine)
	if err != nil {
		return 0, nil, &handoverError{status: http.StatusServiceUnavailable, code: handoverCodeTargetOffline, msg: "这台电脑现在不在线（" + machine + "）"}
	}
	var raw []byte
	if body != nil {
		raw, err = json.Marshal(body)
		if err != nil {
			return 0, nil, &handoverError{status: http.StatusInternalServerError, code: handoverCodeInternal, msg: err.Error()}
		}
	}
	reqCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, "http://node"+path, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, &handoverError{status: http.StatusInternalServerError, code: handoverCodeInternal, msg: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, &handoverError{status: http.StatusBadGateway, code: "node_unreachable", msg: "转发到 " + machine + " 失败：" + err.Error()}
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, nil, &handoverError{status: http.StatusBadGateway, code: handoverCodeNodeBadResponse,
			msg: "读取节点 " + machine + " 的响应失败：" + err.Error()}
	}
	if resp.StatusCode == http.StatusNotFound && strings.TrimSpace(string(b)) == "404 page not found" {
		return resp.StatusCode, nil, &handoverError{status: http.StatusBadGateway, code: handoverCodeNodeUpgrade,
			msg: "这台电脑上的 Duomu 版本过旧，不支持交接切换（" + machine + "），请先升级"}
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return resp.StatusCode, nil, &handoverError{status: http.StatusBadGateway, code: handoverCodeNodeBadResponse,
			msg: "节点 " + machine + " 返回了无法解析的响应：" + err.Error()}
	}
	return resp.StatusCode, out, nil
}

// launchHandoverRemote starts the target agent on a remote node, reusing the
// same checked-launch path selection as the hub's /api/agents forwarding.
func (s *Server) launchHandoverRemote(ctx context.Context, machine string, b agentLaunchRequest) (int, map[string]any, *handoverError) {
	path := "/api/agents"
	if checkedLaunchDir(true, b.Cwd) {
		path = nodeLaunchAgentPath
	}
	status, out, he := s.handoverNodePost(ctx, machine, path, b)
	if he != nil {
		return 0, nil, he
	}
	if out != nil {
		// The node answers bare IDs; the browser addresses them with the suffix.
		raw, err := json.Marshal(out)
		if err != nil {
			return status, nil, &handoverError{status: http.StatusBadGateway, code: handoverCodeNodeBadResponse, msg: err.Error()}
		}
		raw = suffixIDs(raw, machine)
		var suffixed map[string]any
		if err := json.Unmarshal(raw, &suffixed); err != nil {
			return status, nil, &handoverError{status: http.StatusBadGateway, code: handoverCodeNodeBadResponse, msg: "节点响应加后缀后解析失败：" + err.Error()}
		}
		out = suffixed
	}
	return status, out, nil
}

// stopRemoteExternal asks the source machine's node to run the same guarded
// interrupt/exit protection as a local external session.
func (s *Server) stopRemoteExternal(ctx context.Context, machine, localID string) *handoverError {
	path := "/api/handover/external/" + url.PathEscape(localID) + "/stop"
	status, out, he := s.handoverNodePost(ctx, machine, path, map[string]any{})
	if he != nil {
		return he
	}
	if status < 200 || status >= 300 {
		msg, _ := out["error"].(string)
		if msg == "" {
			msg = fmt.Sprintf("来源会话停止失败（HTTP %d）", status)
		}
		code, _ := out["error_code"].(string)
		if code == "" {
			code, _ = out["code"].(string)
		}
		return &handoverError{status: status, code: code, msg: msg}
	}
	return nil
}

// fetchRemoteHandoverMessages reads the bounded public transcript page from a
// node, walking backwards a few pages to recover the first human goal.
func (s *Server) fetchRemoteHandoverMessages(ctx context.Context, machine, kind, session, cwd string) (goal string, msgs []*Message, err error) {
	client, err := s.herdr.Client(machine)
	if err != nil {
		return "", nil, err
	}
	cursor := int64(0)
	for page := 0; page < handoverRemotePageLimit; page++ {
		q := url.Values{}
		q.Set("kind", kind)
		q.Set("session", session)
		if cwd != "" {
			q.Set("cwd", cwd)
		}
		if cursor > 0 {
			q.Set("before", strconv.FormatInt(cursor, 10))
		}
		reqCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "http://node/api/transcript?"+q.Encode(), nil)
		if err != nil {
			cancel()
			return "", nil, err
		}
		// Normal sessions must stay on the ordinary public view.
		setDualHeader(req.Header, endedTranscriptRoleHeader, endedTranscriptOrdinary)
		resp, err := client.Do(req)
		if err != nil {
			cancel()
			return "", nil, err
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			b, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			closeErr := resp.Body.Close()
			cancel()
			if readErr != nil {
				return "", nil, readErr
			}
			if closeErr != nil {
				return "", nil, closeErr
			}
			return "", nil, fmt.Errorf("节点 %s 转录读取失败（HTTP %d）: %s", machine, resp.StatusCode, clipRunes(strings.TrimSpace(string(b)), 512))
		}
		var pageOut transcriptPage
		decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&pageOut)
		closeErr := resp.Body.Close()
		cancel()
		if decodeErr != nil {
			return "", nil, decodeErr
		}
		if closeErr != nil {
			return "", nil, closeErr
		}
		if page == 0 {
			msgs = pageOut.Messages
		}
		if g := handoverGoalFromMessages(pageOut.Messages); g != "" {
			goal = g // older pages win as we walk back
		}
		if pageOut.Earlier == 0 || pageOut.Earlier == cursor {
			break
		}
		cursor = pageOut.Earlier
	}
	return goal, msgs, nil
}

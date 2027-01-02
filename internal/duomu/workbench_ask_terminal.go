package duomu

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
)

const (
	wbAskScrollbackKey         = "wb_private_scrollback:"
	nodeTerminalFallbackHeader = "X-Duomu-Terminal-Fallback"
)

func (s *Server) privateWorkbenchScrollback(ctx context.Context, id string) bool {
	curSup := s.currentSuper()
	if s.privateWorkbenchPane(id) {
		return true
	}
	if curSup == nil || s.currentSuper().db == nil {
		return false
	}
	var present int
	err := curSup.db.QueryRowContext(ctx, `SELECT 1 FROM kv WHERE k=?`, wbAskScrollbackKey+id).Scan(&present)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		log.Printf("check private scrollback: %T", err)
	}
	return !errors.Is(err, sql.ErrNoRows)
}

// The node does not own the Router's delivery state. Check terminal frames at
// the hub so a stream opened before delivery also stays private.
func (s *Server) filterNodeChatScrollback(ctx context.Context, body io.ReadCloser, id string) io.ReadCloser {
	return &nodeChatScrollback{
		ReadCloser: body, input: bufio.NewReader(body),
		private:    func() bool { return s.privateWorkbenchPane(id) },
		scrollback: func() bool { return s.privateWorkbenchScrollback(ctx, id) },
		present:    func(data []byte) ([]byte, error) { return s.attachApprovalOrigin(data, id, "approval_sig") },
	}
}

type nodeChatScrollback struct {
	io.ReadCloser
	input      *bufio.Reader
	private    func() bool
	scrollback func() bool
	present    func([]byte) ([]byte, error)
	output     []byte
}

func (r *nodeChatScrollback) Read(p []byte) (int, error) {
	for len(r.output) == 0 {
		line, err := r.input.ReadBytes('\n')
		if err != nil {
			return 0, err
		}
		logFrame := bytes.Equal(line, []byte("event: log\n"))
		if logFrame || bytes.Equal(line, []byte("event: live\n")) {
			// Check privacy after reading the complete frame, since delivery
			// can start while the proxy is waiting for the payload.
			data, err := r.input.ReadBytes('\n')
			if err != nil {
				return 0, err
			}
			end, err := r.input.ReadBytes('\n')
			if err != nil {
				return 0, err
			}
			if logFrame {
				if r.scrollback() {
					continue
				}
			} else if r.private() {
				var status struct {
					Status string `json:"status"`
				}
				if err := json.Unmarshal(bytes.TrimPrefix(data, []byte("data: ")), &status); err != nil {
					continue
				}
				body, err := json.Marshal(status)
				if err != nil {
					return 0, err
				}
				data = append(append([]byte("data: "), body...), '\n')
			} else if r.present != nil {
				data, err = r.present(bytes.TrimSuffix(bytes.TrimPrefix(data, []byte("data: ")), []byte("\n")))
				if err != nil {
					return 0, err
				}
				data = append(append([]byte("data: "), data...), '\n')
			}
			line = append(append(line, data...), end...)
		}
		r.output = line
	}
	n := copy(p, r.output)
	r.output = r.output[n:]
	return n, nil
}

package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
)

const (
	nodeStreamMarketGit = "market-git"
	nodeMarketGitHeader = "X-Duomu-Market-Git"
)

type marketGitResponse struct {
	Error string `json:"error,omitempty"`
	Size  int    `json:"size,omitempty"`
}

func (h *extHost) marketGitNode(machine string) (*Machine, error) {
	if h.s == nil || h.s.herdr == nil {
		return nil, errors.New("没有可用的 Git 拉取节点")
	}
	m, err := h.s.herdr.machine(machine)
	if err != nil {
		return nil, err
	}
	if m.marketGit == nil {
		return nil, errors.New("这台节点需要升级才支持 Git 拉取")
	}
	return m, nil
}

func (h *extHost) marketGitFetch(ctx context.Context, machine string, req marketGitRequest) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, marketWait)
	defer cancel()
	if err := req.validate(); err != nil {
		return nil, err
	}
	if machine == "" {
		return executeMarketGit(ctx, req)
	}
	m, err := h.marketGitNode(machine)
	if err != nil {
		return nil, err
	}
	c, err := m.marketGit(ctx)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	if err := json.NewEncoder(c).Encode(req); err != nil {
		return nil, err
	}
	r := bufio.NewReader(c)
	line, err := readLineConn(r)
	if err != nil {
		return nil, fmt.Errorf("读取 Git 节点响应：%w", err)
	}
	var reply marketGitResponse
	if err := json.Unmarshal([]byte(line), &reply); err != nil {
		return nil, errors.New("Git 节点响应无效")
	}
	if reply.Error != "" {
		return nil, errors.New(reply.Error)
	}
	if reply.Size <= 0 || reply.Size > req.limit() {
		return nil, errors.New("Git 节点响应大小无效")
	}
	b, err := io.ReadAll(io.LimitReader(r, int64(reply.Size)))
	if err != nil {
		return nil, err
	}
	if len(b) != reply.Size {
		return nil, io.ErrUnexpectedEOF
	}
	return b, nil
}

func serveMarketGit(ctx context.Context, c net.Conn) {
	defer c.Close()
	ctx, cancel := context.WithTimeout(ctx, marketWait)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()

	line, err := readLineConn(c)
	if err != nil {
		return
	}
	var req marketGitRequest
	reply := marketGitResponse{}
	var payload []byte
	if err := json.Unmarshal([]byte(line), &req); err != nil {
		reply.Error = "Git 节点请求无效"
	} else {
		// EOF or unexpected extra input cancels the single in-flight operation.
		go func() {
			var extra [1]byte
			_, _ = c.Read(extra[:])
			cancel()
		}()
		payload, err = executeMarketGit(ctx, req)
		if err != nil {
			reply.Error = err.Error()
		}
		reply.Size = len(payload)
	}
	if err := json.NewEncoder(c).Encode(reply); err != nil {
		return
	}
	if len(payload) > 0 {
		if _, err := c.Write(payload); err != nil && ctx.Err() == nil {
			log.Printf("ext: write Git node response: %v", err)
		}
	}
}

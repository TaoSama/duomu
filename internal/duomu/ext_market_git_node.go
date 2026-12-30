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
	"os"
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

func (h *extHost) marketGitFetch(ctx context.Context, machine string, req marketGitRequest, dst io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, marketWait)
	defer cancel()
	if err := req.validate(); err != nil {
		return err
	}
	if machine == "" {
		return executeMarketGit(ctx, req, dst)
	}
	m, err := h.marketGitNode(machine)
	if err != nil {
		return err
	}
	c, err := m.marketGit(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	if err := json.NewEncoder(c).Encode(req); err != nil {
		return err
	}
	r := bufio.NewReader(c)
	line, err := readLineConn(r)
	if err != nil {
		return fmt.Errorf("读取 Git 节点响应：%w", err)
	}
	var reply marketGitResponse
	if err := json.Unmarshal([]byte(line), &reply); err != nil {
		return errors.New("Git 节点响应无效")
	}
	if reply.Error != "" {
		return errors.New(reply.Error)
	}
	if reply.Size <= 0 || reply.Size > req.limit() {
		return errors.New("Git 节点响应大小无效")
	}
	_, err = io.CopyN(dst, r, int64(reply.Size))
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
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
	reply := func(r marketGitResponse) bool {
		return json.NewEncoder(c).Encode(r) == nil
	}
	var req marketGitRequest
	if err := json.Unmarshal([]byte(line), &req); err != nil {
		reply(marketGitResponse{Error: "Git 节点请求无效"})
		return
	}
	// EOF or unexpected extra input cancels the single in-flight operation.
	go func() {
		var extra [1]byte
		_, _ = c.Read(extra[:])
		cancel()
	}()
	// The size goes first, so the output is complete before any of it is sent.
	err = spoolPackage(collieDir(), func(w io.Writer) error {
		return executeMarketGit(ctx, req, w)
	}, func(f *os.File) error {
		fi, err := f.Stat()
		if err != nil {
			return err
		}
		if !reply(marketGitResponse{Size: int(fi.Size())}) {
			return nil
		}
		if _, err := io.Copy(c, f); err != nil && ctx.Err() == nil {
			log.Printf("ext: write Git node response: %v", err)
		}
		return nil
	})
	if err != nil {
		reply(marketGitResponse{Error: err.Error()})
	}
}

package duomu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

func (p *kbPlacement) nodeControl(ctx context.Context, machine, action string, epoch uint64, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	resp, err := p.nodeResponse(ctx, machine, http.MethodPost, action, epoch, body, "application/json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		_, err := io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return err
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

func (p *kbPlacement) nodeResponse(ctx context.Context, machine, method, action string, epoch uint64, body io.Reader, contentType string) (*http.Response, error) {
	client, err := p.client(machine)
	if err != nil {
		return nil, err
	}
	req, err := kbOwnerRequest(ctx, method, action, epoch, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := kbDoNode(client, req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		status := &nodeStatusError{Code: resp.StatusCode, msg: "知识库节点 " + action + " " + resp.Status}
		var failure struct {
			Issue string `json:"issue"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 1024)).Decode(&failure) == nil {
			for _, issue := range kbOwnerIssues {
				if issue.code == failure.Issue {
					return nil, errors.Join(status, issue)
				}
			}
		}
		return nil, status
	}
	return resp, nil
}

func kbDoNode(client *http.Client, req *http.Request) (*http.Response, error) {
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return noRedirect.Do(req)
}

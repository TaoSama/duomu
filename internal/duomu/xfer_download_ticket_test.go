package duomu

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestXferDownloadTicket_RemoteNodeForwarding(t *testing.T) {
	hubHome := t.TempDir()
	nodeHome := t.TempDir()
	bindXferTestHome(t, hubHome)

	remoteFile := filepath.Join(nodeHome, "remote-report.bin")
	payload, wantSHA := randomBytes(t, 128*1024+321)
	if err := os.WriteFile(remoteFile, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	type seenReq struct {
		method           string
		contentLength    int64
		contentType      string
		contentLengthHdr string
		transferEncoding []string
	}
	var seenMu sync.Mutex
	var lastNodeReq seenReq

	nodeSrv := &Server{home: nodeHome, dataDir: nodeHome, node: true}
	nodeMux := nodeSrv.NodeRoutes()
	nodeHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenMu.Lock()
		lastNodeReq = seenReq{
			method:           r.Method,
			contentLength:    r.ContentLength,
			contentType:      r.Header.Get("Content-Type"),
			contentLengthHdr: r.Header.Get("Content-Length"),
			transferEncoding: append([]string(nil), r.TransferEncoding...),
		}
		seenMu.Unlock()
		nodeMux.ServeHTTP(w, r)
	})
	herdr, machine := remoteNode(t, nil, nodeHandler, false)

	tokA := "dl-remote-tok-A-" + randomToken()[:16]
	tokB := "dl-remote-tok-B-" + randomToken()[:16]
	devA := &Device{ID: "devA", Kind: "browser", Name: "Browser A", Hash: hashToken(tokA)}
	devB := &Device{ID: "devB", Kind: "browser", Name: "Browser B", Hash: hashToken(tokB)}
	auth := &Auth{
		master:  "master-tok",
		devices: map[string]*Device{devA.Hash: devA, devB.Hash: devB},
		codes:   map[string]pairCode{},
	}
	hubSrv := &Server{token: "master-tok", home: hubHome, dataDir: hubHome, herdr: herdr, auths: auth}
	ts := httptest.NewServer(hubSrv.Routes())
	defer ts.Close()

	mintTicket := func(t *testing.T, bearer, filePath, machineID string) (string, string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"path": filePath, "machine": machineID})
		req, _ := http.NewRequest(http.MethodPost, ts.URL+downloadTicketMintPath, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("mint ticket status=%d body=%s", resp.StatusCode, raw)
		}
		var out struct {
			URL    string `json:"url"`
			Ticket string `json:"ticket"`
		}
		if err := json.Unmarshal(raw, &out); err != nil || out.URL == "" || out.Ticket == "" {
			t.Fatalf("mint ticket invalid response=%s err=%v", raw, err)
		}
		return out.URL, out.Ticket
	}
	proofFor := func(ticket, rawToken string) string {
		sum := downloadTicketProof(ticket, rawToken)
		return hex.EncodeToString(sum[:])
	}
	postTicketForm := func(t *testing.T, dlURL, proof string, chunked bool, extraHeaders map[string]string) (*http.Response, []byte) {
		t.Helper()
		form := url.Values{"proof": {proof}}.Encode()
		var body io.Reader = strings.NewReader(form)
		if chunked {
			body = io.NopCloser(strings.NewReader(form))
		}
		req, err := http.NewRequest(http.MethodPost, ts.URL+dlURL, body)
		if err != nil {
			t.Fatal(err)
		}
		if chunked {
			req.ContentLength = -1
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, b
	}

	t.Run("FormPOSTToRemoteNodeAndOneTimeUse", func(t *testing.T) {
		for _, chunked := range []bool{false, true} {
			dlURL, ticket := mintTicket(t, tokA, remoteFile, machine.ID)
			proof := proofFor(ticket, tokA)

			resp, body := postTicketForm(t, dlURL, proof, chunked, nil)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("form POST (chunked=%v) status=%d body=%q, want 200", chunked, resp.StatusCode, string(body))
			}
			gotSum := sha256.Sum256(body)
			if hex.EncodeToString(gotSum[:]) != wantSHA {
				t.Fatalf("form POST (chunked=%v) body sha mismatch: got len=%d", chunked, len(body))
			}
			if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, "remote-report.bin") {
				t.Fatalf("unexpected Content-Disposition: %q", cd)
			}
			seenMu.Lock()
			gotNode := lastNodeReq
			seenMu.Unlock()
			if gotNode.method != http.MethodGet || gotNode.contentLength != 0 || gotNode.contentType != "" || gotNode.contentLengthHdr != "" || len(gotNode.transferEncoding) != 0 {
				t.Fatalf("node received dirty forwarded request: %+v", gotNode)
			}

			// Ticket must be one-time only.
			resp2, _ := postTicketForm(t, dlURL, proof, false, nil)
			if resp2.StatusCode != http.StatusNotFound {
				t.Fatalf("reused form POST ticket status=%d, want 404", resp2.StatusCode)
			}
		}
	})

	t.Run("PlainGETToRemoteNodeAndOneTimeUse", func(t *testing.T) {
		dlURL, _ := mintTicket(t, tokA, remoteFile, machine.ID)

		req, _ := http.NewRequest(http.MethodGet, ts.URL+dlURL, nil)
		req.AddCookie(&http.Cookie{Name: cookieName, Value: tokA})
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET to remote node status=%d body=%q, want 200", resp.StatusCode, string(body))
		}
		gotSum := sha256.Sum256(body)
		if hex.EncodeToString(gotSum[:]) != wantSHA {
			t.Fatalf("GET body sha mismatch: got len=%d", len(body))
		}

		req2, _ := http.NewRequest(http.MethodGet, ts.URL+dlURL, nil)
		req2.AddCookie(&http.Cookie{Name: cookieName, Value: tokA})
		resp2, err := ts.Client().Do(req2)
		if err != nil {
			t.Fatal(err)
		}
		resp2.Body.Close()
		if resp2.StatusCode != http.StatusNotFound {
			t.Fatalf("reused GET ticket status=%d, want 404", resp2.StatusCode)
		}
	})

	t.Run("RangeResumeOnRemoteNode", func(t *testing.T) {
		dlURL, _ := mintTicket(t, tokA, remoteFile, machine.ID)

		// HEAD probe must not consume the ticket.
		headReq, _ := http.NewRequest(http.MethodHead, ts.URL+dlURL, nil)
		headReq.AddCookie(&http.Cookie{Name: cookieName, Value: tokA})
		headResp, err := ts.Client().Do(headReq)
		if err != nil {
			t.Fatal(err)
		}
		headResp.Body.Close()
		if headResp.StatusCode != http.StatusOK {
			t.Fatalf("HEAD to remote node status=%d, want 200", headResp.StatusCode)
		}

		// GET with Range streams 206 Partial Content from remote node.
		req, _ := http.NewRequest(http.MethodGet, ts.URL+dlURL, nil)
		req.AddCookie(&http.Cookie{Name: cookieName, Value: tokA})
		req.Header.Set("Range", "bytes=1024-2047")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		part, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusPartialContent {
			t.Fatalf("GET Range status=%d body=%q, want 206", resp.StatusCode, string(part))
		}
		wantCR := fmt.Sprintf("bytes 1024-2047/%d", len(payload))
		if cr := resp.Header.Get("Content-Range"); cr != wantCR {
			t.Fatalf("Content-Range=%q, want %q", cr, wantCR)
		}
		if !bytes.Equal(part, payload[1024:2048]) {
			t.Fatalf("GET Range bytes mismatch")
		}

		// Form POST with Range preserves Range header after POST->GET conversion.
		dlURL2, ticket2 := mintTicket(t, tokA, remoteFile, machine.ID)
		respPost, partPost := postTicketForm(t, dlURL2, proofFor(ticket2, tokA), false, map[string]string{
			"Range": "bytes=4096-8191",
		})
		if respPost.StatusCode != http.StatusPartialContent {
			t.Fatalf("POST Range status=%d body=%q, want 206", respPost.StatusCode, string(partPost))
		}
		if !bytes.Equal(partPost, payload[4096:8192]) {
			t.Fatalf("POST Range bytes mismatch")
		}
	})

	t.Run("AuthAndMethodFailuresDoNotConsumeTicket", func(t *testing.T) {
		dlURL, ticket := mintTicket(t, tokA, remoteFile, machine.ID)

		// Wrong proof -> 403, must not consume.
		respWrongProof, _ := postTicketForm(t, dlURL, strings.Repeat("0", 64), false, nil)
		if respWrongProof.StatusCode != http.StatusForbidden {
			t.Fatalf("wrong proof status=%d, want 403", respWrongProof.StatusCode)
		}

		// Another browser's Cookie -> 403, must not consume.
		reqB, _ := http.NewRequest(http.MethodGet, ts.URL+dlURL, nil)
		reqB.AddCookie(&http.Cookie{Name: cookieName, Value: tokB})
		respB, err := ts.Client().Do(reqB)
		if err != nil {
			t.Fatal(err)
		}
		respB.Body.Close()
		if respB.StatusCode != http.StatusForbidden {
			t.Fatalf("other principal GET status=%d, want 403", respB.StatusCode)
		}

		// Anonymous GET -> 403, must not consume.
		respAnon, err := ts.Client().Get(ts.URL + dlURL)
		if err != nil {
			t.Fatal(err)
		}
		respAnon.Body.Close()
		if respAnon.StatusCode != http.StatusForbidden {
			t.Fatalf("anonymous GET status=%d, want 403", respAnon.StatusCode)
		}

		// Disallowed HTTP method -> 405, must not consume.
		reqDel, _ := http.NewRequest(http.MethodDelete, ts.URL+dlURL, nil)
		reqDel.AddCookie(&http.Cookie{Name: cookieName, Value: tokA})
		respDel, err := ts.Client().Do(reqDel)
		if err != nil {
			t.Fatal(err)
		}
		respDel.Body.Close()
		if respDel.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("DELETE status=%d, want 405", respDel.StatusCode)
		}

		// Legitimate form POST still succeeds with the unconsumed ticket.
		respOK, body := postTicketForm(t, dlURL, proofFor(ticket, tokA), false, nil)
		if respOK.StatusCode != http.StatusOK {
			t.Fatalf("valid form POST after failed attempts status=%d body=%q, want 200", respOK.StatusCode, string(body))
		}
		gotSum := sha256.Sum256(body)
		if hex.EncodeToString(gotSum[:]) != wantSHA {
			t.Fatalf("valid form POST body sha mismatch")
		}
	})

	t.Run("AuthorizedDownstreamFailureConsumesTicketByDesign", func(t *testing.T) {
		// serveDownloadTicket atomically consumes the one-time ticket right after
		// caller authorization and before streaming via s.routed(s.routeFile) to
		// prevent concurrent replay; downstream 404/503 therefore leaves it spent.
		dlURL, ticket := mintTicket(t, tokA, filepath.Join(nodeHome, "missing.bin"), machine.ID)
		proof := proofFor(ticket, tokA)

		resp1, _ := postTicketForm(t, dlURL, proof, false, nil)
		if resp1.StatusCode != http.StatusNotFound {
			t.Fatalf("missing remote file status=%d, want 404", resp1.StatusCode)
		}
		resp2, _ := postTicketForm(t, dlURL, proof, false, nil)
		if resp2.StatusCode != http.StatusNotFound {
			t.Fatalf("second use after downstream 404 status=%d, want 404", resp2.StatusCode)
		}
	})
}

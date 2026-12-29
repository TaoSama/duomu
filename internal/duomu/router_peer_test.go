package duomu

import (
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"
)

func routerPeerResponse(body io.Reader) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(body)}
}

func TestRouterV2PushSourceChanged(t *testing.T) {
	for _, change := range []string{"truncated before PUT", "truncated during PUT", "same size rewrite", "atomic replacement"} {
		t.Run(change, func(t *testing.T) {
			dir := t.TempDir()
			path := dir + "/note"
			meta := routerCommitFile(t, path, "old")
			want := 1
			if change == "truncated before PUT" {
				routerCommitOK(t, os.Truncate(path, 1))
				want = 0
			}
			calls := 0
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				defer r.Body.Close()
				switch change {
				case "truncated during PUT":
					routerCommitOK(t, os.Truncate(path, 1))
					return nil, io.ErrUnexpectedEOF
				case "same size rewrite":
					routerCommitFile(t, path, "new")
					later := meta.Mod.Add(time.Second)
					routerCommitOK(t, os.Chtimes(path, later, later))
				case "atomic replacement":
					routerCommitFile(t, path+".new", "new")
					routerCommitOK(t, os.Chtimes(path+".new", meta.Mod, meta.Mod))
					routerCommitOK(t, os.Rename(path+".new", path))
				}
				return routerPeerResponse(http.NoBody), nil
			})}
			err := (routerPeer{client: client}).push(t.Context(), dir, "note", meta, 0)
			if !errors.Is(err, errRouterSourceChanged) || calls != want {
				t.Fatalf("changed source: err=%v PUTs=%d want %d", err, calls, want)
			}
		})
	}
}

func TestRouterV2PullReadFailure(t *testing.T) {
	for _, failure := range []error{syscall.ECONNRESET, io.EOF, io.ErrUnexpectedEOF, nil} {
		name := "bad checksum"
		if failure != nil {
			name = failure.Error()
		}
		t.Run(name, func(t *testing.T) {
			const data = "abcd"
			sum := hashOf(routerFile{Data: []byte(data)}, true)
			part, err := newXferPart(t.TempDir(), "pull", "note", sum, int64(len(data)), routerBlobLimit)
			routerCommitOK(t, err)
			calls := 0
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Query().Get("offset") != "0" {
					t.Fatal("retried with wrong offset")
				}
				var body io.Reader = strings.NewReader(data)
				if calls == 1 {
					if failure == nil {
						body = strings.NewReader("xxxx")
					} else {
						body = io.MultiReader(strings.NewReader(data[:2]), iotest.ErrReader(failure))
					}
				}
				resp := routerPeerResponse(body)
				resp.Header.Set(xferHashHeader, sum)
				return resp, nil
			})}
			err = (routerPeer{client: client}).pull(t.Context(), routerParts{"note": part}, map[string]int64{"note": 0})
			if failure == nil {
				if err == nil || calls != 1 {
					t.Fatalf("bad checksum: err=%v GETs=%d", err, calls)
				}
				return
			}
			routerCommitOK(t, err)
			routerCommitOK(t, part.verify(t.Context()))
			if calls != 2 {
				t.Fatalf("GETs=%d, want 2", calls)
			}
		})
	}
}

func TestRouterV2PeerMetadata(t *testing.T) {
	dir := t.TempDir()
	changes := routerChanges{Put: map[string]routerFile{"note": routerCommitFile(t, dir+"/note", "abc")}}
	for _, invalid := range []string{`{}`, `{"note":null}`, `{"note":-1}`, `{"note":1}`, `{"note":4}`, `{"note":0, "extra":0}`, `{"note":0}{}`, `{"note":0}` + strings.Repeat(" ", routerMetadataLimit)} {
		client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodPost {
				t.Fatalf("unexpected %s", r.Method)
			}
			routerCommitOK(t, r.Body.Close())
			return routerPeerResponse(strings.NewReader(invalid)), nil
		})}
		if err := (routerPeer{client: client}).stage(t.Context(), dir, changes); err == nil {
			t.Fatalf("accepted %.48q", invalid)
		}
	}
	const valid = `{"ID":"test","Dir":"/router","Files":{}}`
	for _, invalid := range []string{`{}`, valid + `{}`, valid + strings.Repeat(" ", routerMetadataLimit)} {
		client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return routerPeerResponse(strings.NewReader(invalid)), nil
		})}
		if _, err := fetchRouterManifest(t.Context(), client); err == nil {
			t.Fatalf("accepted manifest %.48q", invalid)
		}
	}
}

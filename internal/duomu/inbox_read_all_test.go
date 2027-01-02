package duomu

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func attachReadAllConnector(t *testing.T, h *extHost, cfg map[string]any, handle func(context.Context, string, json.RawMessage) (any, error)) *extRun {
	t.Helper()
	hubConn, connectorConn := net.Pipe()
	t.Cleanup(func() { hubConn.Close(); connectorConn.Close() })
	local := extproto.NewPeer(hubConn, hubConn, "hub", nil, nil)
	remote := extproto.NewPeer(connectorConn, connectorConn, "larkx-test", handle, nil)
	go local.Serve(t.Context())
	go remote.Serve(t.Context())

	manifest := fakeManifest(larkxID, "receive")
	manifest.Contributes.Connector.Capabilities = append(manifest.Contributes.Connector.Capabilities, capRead, capLarkDoc)
	manifest.Configuration.Properties["read_back"] = ExtConfigProp{Type: "boolean", Default: true, ReadBack: true}

	run := &extRun{
		h:      h,
		man:    manifest,
		peer:   local,
		proc:   extProcState{State: extRunning},
		status: extproto.Status{State: extproto.StateOK, AccountID: "feishu:u1"},
	}
	h.mu.Lock()
	h.cat[larkxID] = manifest
	h.runs[larkxID] = run
	if cfg != nil {
		h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Config: cfg}
	}
	h.mu.Unlock()
	return run
}

func TestInboxReadAllPreservesMarkReadOnRecentPushAndTopicGroup(t *testing.T) {
	for _, readBack := range []bool{true, false} {
		t.Run(fmt.Sprintf("read_back=%t", readBack), func(t *testing.T) {
			sp, h, _ := newExtTestHub(t)
			var markCalls atomic.Int32
			sampleMS := int64(1000)

			run := attachReadAllConnector(t, h, map[string]any{"read_back": readBack}, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				switch method {
				case extproto.MReadMark:
					markCalls.Add(1)
					var req extproto.ReadChats
					if err := json.Unmarshal(raw, &req); err != nil {
						return nil, err
					}
					sampleMS += 100
					return extproto.ReadMarked{
						Skipped: map[string]string{"topic1": "话题群不支持"},
						Boundaries: map[string]*extproto.InboxReadBoundary{
							"topic1": {
								Account:      "feishu:u1",
								Stream:       "t",
								Position:     10,
								Badge:        15,
								LastBadge:    26,
								SampleSource: "proc1",
								SampledMS:    sampleMS,
							},
						},
					}, nil
				case extproto.MReadState:
					sampleMS += 100
					return extproto.ReadStates{
						Chats: map[string]extproto.ChatRead{
							"topic1": {
								Unread: 11,
								Boundary: &extproto.InboxReadBoundary{
									Account:      "feishu:u1",
									Stream:       "t",
									Position:     10,
									Badge:        15,
									LastBadge:    26,
									SampleSource: "proc1",
									SampledMS:    sampleMS,
								},
							},
						},
					}, nil
				default:
					t.Errorf("unexpected method %s", method)
					return nil, nil
				}
			})

			manifest := h.manifest(larkxID)
			now := time.Now()
			conv, _, err := h.fileIncoming(manifest, incomingMsg{
				Chat: "topic1", ChatKind: "group", ID: "m1", Text: "旧话题", At: now.Add(-time.Minute), Live: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			// Initial sync saw LastBadge=25.
			h.store.appRead(larkxID, map[string]extproto.ChatRead{
				"topic1": {
					Unread: 10,
					Boundary: &extproto.InboxReadBoundary{
						Account: "feishu:u1", Stream: "t", Position: 10, Badge: 15, LastBadge: 25,
						SampleSource: "proc1", SampledMS: 500,
					},
				},
			})
			// A new topic push arrives within 30s before the next periodic syncRead.
			if _, _, err := h.fileIncoming(manifest, incomingMsg{
				Chat: "topic1", ChatKind: "group", ID: "m2", Text: "新话题", At: now, Live: true,
			}); err != nil {
				t.Fatal(err)
			}

			body := fmt.Sprintf(`{"ids":[%q]}`, conv.ID)
			w := httptest.NewRecorder()
			sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(body)))
			if w.Code != http.StatusOK {
				t.Fatalf("read-all status = %d: %s", w.Code, w.Body.String())
			}
			var resp struct {
				Read      int `json:"read"`
				LocalOnly int `json:"local_only"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if resp.Read != 1 {
				t.Fatalf("read = %d, want 1", resp.Read)
			}
			if readBack && resp.LocalOnly != 1 {
				t.Fatalf("read_back=true topic group local_only = %d, want 1", resp.LocalOnly)
			}
			if !readBack && markCalls.Load() != 0 {
				t.Fatalf("read_back=false must not call MReadMark, got %d", markCalls.Load())
			}

			// Immediate periodic syncRead returning the same LastBadge=26 must NOT resurrect unread.
			run.syncRead(t.Context())
			got, _ := h.store.conv(conv.ID)
			if got.Unread != 0 {
				t.Fatalf("topic group resurrected after syncRead: %+v", got)
			}

			// A genuinely newer topic arriving later (LastBadge=27) MUST show 1 unread.
			sampleMS += 100
			h.store.appRead(larkxID, map[string]extproto.ChatRead{
				"topic1": {
					Unread: 12,
					Boundary: &extproto.InboxReadBoundary{
						Account: "feishu:u1", Stream: "t", Position: 10, Badge: 15, LastBadge: 27,
						SampleSource: "proc1", SampledMS: sampleMS,
					},
				},
			})
			got, _ = h.store.conv(conv.ID)
			if got.Unread != 1 {
				t.Fatalf("newer topic after mark-all must be unread=1, got %+v", got)
			}
		})
	}
}

func TestInboxReadAllNewConvWithoutReadSourceDoesNotRebound(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	at := time.Now().Truncate(time.Second)
	run := attachReadAllConnector(t, h, map[string]any{"read_back": false}, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == extproto.MInboxRecent {
			return firstReadHistory("newchat", "m1", at, &extproto.InboxReadBoundary{Account: "feishu:u1", Stream: "m"}, 15), nil
		}
		if method == extproto.MReadState {
			return extproto.ReadStates{
				Chats: map[string]extproto.ChatRead{
					"newchat": {
						Unread: 5,
						Boundary: &extproto.InboxReadBoundary{
							Account: "feishu:u1", Stream: "m", Position: 10, Badge: 10, LastBadge: 15,
							SampleSource: "proc1", SampledMS: 2000,
						},
					},
				},
			}, nil
		}
		return nil, extproto.Errorf("unexpected", "unexpected %s", method)
	})
	run.man.Contributes.Connector.Capabilities = append(run.man.Contributes.Connector.Capabilities, capInboxRecent)

	manifest := h.manifest(larkxID)
	conv, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "newchat", ChatKind: "dm", ID: "m1", Text: "hello", At: at, Live: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if before, _ := h.store.conv(conv.ID); before.ReadSource != nil || before.Unread != 1 {
		t.Fatalf("expected brand-new conv with nil ReadSource, got %+v", before)
	}

	w := httptest.NewRecorder()
	sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(fmt.Sprintf(`{"ids":[%q]}`, conv.ID))))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}

	// Subsequent syncRead returns 5 historical unreads in Feishu; Duomu must stay 0.
	run.syncRead(t.Context())
	got, _ := h.store.conv(conv.ID)
	if got.Unread != 0 {
		t.Fatalf("new conv without ReadSource rebounded to unread=%d: %+v", got.Unread, got)
	}

	// Next new message (LastBadge=16) must appear as unread=1.
	h.store.appRead(larkxID, map[string]extproto.ChatRead{
		"newchat": {
			Unread: 6,
			Boundary: &extproto.InboxReadBoundary{
				Account: "feishu:u1", Stream: "m", Position: 10, Badge: 10, LastBadge: 16,
				SampleSource: "proc1", SampledMS: 3000,
			},
		},
	})
	got, _ = h.store.conv(conv.ID)
	if got.Unread != 1 {
		t.Fatalf("subsequent message must show unread=1, got %+v", got)
	}
}

func TestInboxReadAllDoesNotBlockChatsBehindSlowDocs(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	now := time.Now().UTC().Truncate(time.Second)
	docEvent := fixtureLarkDoc(now)
	if err := h.store.receiveLarkDoc(docEvent); err != nil {
		t.Fatal(err)
	}
	docID := convID(larkxID, docEvent.ChatID)

	docStarted := make(chan struct{})
	chatMarked := make(chan struct{})
	releaseDoc := make(chan struct{})

	run := attachReadAllConnector(t, h, map[string]any{"read_back": true, "doc_read_back": true}, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MInboxLarkDoc:
			close(docStarted)
			select {
			case <-releaseDoc:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return nil, extproto.Errorf("uncertain", "飞书文档未确认")
		case extproto.MReadMark:
			close(chatMarked)
			var req extproto.ReadChats
			_ = json.Unmarshal(raw, &req)
			return extproto.ReadMarked{Marked: req.Chats}, nil
		case extproto.MReadState:
			return extproto.ReadStates{Chats: map[string]extproto.ChatRead{}}, nil
		default:
			return nil, nil
		}
	})
	run.mu.Lock()
	run.status.AccountID = docEvent.Doc.Source.Account
	run.mu.Unlock()

	manifest := h.manifest(larkxID)
	chatConv, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "c_fast", ChatKind: "dm", ID: "m1", Text: "hi", At: now, Live: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	fastTail := int64(10)
	h.store.appRead(larkxID, map[string]extproto.ChatRead{
		"c_fast": {
			Unread: 1,
			Boundary: &extproto.InboxReadBoundary{
				Account: docEvent.Doc.Source.Account, Stream: "m", Position: 9, LastPosition: &fastTail,
				Badge: 9, LastBadge: 10, SampleSource: "proc1", SampledMS: 1000,
			},
		},
	})

	// Put doc FIRST in ids; chats must still execute in parallel without waiting for slow doc.
	body := fmt.Sprintf(`{"ids":[%q,%q]}`, docID, chatConv.ID)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(body)))
		done <- w
	}()

	select {
	case <-docStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("document sync did not start")
	}
	select {
	case <-chatMarked:
	case <-time.After(2 * time.Second):
		close(releaseDoc)
		t.Fatal("chat mark-read was blocked behind slow document sync")
	}
	// Chat must already be locally read while doc is still in flight.
	if got, _ := h.store.conv(chatConv.ID); got.Unread != 0 {
		close(releaseDoc)
		t.Fatalf("chat was not marked read locally while doc was slow: %+v", got)
	}
	close(releaseDoc)

	w := <-done
	if w.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on partial doc failure, got %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Read       int `json:"read"`
		Synced     int `json:"synced"`
		SyncFailed int `json:"sync_failed"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Read != 2 || resp.Synced != 1 || resp.SyncFailed != 1 {
		t.Fatalf("unexpected partial response: %+v (%s)", resp, w.Body.String())
	}
}

func TestInboxReadAllBatchesOver200AndContinuesAfterBatchFailure(t *testing.T) {
	sp, h, _ := newExtTestHub(t)

	var (
		mu         sync.Mutex
		batchSizes []int
		batchNum   int
	)
	attachReadAllConnector(t, h, map[string]any{"read_back": true}, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MReadMark:
			var req extproto.ReadChats
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			mu.Lock()
			batchNum++
			n := batchNum
			batchSizes = append(batchSizes, len(req.Chats))
			mu.Unlock()
			if n == 1 {
				// Simulate first batch RPC failure/timeout: remaining batches MUST still run.
				return nil, extproto.Errorf(extproto.ErrTimeout, "batch 1 timed out")
			}
			return extproto.ReadMarked{Marked: req.Chats}, nil
		case extproto.MReadState:
			return extproto.ReadStates{Chats: map[string]extproto.ChatRead{}}, nil
		default:
			return nil, nil
		}
	})

	manifest := h.manifest(larkxID)
	now := time.Now()
	const total = 235
	ids := make([]string, 0, total)
	seed := make(map[string]extproto.ChatRead, total)
	tail := int64(10)
	for i := 0; i < total; i++ {
		chat := fmt.Sprintf("%d", 10000+i)
		c, _, err := h.fileIncoming(manifest, incomingMsg{
			Chat: chat, ChatKind: "group", ID: fmt.Sprintf("m%d", i), Text: "msg", At: now, Live: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, c.ID)
		seed[chat] = extproto.ChatRead{
			Unread: 1,
			Boundary: &extproto.InboxReadBoundary{
				Account: "feishu:u1", Stream: "m", Position: 9, LastPosition: &tail,
				Badge: 9, LastBadge: 10, SampleSource: "proc1", SampledMS: 1000,
			},
		}
	}
	h.store.appRead(larkxID, seed)

	raw, _ := json.Marshal(map[string]any{"ids": ids})
	w := httptest.NewRecorder()
	sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(string(raw))))
	if w.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on batch-1 failure, got %d: %s", w.Code, w.Body.String())
	}

	mu.Lock()
	sizes := append([]int(nil), batchSizes...)
	mu.Unlock()
	if len(sizes) < 5 {
		t.Fatalf("expected >200 chats split into small batches, got %d batches: %v", len(sizes), sizes)
	}
	seen := 0
	for _, sz := range sizes {
		if sz > 50 {
			t.Fatalf("batch size %d too large (want <= 50): %v", sz, sizes)
		}
		seen += sz
	}
	if seen != total {
		t.Fatalf("batches covered %d chats, want %d (truncated after failure?): %v", seen, total, sizes)
	}

	var resp struct {
		Read       int    `json:"read"`
		Synced     int    `json:"synced"`
		SyncFailed int    `json:"sync_failed"`
		Error      string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Read != total || resp.SyncFailed != sizes[0] || resp.Synced != total-sizes[0] || resp.Error == "" {
		t.Fatalf("unexpected batch response: %+v", resp)
	}
}

func TestInboxReadAllPreservesPostClickIncomingPush(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	markStarted := make(chan struct{})
	releaseMark := make(chan struct{})

	attachReadAllConnector(t, h, map[string]any{"read_back": true}, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		switch method {
		case extproto.MReadMark:
			close(markStarted)
			<-releaseMark
			return extproto.ReadMarked{
				Skipped: map[string]string{"topic2": "话题群不支持"},
				Boundaries: map[string]*extproto.InboxReadBoundary{
					"topic2": {
						Account: "feishu:u1", Stream: "t", Position: 10, Badge: 15, LastBadge: 27,
						SampleSource: "proc1", SampledMS: 4000,
					},
				},
			}, nil
		case extproto.MReadState:
			return extproto.ReadStates{Chats: map[string]extproto.ChatRead{}}, nil
		default:
			return nil, nil
		}
	})

	manifest := h.manifest(larkxID)
	now := time.Now()
	conv, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "topic2", ChatKind: "group", ID: "m1", Text: "旧话题", At: now.Add(-time.Minute), Live: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.store.appRead(larkxID, map[string]extproto.ChatRead{
		"topic2": {
			Unread: 10,
			Boundary: &extproto.InboxReadBoundary{
				Account: "feishu:u1", Stream: "t", Position: 10, Badge: 15, LastBadge: 25,
				SampleSource: "proc1", SampledMS: 1000,
			},
		},
	})
	// Pre-click push (#26).
	if _, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "topic2", ChatKind: "group", ID: "m2", Text: "点击前新话题", At: now.Add(-time.Second), Live: true,
	}); err != nil {
		t.Fatal(err)
	}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(fmt.Sprintf(`{"ids":[%q]}`, conv.ID))))
		done <- w
	}()

	<-markStarted
	// A genuinely NEW push (#27) arrives AFTER the user clicked mark-all.
	if _, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "topic2", ChatKind: "group", ID: "m3", Text: "点击后新话题", At: now, Live: true,
	}); err != nil {
		t.Fatal(err)
	}
	close(releaseMark)

	w := <-done
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	got, _ := h.store.conv(conv.ID)
	if got.Unread != 1 {
		t.Fatalf("post-click incoming push was swallowed or miscounted: unread=%d conv=%+v", got.Unread, got)
	}
}

func TestInboxReadAllPinsClickBoundaryWhenUnpushedMessageArrives(t *testing.T) {
	t.Run("topic_no_preclick_push", func(t *testing.T) {
		sp, h, _ := newExtTestHub(t)
		attachReadAllConnector(t, h, map[string]any{"read_back": true}, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			switch method {
			case extproto.MReadMark:
				// Async response observes LastBadge=17 before push #17 arrives in Duomu.
				return extproto.ReadMarked{
					Skipped: map[string]string{"topic_pin": "话题群不支持"},
					Boundaries: map[string]*extproto.InboxReadBoundary{
						"topic_pin": {
							Account: "feishu:u1", Stream: "t", Position: 10, Badge: 15, LastBadge: 17,
							SampleSource: "proc1", SampledMS: 2000,
						},
					},
				}, nil
			case extproto.MReadState:
				return extproto.ReadStates{Chats: map[string]extproto.ChatRead{}}, nil
			default:
				return nil, nil
			}
		})

		manifest := h.manifest(larkxID)
		conv, _, err := h.fileIncoming(manifest, incomingMsg{
			Chat: "topic_pin", ChatKind: "group", ID: "m1", Text: "话题16", At: time.Now(), Live: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		h.store.appRead(larkxID, map[string]extproto.ChatRead{
			"topic_pin": {
				Unread: 1,
				Boundary: &extproto.InboxReadBoundary{
					Account: "feishu:u1", Stream: "t", Position: 10, Badge: 15, LastBadge: 16,
					SampleSource: "proc1", SampledMS: 1000,
				},
			},
		})

		w := httptest.NewRecorder()
		sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(fmt.Sprintf(`{"ids":[%q]}`, conv.ID))))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body.String())
		}
		got, _ := h.store.conv(conv.ID)
		if got.Unread != 1 || got.ReadThrough == nil || got.ReadThrough.Badge != 16 {
			t.Fatalf("unpushed post-click topic #17 was swallowed: unread=%d through=%+v conv=%+v", got.Unread, got.ReadThrough, got)
		}
	})

	t.Run("topic_with_preclick_push", func(t *testing.T) {
		sp, h, _ := newExtTestHub(t)
		attachReadAllConnector(t, h, map[string]any{"read_back": true}, func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			switch method {
			case extproto.MReadMark:
				return extproto.ReadMarked{
					Skipped: map[string]string{"topic_pin2": "话题群不支持"},
					Boundaries: map[string]*extproto.InboxReadBoundary{
						"topic_pin2": {
							Account: "feishu:u1", Stream: "t", Position: 10, Badge: 14, LastBadge: 17,
							SampleSource: "proc1", SampledMS: 2000,
						},
					},
				}, nil
			case extproto.MReadState:
				return extproto.ReadStates{Chats: map[string]extproto.ChatRead{}}, nil
			default:
				return nil, nil
			}
		})

		manifest := h.manifest(larkxID)
		now := time.Now()
		conv, _, err := h.fileIncoming(manifest, incomingMsg{
			Chat: "topic_pin2", ChatKind: "group", ID: "m1", Text: "旧话题", At: now.Add(-time.Minute), Live: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		h.store.appRead(larkxID, map[string]extproto.ChatRead{
			"topic_pin2": {
				Unread: 1,
				Boundary: &extproto.InboxReadBoundary{
					Account: "feishu:u1", Stream: "t", Position: 10, Badge: 14, LastBadge: 15,
					SampleSource: "proc1", SampledMS: 1000,
				},
			},
		})
		// One pre-click push (#16) arrives before the user clicks mark-all.
		if _, _, err := h.fileIncoming(manifest, incomingMsg{
			Chat: "topic_pin2", ChatKind: "group", ID: "m2", Text: "话题16", At: now, Live: true,
		}); err != nil {
			t.Fatal(err)
		}

		w := httptest.NewRecorder()
		sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(fmt.Sprintf(`{"ids":[%q]}`, conv.ID))))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body.String())
		}
		got, _ := h.store.conv(conv.ID)
		if got.Unread != 1 || got.ReadThrough == nil || got.ReadThrough.Badge != 16 {
			t.Fatalf("unpushed post-click topic #17 was swallowed after pre-click push: unread=%d through=%+v conv=%+v", got.Unread, got.ReadThrough, got)
		}
	})

	t.Run("normal_chat_caps_remote_write_and_local_watermark", func(t *testing.T) {
		sp, h, _ := newExtTestHub(t)
		var (
			mu     sync.Mutex
			gotReq extproto.ReadChats
		)
		tail16 := int64(16)
		tail17 := int64(17)
		attachReadAllConnector(t, h, map[string]any{"read_back": true}, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			switch method {
			case extproto.MReadMark:
				var req extproto.ReadChats
				if err := json.Unmarshal(raw, &req); err != nil {
					return nil, err
				}
				mu.Lock()
				gotReq = req
				mu.Unlock()
				return extproto.ReadMarked{
					Marked: []string{"dm_pin"},
					Boundaries: map[string]*extproto.InboxReadBoundary{
						"dm_pin": {
							Account: "feishu:u1", Stream: "m", Position: 16, LastPosition: &tail17,
							Badge: 10, LastBadge: 17, SampleSource: "proc1", SampledMS: 2000,
						},
					},
				}, nil
			case extproto.MReadState:
				return extproto.ReadStates{Chats: map[string]extproto.ChatRead{}}, nil
			default:
				return nil, nil
			}
		})

		manifest := h.manifest(larkxID)
		conv, _, err := h.fileIncoming(manifest, incomingMsg{
			Chat: "dm_pin", ChatKind: "dm", ID: "m1", Text: "消息16", At: time.Now(), Live: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		h.store.appRead(larkxID, map[string]extproto.ChatRead{
			"dm_pin": {
				Unread: 6,
				Boundary: &extproto.InboxReadBoundary{
					Account: "feishu:u1", Stream: "m", Position: 10, LastPosition: &tail16,
					Badge: 10, LastBadge: 16, SampleSource: "proc1", SampledMS: 1000,
				},
			},
		})

		w := httptest.NewRecorder()
		sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(fmt.Sprintf(`{"ids":[%q]}`, conv.ID))))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", w.Code, w.Body.String())
		}
		mu.Lock()
		req := gotReq
		mu.Unlock()
		if req.MaxUnread["dm_pin"] != 6 {
			t.Fatalf("expected click-time max_unread=6, got %+v", req.MaxUnread)
		}
		if target, ok := req.Targets["dm_pin"]; !ok || target.Position == nil || *target.Position != 16 || target.MaxBadge == nil || *target.MaxBadge != 16 || target.Account != "feishu:u1" {
			t.Fatalf("expected click-time target {feishu:u1, pos=16, max_badge=16}, got %+v", req.Targets)
		}
		got, _ := h.store.conv(conv.ID)
		if got.Unread != 1 || got.ReadThrough == nil || got.ReadThrough.Badge != 16 {
			t.Fatalf("unpushed post-click dm #17 was swallowed: unread=%d through=%+v conv=%+v", got.Unread, got.ReadThrough, got)
		}
	})
}

func TestInboxReadAllIndependentPerBatchTimeoutDoesNotTruncateLaterBatches(t *testing.T) {
	// Keep scheduler delays out of the 35 ms per-batch budget.
	const answer = 25 * time.Millisecond
	synctest.Test(t, func(t *testing.T) {
		origBatch, origWait := extReadMarkBatch, extReadMarkBatchWait
		extReadMarkBatch, extReadMarkBatchWait = 2, 35*time.Millisecond
		t.Cleanup(func() {
			extReadMarkBatch, extReadMarkBatchWait = origBatch, origWait
		})

		sp, h, _ := newExtTestHub(t)
		var (
			mu      sync.Mutex
			batches int
		)
		attachReadAllConnector(t, h, map[string]any{"read_back": true}, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			switch method {
			case extproto.MReadMark:
				var req extproto.ReadChats
				if err := json.Unmarshal(raw, &req); err != nil {
					return nil, err
				}
				mu.Lock()
				batches++
				n := batches
				mu.Unlock()
				if n == 1 {
					// Batch 1 exhausts its own per-batch timeout.
					<-ctx.Done()
					return nil, ctx.Err()
				}
				// Batches 2 & 3 together take longer than one batch may, each
				// completing within its own independent limit.
				select {
				case <-time.After(answer):
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return extproto.ReadMarked{Marked: req.Chats}, nil
			case extproto.MReadState:
				return extproto.ReadStates{Chats: map[string]extproto.ChatRead{}}, nil
			default:
				return nil, nil
			}
		})

		manifest := h.manifest(larkxID)
		now := time.Now()
		total := 3 * extReadMarkBatch
		ids := make([]string, 0, total)
		seed := make(map[string]extproto.ChatRead, total)
		tail := int64(10)
		for i := 0; i < total; i++ {
			ch := fmt.Sprintf("b%d", i)
			c, _, err := h.fileIncoming(manifest, incomingMsg{
				Chat: ch, ChatKind: "dm", ID: fmt.Sprintf("m%d", i), Text: "hi", At: now, Live: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, c.ID)
			seed[ch] = extproto.ChatRead{
				Unread: 1,
				Boundary: &extproto.InboxReadBoundary{
					Account: "feishu:u1", Stream: "m", Position: 9, LastPosition: &tail,
					Badge: 9, LastBadge: 10, SampleSource: "proc1", SampledMS: 1000,
				},
			}
		}
		h.store.appRead(larkxID, seed)

		raw, _ := json.Marshal(map[string]any{"ids": ids})
		w := httptest.NewRecorder()
		started := time.Now()
		sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(string(raw))))
		if w.Code != http.StatusBadGateway {
			t.Fatalf("expected 502 because batch 1 timed out, got %d: %s", w.Code, w.Body.String())
		}
		if took, want := time.Since(started), extReadMarkBatchWait+2*answer; took != want {
			t.Fatalf("read-all took %s, want one timed-out batch and two answered ones, %s", took, want)
		}
		mu.Lock()
		gotBatches := batches
		mu.Unlock()
		if gotBatches != 3 {
			t.Fatalf("expected all 3 batches to run independently, got %d", gotBatches)
		}
		var resp struct {
			Read       int `json:"read"`
			Synced     int `json:"synced"`
			SyncFailed int `json:"sync_failed"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Read != total || resp.Synced != 2*extReadMarkBatch || resp.SyncFailed != extReadMarkBatch {
			t.Fatalf("unexpected response: %+v (%s)", resp, w.Body.String())
		}
	})
}

func TestInboxReadAllWithoutReadSourceStaysLocalOnlyAndNeverWritesRemote(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	at := time.Now().Truncate(time.Second)
	var (
		markCalls  atomic.Int32
		stateCalls atomic.Int32
	)
	run := attachReadAllConnector(t, h, map[string]any{"read_back": true}, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extproto.MInboxRecent:
			return firstReadHistory("no_source_dm", "m1", at, &extproto.InboxReadBoundary{Account: "feishu:u1", Stream: "m"}, 16), nil
		case extproto.MReadMark:
			markCalls.Add(1)
			return nil, extproto.Errorf("unexpected", "must not blindly write Feishu without click-time ReadSource")
		case extproto.MReadState:
			stateCalls.Add(1)
			return extproto.ReadStates{
				Chats: map[string]extproto.ChatRead{
					"no_source_dm": {
						Unread: 5,
						Boundary: &extproto.InboxReadBoundary{
							Account: "feishu:u1", Stream: "m", Position: 11, Badge: 11, LastBadge: 16,
							SampleSource: "proc1", SampledMS: 2000,
						},
					},
				},
			}, nil
		default:
			return nil, nil
		}
	})
	run.man.Contributes.Connector.Capabilities = append(run.man.Contributes.Connector.Capabilities, capInboxRecent)

	manifest := h.manifest(larkxID)
	conv, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "no_source_dm", ChatKind: "dm", ID: "m1", Text: "新私聊", At: at, Live: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if before, _ := h.store.conv(conv.ID); before.ReadSource != nil {
		t.Fatalf("expected nil ReadSource before sync, got %+v", before.ReadSource)
	}

	w := httptest.NewRecorder()
	sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(fmt.Sprintf(`{"ids":[%q]}`, conv.ID))))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	if markCalls.Load() != 0 {
		t.Fatalf("expected 0 MReadMark calls when ReadSource is nil, got %d", markCalls.Load())
	}
	if stateCalls.Load() != 1 {
		t.Fatalf("expected read-only MReadState snapshot, got %d", stateCalls.Load())
	}
	var resp struct {
		Read      int `json:"read"`
		Synced    int `json:"synced"`
		LocalOnly int `json:"local_only"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Read != 1 || resp.Synced != 0 || resp.LocalOnly != 1 {
		t.Fatalf("expected local_only=1 without remote write, got %+v", resp)
	}
	if got, _ := h.store.conv(conv.ID); got.Unread != 0 {
		t.Fatalf("expected local unread=0, got %+v", got)
	}
}

func TestInboxReadAllPostMarkStateSyncUsesPerBatchTimeoutAndContinuesOnError(t *testing.T) {
	// Fake time: each batch takes exactly as long as it says, so the real limit
	// will do. Syncs that earlier tests left behind may still be reading it.
	const answer = 6 * time.Second
	synctest.Test(t, func(t *testing.T) {
		_, h, _ := newExtTestHub(t)
		manifest := fakeManifest(larkxID, "receive")
		now := time.Now()
		const total = 401 // 3 MReadState chunks: 200 + 200 + 1
		chats := make([]string, 0, total)
		seed := make(map[string]extproto.ChatRead, total)
		tail := int64(16)
		for i := 0; i < total; i++ {
			ch := fmt.Sprintf("pm%03d", i)
			if _, _, err := h.fileIncoming(manifest, incomingMsg{
				Chat: ch, ChatKind: "dm", ID: fmt.Sprintf("m%d", i), Text: "hi", At: now, Live: true,
			}); err != nil {
				t.Fatal(err)
			}
			chats = append(chats, ch)
			seed[ch] = extproto.ChatRead{
				Unread: 1,
				Boundary: &extproto.InboxReadBoundary{
					Account: "feishu:u1", Stream: "m", Position: 15, LastPosition: &tail,
					Badge: 15, LastBadge: 16, SampleSource: "proc1", SampledMS: 1000,
				},
			}
		}
		h.store.appRead(larkxID, seed)

		var (
			mu          sync.Mutex
			stateChunks [][]string
		)
		run := attachReadAllConnector(t, h, map[string]any{"read_back": true}, func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
			if method != extproto.MReadState {
				return nil, nil
			}
			var req extproto.ReadChats
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			mu.Lock()
			stateChunks = append(stateChunks, append([]string(nil), req.Chats...))
			n := len(stateChunks)
			mu.Unlock()

			if n == 1 {
				// Batch 1 exhausts its own per-batch timeout.
				<-ctx.Done()
				return nil, ctx.Err()
			}
			// Batches 2 & 3 together take longer than one batch may, each
			// completing within its own independent limit.
			select {
			case <-time.After(answer):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			out := make(map[string]extproto.ChatRead, len(req.Chats))
			tail := int64(16)
			for _, ch := range req.Chats {
				out[ch] = extproto.ChatRead{
					Unread: 0,
					Boundary: &extproto.InboxReadBoundary{
						Account: "feishu:u1", Stream: "m", Position: 16, LastPosition: &tail,
						Badge: 16, LastBadge: 16, SampleSource: "proc1", SampledMS: 5000,
					},
				}
			}
			return extproto.ReadStates{Chats: out}, nil
		})

		started := time.Now()
		run.syncReadChats(t.Context(), chats)

		mu.Lock()
		defer mu.Unlock()
		if len(stateChunks) != 3 {
			t.Fatalf("expected 3 MReadState batches, got %d", len(stateChunks))
		}
		if took, want := time.Since(started), extReadStatePostMarkBatchWait+2*answer; took != want {
			t.Fatalf("sync took %s, want one timed-out batch and two answered ones, %s", took, want)
		}
		// Batch 2 and batch 3 chats must have reconciled to AppUnread=0 despite batch 1 timing out.
		for _, idx := range []int{200, 400} {
			c, _ := h.store.conv(convID(larkxID, fmt.Sprintf("pm%03d", idx)))
			if c.AppUnread != 0 {
				t.Fatalf("chat pm%03d was not refreshed after earlier batch failure: %+v", idx, c)
			}
		}
	})
}

func TestInboxReadAllIfCurrentByIDPreservesNewMessagesAfterClick(t *testing.T) {
	sp, h, _ := newExtTestHub(t)
	at1 := time.Now().Add(-10 * time.Second).Truncate(time.Second)
	at2 := at1.Add(3 * time.Second)
	var (
		mu     sync.Mutex
		marked []string
	)
	attachReadAllConnector(t, h, map[string]any{"read_back": true}, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == extproto.MReadMark {
			var req extproto.ReadChats
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			mu.Lock()
			marked = append(marked, req.Chats...)
			mu.Unlock()
			return extproto.ReadMarked{Marked: req.Chats}, nil
		}
		return nil, nil
	})
	manifest := h.manifest(larkxID)
	convA, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "chat_a", ChatKind: "dm", ID: "ma1", Text: "first A", At: at1, Live: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	convB, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "chat_b", ChatKind: "dm", ID: "mb1", Text: "first B", At: at1, Live: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	tail := int64(10)
	h.store.appRead(larkxID, map[string]extproto.ChatRead{
		"chat_a": {Unread: 1, Boundary: &extproto.InboxReadBoundary{Account: "feishu:u1", Stream: "m", Position: 9, LastPosition: &tail, Badge: 9, LastBadge: 10, SampleSource: "p1", SampledMS: 1000}},
		"chat_b": {Unread: 1, Boundary: &extproto.InboxReadBoundary{Account: "feishu:u1", Stream: "m", Position: 9, LastPosition: &tail, Badge: 9, LastBadge: 10, SampleSource: "p1", SampledMS: 1000}},
	})

	// Capture click-time positions for both conversations (what the browser records when Mark All Read is clicked).
	snapA, _ := h.store.conv(convA.ID)
	snapB, _ := h.store.conv(convB.ID)

	// During the 5-second Undo window, a new message arrives in chat_a.
	if _, _, err := h.fileIncoming(manifest, incomingMsg{
		Chat: "chat_a", ChatKind: "dm", ID: "ma2", Text: "new after click", At: at2, Live: true,
	}); err != nil {
		t.Fatal(err)
	}

	payload, err := json.Marshal(map[string]any{
		"ids": []string{convA.ID, convB.ID},
		"if_current_by_id": map[string]any{
			convA.ID: map[string]any{"last_at": snapA.LastAt, "unread": snapA.Unread, "app_unread": snapA.AppUnread},
			convB.ID: map[string]any{"last_at": snapB.LastAt, "unread": snapB.Unread, "app_unread": snapB.AppUnread},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	sp.s.inboxRead(w, httptest.NewRequest(http.MethodPost, "/api/inbox/read-all", strings.NewReader(string(payload))))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Read    int `json:"read"`
		Synced  int `json:"synced"`
		Skipped int `json:"skipped"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Read != 1 || resp.Synced != 1 || resp.Skipped != 1 {
		t.Fatalf("expected read=1 synced=1 skipped=1, got %+v (%s)", resp, w.Body.String())
	}
	mu.Lock()
	gotMarked := append([]string(nil), marked...)
	mu.Unlock()
	if len(gotMarked) != 1 || gotMarked[0] != "chat_b" {
		t.Fatalf("remote read-back must ONLY mark unchanged chat_b, got %v", gotMarked)
	}
	gotA, _ := h.store.conv(convA.ID)
	gotB, _ := h.store.conv(convB.ID)
	if gotA.Unread == 0 {
		t.Fatalf("chat_a received a message during Undo window and must remain unread, got %+v", gotA)
	}
	if gotB.Unread != 0 {
		t.Fatalf("unchanged chat_b must be marked read, got %+v", gotB)
	}
}

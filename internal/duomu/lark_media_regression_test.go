package duomu

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

func TestLarkMediaReportsPartialPermanentFailureAfterRetry(t *testing.T) {
	sp, host, home := newExtTestHub(t)
	t.Setenv("DUOMU_HOME", home)
	var ready atomic.Bool
	png := extproto.Blob{Mime: "image/png", Data: base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nfixture"))}
	attachFakeLarkxMediaPeer(t, host, "", func(_ context.Context, _ string, raw json.RawMessage) (any, error) {
		var req extproto.InboxMediaRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		switch req.Key {
		case "denied":
			return nil, extproto.Errorf("media_forbidden", "attachment denied")
		case "later":
			if !ready.Load() {
				return nil, extproto.Errorf(extproto.ErrTimeout, "try again")
			}
		}
		return png, nil
	})
	refs := []extproto.MediaRef{
		{ChatID: "1", MessageID: "2", Key: "ok", Kind: "image"},
		{ChatID: "1", MessageID: "2", Key: "denied", Kind: "image"},
		{ChatID: "1", MessageID: "2", Key: "later", Kind: "image"},
	}
	trig := &Trigger{ID: "partial", Status: "queued", LarkMediaRefs: slices.Clone(refs)}
	sp.mu.Lock()
	sp.st.Triggers = append(sp.st.Triggers, trig)
	sp.mu.Unlock()

	if images, _, _, pending, _ := sp.ensureTriggerMedia(t.Context(), trig.ID); len(images) != 1 || !pending {
		t.Fatalf("first attempt: images=%v, pending=%v", images, pending)
	}
	ready.Store(true)
	if images, _, unavailable, pending, _ := sp.ensureTriggerMedia(t.Context(), trig.ID); len(images) != 2 || !unavailable || pending {
		t.Fatalf("after retry: images=%v, unavailable=%v, pending=%v", images, unavailable, pending)
	}
	ev := &IngressEvent{Channel: larkxID, MediaRefs: refs}
	sp.resolveIngressEventMedia(t.Context(), ev)
	if len(ev.Images) != 2 || !slices.Equal(ev.Unsupported, []string{"部分飞书图片未能读取"}) {
		t.Fatalf("semantic wake: images=%v, unsupported=%v", ev.Images, ev.Unsupported)
	}
}

func TestLarkMediaPrefetchLeavesConnectorAvailable(t *testing.T) {
	sp, host, _ := newExtTestHub(t)
	started := make(chan struct{}, 8)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	run := attachFakeLarkxMediaPeer(t, host, "", func(ctx context.Context, method string, _ json.RawMessage) (any, error) {
		if method == extproto.MInboxRecent {
			return extproto.InboxRecentResult{}, nil
		}
		started <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return nil, extproto.Errorf("media_forbidden", "attachment denied")
	})
	var ids []string
	sp.mu.Lock()
	for i := range 8 {
		id := fmt.Sprintf("media-%d", i)
		ids = append(ids, id)
		sp.st.Triggers = append(sp.st.Triggers, &Trigger{ID: id, Status: "queued",
			LarkMediaRefs: []extproto.MediaRef{{ChatID: "1", MessageID: id, Key: "media", Kind: "image"}}})
	}
	sp.mu.Unlock()

	var active []<-chan struct{}
	for _, id := range ids {
		if done := sp.startTriggerMediaFetch(id); done != nil {
			active = append(active, done)
		}
	}
	defer func() {
		unblock()
		for _, done := range active {
			<-done
		}
	}()
	if len(active) != larkMediaFetchParallel {
		t.Fatalf("started %d simultaneous downloads, want %d", len(active), larkMediaFetchParallel)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for range active {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}

	var recent extproto.InboxRecentResult
	if err := run.call(ctx, extproto.MInboxRecent, extproto.InboxRecentRequest{ChatID: "1"}, &recent); err != nil {
		t.Fatalf("history stalled while download slots were full: %v", err)
	}
	unblock()
	for _, done := range active {
		<-done
	}
	if done := sp.startTriggerMediaFetch(ids[len(active)]); done == nil {
		t.Fatal("pending download could not start after a slot freed")
	} else {
		<-done
	}
}

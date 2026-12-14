package collie

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func larkLookupCaller(t *testing.T, call func(string, string, any) *httptest.ResponseRecorder) func(map[string]any) larkLookupResult {
	t.Helper()
	return func(body map[string]any) larkLookupResult {
		rec := call("POST", "/api/super/lark-artifact/lookup", body)
		var out larkLookupResult
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("lookup %v = %d %s", body, rec.Code, rec.Body.String())
		}
		return out
	}
}

func TestLarkLookupNamesTheOwnerOfADocumentFullOfMentions(t *testing.T) {
	sp, _, call := newLarkArtifactReadAPI(t)
	run, _ := fakeLarkLookups(t)
	sp.s.larkArtifactRun = run
	lookup := larkLookupCaller(t, call)
	mentioned := make([]string, maxLarkLookupUsers)
	for i := range mentioned {
		mentioned[i] = fmt.Sprintf("ou_m%02d", i)
		sp.s.larkMedia.grantKeys("user:" + mentioned[i])
	}
	sp.s.larkMedia.grantKeys("doc:Doc1")
	// A full batch of mentions plus the owner and last editor is past one page.
	out := lookup(map[string]any{"users": mentioned, "doc": "Doc1", "lang": "en"})
	if out.Users["ou_9"].Name != "Owner Nine" || out.Users["ou_1"].Name != "Member One" || out.Users["ou_m29"].Name == "" {
		t.Fatalf("owner and editor = %+v %+v, last mention %+v", out.Users["ou_9"], out.Users["ou_1"], out.Users["ou_m29"])
	}
}

func TestLarkLookupsShareFourLarkCLISlots(t *testing.T) {
	sp, _, call := newLarkArtifactReadAPI(t)
	run, _ := fakeLarkLookups(t)
	var active, peak atomic.Int32
	sp.s.larkArtifactRun = func(ctx context.Context, args []string) ([]byte, error) {
		n := active.Add(1)
		defer active.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		time.Sleep(5 * time.Millisecond)
		return run(ctx, args)
	}
	lookup := larkLookupCaller(t, call)
	var wg sync.WaitGroup
	for page := range 3 {
		users, chats := make([]string, 6), make([]string, 6)
		for i := range users {
			users[i], chats[i] = fmt.Sprintf("ou_m%d%d", page, i), fmt.Sprintf("oc_g%d%d", page, i)
			sp.s.larkMedia.grantKeys("user:"+users[i], "chat:"+chats[i])
		}
		sp.s.larkMedia.grantKeys(fmt.Sprintf("doc:Doc%d", page))
		wg.Go(func() {
			lookup(map[string]any{"users": users, "chats": chats, "doc": fmt.Sprintf("Doc%d", page), "lang": "en"})
			lookup(map[string]any{"users": users, "lang": "en", "pictures": true})
		})
	}
	wg.Wait()
	if p := peak.Load(); p > larkLookupWorkers {
		t.Fatalf("%d lark-cli runs at once, want at most %d", p, larkLookupWorkers)
	}
}

func TestLarkLookupOfACachedDocumentStillLetsThePageAskForItsOwner(t *testing.T) {
	sp, _, call := newLarkArtifactReadAPI(t)
	run, _ := fakeLarkLookups(t)
	sp.s.larkArtifactRun = run
	lookup := larkLookupCaller(t, call)
	sp.s.larkMedia.grantKeys("doc:Doc1")
	lookup(map[string]any{"doc": "Doc1", "lang": "en"})
	// The owner's grant runs out (or is pushed out) while the document's
	// answer is still cached; reopening the document grants it again.
	sp.s.larkMedia.mu.Lock()
	delete(sp.s.larkMedia.tokens, "user:ou_9")
	sp.s.larkMedia.mu.Unlock()
	lookup(map[string]any{"doc": "Doc1", "lang": "en"})
	if pics := lookup(map[string]any{"users": []string{"ou_9"}, "lang": "en", "pictures": true}); pics.Users["ou_9"].Avatar == "" {
		t.Fatalf("owner picture = %+v", pics.Users)
	}
}

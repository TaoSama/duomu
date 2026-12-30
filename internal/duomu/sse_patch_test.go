package duomu

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

// applySSEPatch is what the page does (applyTextPatch in app-auth-state.js).
func applySSEPatch(t *testing.T, text string, raw []byte) string {
	t.Helper()
	var p struct {
		From, Len int
		Ops       []json.RawMessage
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	units := utf16.Encode([]rune(text))
	if len(units) != p.From {
		t.Fatalf("patch applies to %d units, have %d", p.From, len(units))
	}
	var out []uint16
	for _, op := range p.Ops {
		var span [2]int
		var insert string
		if json.Unmarshal(op, &span) == nil {
			out = append(out, units[span[0]:span[1]]...)
		} else if err := json.Unmarshal(op, &insert); err != nil {
			t.Fatal(err)
		} else {
			out = append(out, utf16.Encode([]rune(insert))...)
		}
	}
	if len(out) != p.Len {
		t.Fatalf("patch makes %d units, says %d", len(out), p.Len)
	}
	return string(utf16.Decode(out))
}

var patchWords = []string{"缓存", "😀👩‍💻", `"quoted"`, `back\slash`, "a,b", "[x]", "{y}", "<b>&", " ", "\n\t", "plain", "]},{\"id\":\"e1\"", ""}

func randomPatchText(rng *rand.Rand) string {
	var b strings.Builder
	for range rng.Intn(12) {
		b.WriteString(patchWords[rng.Intn(len(patchWords))])
	}
	return b.String()
}

// mutateSuperView changes a snapshot the way a running hub does, and in ways it rarely does.
func mutateSuperView(rng *rand.Rand, v *superView, next *int) {
	entry := func() *Entry {
		*next++
		return &Entry{ID: "e" + strconv.Itoa(*next), Role: "collie", Thread: mainThread, Text: randomPatchText(rng), At: time.Unix(int64(*next), 0).UTC()}
	}
	switch rng.Intn(12) {
	case 0, 1, 2: // a new message slides the window
		v.Entries = append(v.Entries, entry())
		if len(v.Entries) > 60 {
			v.Entries = v.Entries[len(v.Entries)-60:]
		}
	case 3:
		if n := len(v.Entries); n > 0 {
			e := *v.Entries[rng.Intn(n)]
			e.Text, e.Removed = randomPatchText(rng), rng.Intn(2) == 0
			for i := range v.Entries {
				if v.Entries[i].ID == e.ID {
					v.Entries[i] = &e
				}
			}
		}
	case 4:
		if n := len(v.Entries); n > 1 {
			i := rng.Intn(n)
			v.Entries = append(append([]*Entry{}, v.Entries[:i]...), v.Entries[i+1:]...)
		}
	case 5:
		v.Entries = append([]*Entry{}, v.Entries...)
		rng.Shuffle(len(v.Entries), func(i, j int) { v.Entries[i], v.Entries[j] = v.Entries[j], v.Entries[i] })
	case 6:
		v.Router.Status, v.Router.Used = []string{"idle", "working", "asleep"}[rng.Intn(3)], rng.Intn(1e6)
	case 7:
		*next++
		v.Workers = append(v.Workers, &Worker{Name: "w" + strconv.Itoa(*next), Task: randomPatchText(rng), Status: "working"})
	case 8:
		v.Workers = nil
	case 9: // omitempty members come and go
		if v.ExtLinks == nil {
			v.ExtLinks = map[string]string{randomPatchText(rng): "healthy"}
		} else {
			v.ExtLinks = nil
		}
	case 10:
		if len(v.Entries) > 0 { // equal items
			v.Entries = append(v.Entries, v.Entries[0], v.Entries[0])
		}
	case 11:
		v.Entries = []*Entry{}
	}
}

// Every patch rebuilds the hub's text byte for byte, here and in the page's own code.
func TestSSEPatchesRebuildTheExactText(t *testing.T) {
	type frame struct {
		Whole string          `json:"whole,omitempty"`
		Patch json.RawMessage `json:"patch,omitempty"`
		Want  string          `json:"want"`
	}
	var streams [][]frame
	patches := 0
	for seed := range int64(40) {
		rng := rand.New(rand.NewSource(seed))
		view, next := superView{Entries: []*Entry{}, Workers: []*Worker{}}, 0
		for range 30 {
			mutateSuperView(rng, &view, &next)
		}
		var last []byte
		var text string
		var frames []frame
		seq := 0
		for range 60 {
			for range 1 + rng.Intn(3) {
				mutateSuperView(rng, &view, &next)
			}
			data, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			if raw := makeSSEPatch(last, data, seq+1); raw != nil {
				seq++
				patches++
				text = applySSEPatch(t, text, raw)
				frames = append(frames, frame{Patch: raw, Want: string(data)})
			} else {
				seq = 0
				text = string(data)
				frames = append(frames, frame{Whole: text, Want: text})
			}
			if text != string(data) {
				t.Fatalf("seed %d: rebuilt text differs\n got %s\nwant %s", seed, text, data)
			}
			last = data
		}
		streams = append(streams, frames)
	}
	if patches < 1000 {
		t.Fatalf("only %d patches; the comparison proves little", patches)
	}
	raw, err := json.Marshal(streams)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "streams.json")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	runAppJS(t, `
		const source = fs.readFileSync(path.join(process.argv[1], "web/app-auth-state.js"), "utf8");
		const textSum = eval("(" + source.match(/  function textSum[\s\S]*?\n  }\n/)[0] + ")");
		const applyTextPatch = eval("(" + source.match(/  function applyTextPatch[\s\S]*?\n  }\n/)[0] + ")");
		let count = 0;
		for (const stream of JSON.parse(fs.readFileSync(`+strconv.Quote(file)+`, "utf8"))) {
			let text = null, seq = 0;
			for (const f of stream) {
				if (f.whole !== undefined) { text = f.whole; seq = 0; }
				else { text = applyTextPatch(text, seq++, f.patch); count++; }
				if (text !== f.want) throw new Error("the page rebuilt another text");
			}
		}
		console.log("rebuilt " + count);
	`, "rebuilt "+strconv.Itoa(patches))
}

func TestSSEPatchFallsBackToTheWholeText(t *testing.T) {
	base := []byte(`{"entries":[` + strings.Repeat(`{"id":"e1","text":"some text"},`, 50) + `{"id":"e2"}]}`)
	for name, c := range map[string][2][]byte{
		"first frame":    {nil, base},
		"encoding error": {base, nil},
		"mostly new":     {base, []byte(`{"entries":[` + strings.Repeat(`{"id":"e3","text":"other text"},`, 50) + `{"id":"e4"}]}`)},
		"invalid UTF-8":  {base, append([]byte(`{"x":"`+"\xff"), base...)},
	} {
		if patch := makeSSEPatch(c[0], c[1], 1); patch != nil {
			t.Errorf("%s: got a patch %s", name, patch)
		}
	}
}

type testFrame struct{ event, data string }

func openTestEvents(t *testing.T, url string) (<-chan testFrame, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	frames := make(chan testFrame, 256)
	go func() {
		defer res.Body.Close()
		defer close(frames)
		sc := bufio.NewScanner(res.Body)
		sc.Buffer(nil, 8<<20)
		var f testFrame
		for sc.Scan() {
			switch line := sc.Text(); {
			case strings.HasPrefix(line, "event: "):
				f.event = line[7:]
			case strings.HasPrefix(line, "data: "):
				f.data = line[6:]
			case line == "" && f.event != "":
				frames <- f
				f = testFrame{}
			}
		}
	}()
	return frames, cancel
}

func waitTestFrame(t *testing.T, frames <-chan testFrame, ok func(testFrame) bool) testFrame {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case f, open := <-frames:
			if !open {
				t.Fatal("stream closed")
			}
			if ok(f) {
				return f
			}
		case <-timeout:
			t.Fatal("no such frame")
		}
	}
}

func TestStateStreamSendsPatchesOnlyWhenAsked(t *testing.T) {
	sp := newRouterTestSuper(t, newFakeHerdr(t))
	sp.mu.Lock()
	for i := range 150 {
		sp.addEntryLocked("collie", mainThread, fmt.Sprintf("message %d %s", i, strings.Repeat("text ", 40)), "", "")
	}
	sp.mu.Unlock()
	srv := httptest.NewServer(http.HandlerFunc(sp.s.streamState))
	defer srv.Close()
	super := func(f testFrame) bool { return strings.HasPrefix(f.event, "super") }

	plain, stopPlain := openTestEvents(t, srv.URL+"/?workers=summary")
	defer stopPlain()
	patched, stopPatched := openTestEvents(t, srv.URL+"/?workers=summary&patch=1")
	defer stopPatched()
	text := waitTestFrame(t, patched, super)
	if text.event != "super" {
		t.Fatalf("the first frame is %s, want a whole one", text.event)
	}
	waitTestFrame(t, plain, super)

	const marker = "a message sent while both follow"
	if _, _, err := func() (*Entry, *Trigger, error) {
		sp.mu.Lock()
		defer sp.mu.Unlock()
		return sp.sayLocked(marker, "", "", "client-1")
	}(); err != nil {
		t.Fatal(err)
	}
	whole := waitTestFrame(t, plain, func(f testFrame) bool { return super(f) && strings.Contains(f.data, marker) })
	if whole.event != "super" {
		t.Fatalf("a page that did not ask got %s", whole.event)
	}
	rebuilt := text.data
	for !strings.Contains(rebuilt, marker) {
		f := waitTestFrame(t, patched, super)
		if f.event != "super-patch" {
			t.Fatalf("one message sent %d bytes again as %s", len(f.data), f.event)
		}
		if len(f.data) > len(whole.data)/10 {
			t.Fatalf("one message makes a patch of %d bytes for a text of %d", len(f.data), len(whole.data))
		}
		rebuilt = applySSEPatch(t, rebuilt, []byte(f.data))
	}

	// A new connection knows nothing: the hub starts over with a whole text.
	again, stopAgain := openTestEvents(t, srv.URL+"/?workers=summary&patch=1")
	defer stopAgain()
	if f := waitTestFrame(t, again, super); f.event != "super" || !strings.Contains(f.data, marker) {
		t.Fatalf("after reconnecting the first frame is %s", f.event)
	}
}

func BenchmarkSSEPatchOneNewEntry(b *testing.B) {
	view := superView{Workers: []*Worker{}}
	for i := range 200 {
		view.Entries = append(view.Entries, &Entry{ID: "e" + strconv.Itoa(i), Role: "collie", Thread: mainThread, Text: strings.Repeat("some 文字 ", 60)})
	}
	from, err := json.Marshal(view)
	if err != nil {
		b.Fatal(err)
	}
	view.Entries = append(view.Entries[1:], &Entry{ID: "e200", Text: "new"})
	to, err := json.Marshal(view)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(to)))
	b.ReportAllocs()
	for b.Loop() {
		if makeSSEPatch(from, to, 1) == nil {
			b.Fatal("no patch")
		}
	}
}

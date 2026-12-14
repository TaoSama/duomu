package collie

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeLarkMediaDownload answers +media-download like lark-cli: it writes the
// file next to --output with the detected extension and reports where.
func fakeLarkMediaDownload(t *testing.T, contentType string, body []byte, savedPath func(output string) string) (larkCommandRunner, *[][]string) {
	t.Helper()
	var calls [][]string
	return func(_ context.Context, args []string) ([]byte, error) {
		calls = append(calls, slices.Clone(args))
		output := larkFlag(args, "--output")
		path := savedPath(output)
		if err := os.WriteFile(output+".png", body, 0o600); err != nil {
			t.Fatal(err)
		}
		return []byte(fakeLarkEnvelope(t, "user", map[string]any{"content_type": contentType, "saved_path": path, "size_bytes": len(body)})), nil
	}, &calls
}

func TestLarkMediaServesOnlyMediaFromDocumentsTheReaderRead(t *testing.T) {
	sp, _, call := newLarkArtifactReadAPI(t)
	png := []byte("\x89PNG\r\n\x1a\nimage")
	run, calls := fakeLarkMediaDownload(t, "image/png", png, func(output string) string { return output + ".png" })
	sp.s.larkArtifactRun = run
	get := func(kind, token string) (int, string, http.Header) {
		rec := call("GET", "/api/super/lark-artifact/media?type="+kind+"&token="+token, nil)
		return rec.Code, rec.Body.String(), rec.Header()
	}

	if code, _, _ := get("image", "IMG1"); code != http.StatusNotFound || len(*calls) != 0 {
		t.Fatalf("ungranted image = %d, calls %v", code, *calls)
	}
	sp.s.larkMedia.grant(`<p>x</p><img id="b1" src="IMG1" caption="c"/><whiteboard id="w" token="WB1" width="1"></whiteboard><img src="../etc"/>`)
	code, body, header := get("image", "IMG1")
	if code != http.StatusOK || body != string(png) || header.Get("Content-Type") != "image/png" ||
		!strings.Contains(header.Get("Cache-Control"), "private") || header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("granted image = %d %q %v", code, body, header)
	}
	args := (*calls)[0]
	if args[0] != "docs" || args[1] != "+media-download" || larkFlag(args, "--token") != "IMG1" ||
		larkFlag(args, "--type") != "media" || larkFlag(args, "--as") != "user" {
		t.Fatalf("download args = %v", args)
	}
	if code, _, _ := get("whiteboard", "WB1"); code != http.StatusOK || larkFlag((*calls)[1], "--type") != "whiteboard" {
		t.Fatalf("whiteboard = %d, args %v", code, (*calls)[1])
	}
	// A token granted as a whiteboard is not an image, and bad input never reaches lark-cli.
	before := len(*calls)
	for _, q := range [][2]string{{"image", "WB1"}, {"file", "IMG1"}, {"image", "a%2Fb"}} {
		if code, _, _ := get(q[0], q[1]); code == http.StatusOK {
			t.Fatalf("media %v served", q)
		}
	}
	if len(*calls) != before {
		t.Fatalf("rejected media reached lark-cli: %v", (*calls)[before:])
	}
}

func TestLarkMediaRejectsNonImagesAndFilesOutsideItsDirectory(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "elsewhere.png")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		contentType string
		saved       func(string) string
	}{
		"not an image":  {"text/html", func(o string) string { return o + ".png" }},
		"outside dir":   {"image/png", func(string) string { return outside }},
		"parent escape": {"image/png", func(o string) string { return filepath.Join(filepath.Dir(o), "..", "x.png") }},
	} {
		run, _ := fakeLarkMediaDownload(t, tc.contentType, []byte("data"), tc.saved)
		s := &Server{larkArtifactRun: run}
		if data, _, err := s.localLarkMedia(t.Context(), "image", "IMG1"); err == nil || larkErrorStatus(err) != http.StatusBadGateway {
			t.Fatalf("%s: got %q, %v", name, data, err)
		}
	}
}

func TestLarkMediaDownloadsOnTheFeishuExtensionsComputer(t *testing.T) {
	sp, h, call := newLarkArtifactReadAPI(t)
	sp.s.herdr = newHerdr("", "hub", sp.s.home)
	hubRun, hubCalls := fakeLarkMediaDownload(t, "image/png", []byte("hub"), func(o string) string { return o + ".png" })
	sp.s.larkArtifactRun = hubRun
	nodeRun, nodeCalls := fakeLarkMediaDownload(t, "image/png", []byte("node image"), func(o string) string { return o + ".png" })
	sp.s.herdr.attach(&Machine{ID: "node-a", Online: true,
		client: nodeThroughTunnel((&Server{larkArtifactRun: nodeRun}).NodeRoutes())})
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Machine: "node-a"}
	h.mu.Unlock()
	sp.s.larkMedia.grant(`<img src="IMG1"/>`)
	rec := call("GET", "/api/super/lark-artifact/media?type=image&token=IMG1", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "node image" || len(*nodeCalls) != 1 || len(*hubCalls) != 0 {
		t.Fatalf("media via node = %d %q, node %v hub %v", rec.Code, rec.Body, *nodeCalls, *hubCalls)
	}
	// A node without the media route is an older Collie, not a broken image.
	sp.s.herdr.attach(&Machine{ID: "node-b", Online: true, client: nodeThroughTunnel(http.NewServeMux())})
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true, Machine: "node-b"}
	h.mu.Unlock()
	if rec := call("GET", "/api/super/lark-artifact/media?type=image&token=IMG1", nil); rec.Code != http.StatusServiceUnavailable ||
		!strings.Contains(rec.Body.String(), "版本较旧") {
		t.Fatalf("old node = %d %s", rec.Code, rec.Body)
	}
}

func TestLarkMediaGrantsForgetTheOldestBeyondTheCap(t *testing.T) {
	var g larkMediaGrants
	var b strings.Builder
	for i := range maxLarkMediaGrants + 10 {
		b.WriteString(`<img src="T` + strconv.Itoa(i) + `"/>`)
	}
	g.grant(b.String())
	if len(g.tokens) != maxLarkMediaGrants {
		t.Fatalf("grants = %d", len(g.tokens))
	}
}

func TestLarkReaderAllowsOnlyTheReadersSheetStyleReads(t *testing.T) {
	ok := []string{"sheets", "+cells-get", "--url", "https://team.feishu.cn/sheets/s", "--sheet-id", "t", "--range", "A1:B2",
		"--include", larkCellsInclude, "--max-chars", larkCellsMaxChars, "--jq", larkCellsJQ, "--as", "user", "--format", "json"}
	if !larkReadAllowed(ok) {
		t.Fatal("styled cell read refused")
	}
	info := []string{"sheets", "+sheet-info", "--url", "u", "--sheet-id", "t", "--jq", larkSheetInfoJQ, "--as", "user", "--format", "json"}
	if !larkReadAllowed(info) {
		t.Fatal("sheet layout read refused")
	}
	other := slices.Clone(ok)
	other[len(other)-5] = ".data"
	if larkReadAllowed(other) {
		t.Fatal("a different jq program was allowed")
	}
}

func TestStyledRangeCapsRowsAndCells(t *testing.T) {
	for in, want := range map[string]string{"A1:U203": "A1:U200", "B2:C3": "B2:C3", "A1:CV500": "A1:CV42", "bad": "", "A0:B2": ""} {
		cols := 21
		if strings.HasSuffix(in, "CV500") {
			cols = 100
		} else if in == "B2:C3" {
			cols = 2
		}
		if got := styledRange(in, cols); got != want {
			t.Errorf("styledRange(%q, %d) = %q; want %q", in, cols, got, want)
		}
	}
}

func TestLarkWorksheetSwitchKeepsTheWorkbookAndDropsTheRange(t *testing.T) {
	ref := mustLarkRef(t, "https://team.feishu.cn/sheets/sht1?sheet=tab1&range=A1:C4")
	got, err := withLarkWorksheet(ref, "tab2")
	if err != nil || got.share.URL != "https://team.feishu.cn/sheets/sht1?sheet=tab2" || got.token != ref.token {
		t.Fatalf("switch = %+v, %v", got.share, err)
	}
	if !strings.Contains(got.share.BrowserURL, "sheet=tab2") || strings.Contains(got.share.BrowserURL, "tab1") ||
		got.share.DesktopAppURL != got.share.URL || !strings.Contains(got.share.AppURL, "sheet%3Dtab2") {
		t.Fatalf("open links still point at the first worksheet: %+v", got.share)
	}
	if _, err := withLarkWorksheet(ref, "../x"); err == nil {
		t.Fatal("bad sheet id accepted")
	}
	if _, err := withLarkWorksheet(mustLarkRef(t, "https://team.feishu.cn/docx/doc1"), "tab2"); err == nil {
		t.Fatal("document accepted a worksheet")
	}
}

func TestLarkSheetReadCarriesTabsAndStyleAndSurvivesStyleFailure(t *testing.T) {
	workbook := fakeLarkArtifactReply{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "sht1", "title": "Roadmap",
		"sheets": []map[string]any{{"sheet_id": "tab1", "title": "Overview"}, {"sheet_id": "hid", "title": "Hidden", "is_hidden": true},
			{"sheet_id": "tab2", "title": "Details"}}})}
	csv := fakeLarkArtifactReply{raw: fakeLarkEnvelope(t, "user", map[string]any{"spreadsheet_token": "sht1", "sheet_id": "tab1",
		"annotated_csv": "[row=1] a,b", "actual_range": "A1:B1", "row_indices": []int{1}, "col_indices": []string{"A", "B"}})}
	layout := fakeLarkArtifactReply{raw: fakeLarkEnvelope(t, "user", map[string]any{"column_widths": []map[string]any{{"cols": "A:A", "width": 37}}})}
	cells := fakeLarkArtifactReply{raw: fakeLarkEnvelope(t, "user", map[string]any{"ranges": []any{}})}
	var mu sync.Mutex
	var cellArgs []string
	byCommand := func(replies map[string]fakeLarkArtifactReply) larkCommandRunner {
		return func(_ context.Context, args []string) ([]byte, error) {
			mu.Lock()
			defer mu.Unlock()
			if args[1] == "+cells-get" {
				cellArgs = slices.Clone(args)
			}
			r := replies[args[1]]
			return []byte(r.raw), r.err
		}
	}
	s := &Server{larkArtifactRun: byCommand(map[string]fakeLarkArtifactReply{
		"+workbook-info": workbook, "+csv-get": csv, "+sheet-info": layout, "+cells-get": cells})}
	got, err := s.readLarkArtifact(t.Context(), mustLarkRef(t, "https://team.feishu.cn/sheets/sht1?sheet=tab1"))
	if err != nil || len(got.Sheets) != 2 || got.Sheets[1].ID != "tab2" || got.SheetStyle == nil ||
		!strings.Contains(string(got.SheetStyle.Layout), `"width":37`) || got.SheetStyle.Cells == nil {
		t.Fatalf("sheet = %+v %+v, %v", got.Sheets, got.SheetStyle, err)
	}
	if larkFlag(cellArgs, "--range") != "A1:B1" || larkFlag(cellArgs, "--jq") != larkCellsJQ {
		t.Fatalf("styled read args = %v", cellArgs)
	}

	// Style reads failing (an older node) still return the plain sheet.
	s = &Server{larkArtifactRun: byCommand(map[string]fakeLarkArtifactReply{"+workbook-info": workbook, "+csv-get": csv,
		"+sheet-info": {raw: fakeLarkFailure("user", "api", "server_error", "boom")}, "+cells-get": {raw: "not json"}})}
	got, err = s.readLarkArtifact(t.Context(), mustLarkRef(t, "https://team.feishu.cn/sheets/sht1?sheet=tab1"))
	if err != nil || got.SheetStyle != nil || !strings.Contains(got.Content, "a,b") {
		t.Fatalf("degraded sheet = %+v, %v", got.SheetStyle, err)
	}
}

func TestReadLarkMediaFileResolvesSymlinksAndCapsSize(t *testing.T) {
	real := t.TempDir()
	if err := os.WriteFile(filepath.Join(real, "media.png"), []byte("png"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The temp dir reached through a link (macOS /var -> /private/var) and
	// lark-cli reporting the resolved path both still match.
	linked := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(real, linked); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{{linked, filepath.Join(real, "media.png")}, {real, filepath.Join(linked, "media.png")}} {
		if body, err := readLarkMediaFile(c[0], c[1]); err != nil || string(body) != "png" {
			t.Fatalf("dir %s saved %s: %q, %v", c[0], c[1], body, err)
		}
	}

	// A link inside the directory cannot lead to a file elsewhere.
	outside := filepath.Join(t.TempDir(), "secret.png")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(real, "escape.png")); err != nil {
		t.Fatal(err)
	}
	if body, err := readLarkMediaFile(real, filepath.Join(real, "escape.png")); err == nil {
		t.Fatalf("followed a link out of the directory: %q", body)
	}

	// Oversized files are refused before being read in.
	big, err := os.Create(filepath.Join(real, "big.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := big.Truncate(maxLarkMediaBytes + 1); err != nil {
		t.Fatal(err)
	}
	if err := big.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := readLarkMediaFile(real, filepath.Join(real, "big.png")); larkErrorStatus(err) != http.StatusBadGateway {
		t.Fatalf("oversized media: %v", err)
	}
}

package duomu

import (
	"net/url"
	"testing"
)

func TestLarkArtifactParsePreservesShareLocationAndOpenTargets(t *testing.T) {
	raw := "https://Team.Feishu.CN:443/sheets/sht_1?sheet=tab1&range=B2:C4&utm_source=mail&foo=a%20b#cell"
	ref, ok := parseLarkArtifact(raw)
	if !ok {
		t.Fatal("valid Feishu sheet was rejected")
	}
	if ref.canonical != "https://team.feishu.cn/sheets/sht_1" || ref.kind != "sheet" || ref.token != "sht_1" {
		t.Fatalf("parsed identity = %+v", ref)
	}
	if ref.share.URL != raw || ref.share.DesktopAppURL != raw {
		t.Fatalf("original share was not preserved: %+v", ref.share)
	}
	app, err := url.Parse(ref.share.AppURL)
	if err != nil || app.Host != "applink.feishu.cn" || app.Path != "/client/docs/open" || app.Query().Get("url") != raw {
		t.Fatalf("app link = %q, parsed = %+v, %v", ref.share.AppURL, app, err)
	}
	browser, err := url.Parse(ref.share.BrowserURL)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"sheet", "range", "foo", "utm_source", "lk_jump_to_browser", "lk_mobile_jump_to_browser"} {
		if !browser.Query().Has(key) {
			t.Errorf("browser URL lost %q: %s", key, ref.share.BrowserURL)
		}
	}
	if browser.Fragment != "cell" {
		t.Errorf("fragment = %q", browser.Fragment)
	}
	plain, _ := parseLarkArtifact("https://team.feishu.cn/docx/doc1")
	tracked, _ := parseLarkArtifact("https://team.feishu.cn/docx/doc1?utm_source=mail")
	if plain.share.ID != tracked.share.ID {
		t.Fatalf("tracking-only query changed share identity: %+v %+v", plain.share, tracked.share)
	}
}

func TestLarkArtifactRejectsLookalikesAndUnsafeURLs(t *testing.T) {
	for _, raw := range []string{
		"http://team.feishu.cn/docx/abc",
		"https://team.feishu.cn.evil.example/docx/abc",
		"https://evil.example/docx/abc",
		"https://user@team.feishu.cn/docx/abc",
		"https://team.feishu.cn:8443/docx/abc",
		"https://team.feishu.cn\\@evil.example/docx/abc",
		"https://team.feishu.cn/docx/a%2Fb",
		"https://team.feishu.cn/docx/",
		"https://team.feishu.cn/docx/abc/extra",
		"https://team.feishu.cn/docx/abc?x=%zz",
		"https://team.feishu.cn/docx/abc\nhttps://evil.example",
	} {
		if ref, ok := parseLarkArtifact(raw); ok {
			t.Errorf("accepted %q as %+v", raw, ref)
		}
	}
}

func TestDeliveryLarkArtifactsDeduplicateObjectButKeepEveryAnchor(t *testing.T) {
	files := newDeliveryArtifacts(&Server{home: t.TempDir()})
	first := "https://team.feishu.cn/sheets/sht1?sheet=one&range=A1:B2"
	second := "https://team.feishu.cn/sheets/sht1?sheet=two&range=C3:D4"
	files.references(t.TempDir(), "[first]("+first+") [second]("+second+")")
	files.references(t.TempDir(), "[duplicate](https://team.feishu.cn/sheets/sht1?sheet=one&range=A1:B2&utm_source=other)")
	files.references(t.TempDir(), "[other](https://other.feishu.cn/sheets/sht1?sheet=one&range=A1:B2)")
	files.references(t.TempDir(), "[not feishu](https://example.com/sheets/sht1)")
	if len(files.external) != 2 {
		t.Fatalf("external artifacts = %+v", files.external)
	}
	got := files.external[0]
	if len(got.Shares) != 2 || got.Shares[0].URL != first || got.Shares[1].URL != second {
		t.Fatalf("shares = %+v", got.Shares)
	}
	if got.ID == "" || got.Shares[0].ID == got.Shares[1].ID {
		t.Fatalf("unstable object/share IDs: %+v", got)
	}
	if got.URL != second {
		t.Fatalf("latest unique share should remain primary: %q", got.URL)
	}
}

func TestDeliveryLarkArtifactsRecognizeBareURLsWithoutDuplicatingMarkdown(t *testing.T) {
	files := newDeliveryArtifacts(&Server{home: t.TempDir()})
	const dotted = "https://team.feishu.cn/docx/dotted?foo=."
	files.references(t.TempDir(), "[markdown]("+dotted+")")
	files.references(t.TempDir(), "bare https://team.feishu.cn/docx/plain#block1。")
	files.references(t.TempDir(), "请看（https://team.feishu.cn/docx/chinese）")
	if len(files.external) != 3 {
		t.Fatalf("external artifacts = %+v", files.external)
	}
	for _, artifact := range files.external {
		if len(artifact.Shares) != 1 {
			t.Fatalf("duplicate or missing shares = %+v", artifact)
		}
		if artifact.ExternalToken == "dotted" && artifact.Shares[0].URL != dotted {
			t.Fatalf("markdown punctuation changed: %+v", artifact.Shares[0])
		}
		if artifact.ExternalToken == "plain" && artifact.Shares[0].URL != "https://team.feishu.cn/docx/plain#block1" {
			t.Fatalf("bare URL punctuation was retained: %+v", artifact.Shares[0])
		}
		if artifact.ExternalToken == "chinese" && artifact.Shares[0].URL != "https://team.feishu.cn/docx/chinese" {
			t.Fatalf("Chinese closing punctuation was retained: %+v", artifact.Shares[0])
		}
	}
}

func TestLarkArtifactGateTracksDisableAndUninstall(t *testing.T) {
	h := &extHost{cat: map[string]*ExtManifest{}, sets: map[string]ExtSetting{}}
	h.cat[larkxID] = &ExtManifest{ID: larkxID}
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true}
	s := &Server{}
	s.setExt(h)
	result := taskDelivery{ExternalArtifacts: []deliveryArtifact{{ID: "lark-test"}}}
	s.gateLarkArtifacts(&result)
	if len(result.ExternalArtifacts) != 1 {
		t.Fatal("enabled extension did not expose artifacts")
	}
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: false}
	h.mu.Unlock()
	s.gateLarkArtifacts(&result)
	if len(result.ExternalArtifacts) != 0 {
		t.Fatal("disabled extension left artifacts visible")
	}
	result.ExternalArtifacts = []deliveryArtifact{{ID: "lark-test"}}
	h.mu.Lock()
	h.sets[larkxID] = ExtSetting{ID: larkxID, Enabled: true}
	delete(h.cat, larkxID)
	h.mu.Unlock()
	s.gateLarkArtifacts(&result)
	if len(result.ExternalArtifacts) != 0 {
		t.Fatal("uninstalled extension left artifacts visible")
	}
}

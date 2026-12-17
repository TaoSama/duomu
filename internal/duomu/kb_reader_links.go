package duomu

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

// A browser reading archived evidence may follow its document links after the
// inbox window evicts the original message. Keep the proof scoped to the exact
// document, message and conversation, and short-lived like the archive view.
const kbReaderLinkLifetime = time.Hour

func (s *Server) kbReaderLinkSig(conv, message, canonical string, expiry int64) string {
	mac := hmac.New(sha256.New, []byte("duomu-kb-reader\n"+s.token))
	fmt.Fprintf(mac, "%q %q %q %d", conv, message, canonical, expiry)
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) validKBReaderLink(req larkArtifactReadRequest, ref larkArtifactRef) bool {
	exp, sig, ok := strings.Cut(req.ArchiveProof, ".")
	expiry, err := strconv.ParseInt(exp, 10, 64)
	if !ok || err != nil || expiry <= time.Now().Unix() || !strings.HasPrefix(req.Conv, larkxID+":") {
		return false
	}
	if s.sup == nil || !hmac.Equal([]byte(sig), []byte(s.kbReaderLinkSig(req.Conv, req.MessageID, ref.canonical, expiry))) {
		return false
	}
	enabled, status, _, _ := s.sup.kbStateView()
	if !enabled || status != kbStatusOn {
		return false
	}
	if p := s.kbPlacement; p != nil && p.view.Load().Machine != "" {
		allowed, err := p.sourcePermitted("ext:"+larkxID, req.Conv, req.MessageID)
		if err != nil {
			log.Printf("knowledge-base: check reader source: %v", err)
		}
		return err == nil && allowed
	}
	return true
}

func (s *Server) kbReaderLinks(conv string, msg *InboxMsg) map[string]string {
	expiry := time.Now().Add(kbReaderLinkLifetime).Unix()
	var links map[string]string
	add := func(raw string) {
		ref, ok := parseLarkArtifact(raw)
		if !ok || (ref.kind != "docx" && ref.kind != "sheet" && ref.kind != "wiki") {
			return
		}
		if links == nil {
			links = map[string]string{}
		}
		links[ref.canonical] = strconv.FormatInt(expiry, 10) + "." + s.kbReaderLinkSig(conv, msg.ID, ref.canonical, expiry)
	}
	var walkNodes func([]extproto.MessageNode)
	walkNodes = func(nodes []extproto.MessageNode) {
		for _, n := range nodes {
			add(n.URL)
			for _, url := range larkTextLinks(n.Text) {
				add(url)
			}
			walkNodes(n.Children)
		}
	}
	var walkView func(*extproto.MessageView)
	walkView = func(view *extproto.MessageView) {
		if view == nil {
			return
		}
		add(view.URL)
		walkNodes(view.Nodes)
		walkView(view.Original)
		if view.Forward != nil {
			for _, entry := range view.Forward.Entries {
				for _, url := range larkTextLinks(entry.Text) {
					add(url)
				}
				walkView(entry.View)
			}
		}
	}
	for _, url := range larkTextLinks(msg.Text) {
		add(url)
	}
	walkView(msg.View)
	return links
}

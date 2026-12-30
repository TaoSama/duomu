package duomu

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	downloadTicketMintPath = "/api/file/download-ticket"
	downloadTicketPrefix   = "/api/file/dl/"
	downloadTicketTTL      = 5 * time.Minute
	downloadTicketCap      = 256
)

type downloadTicket struct {
	path       string
	machine    string
	principal  string
	deviceHash string
	proofHash  [32]byte
	hasProof   bool
	expiresAt  time.Time
}

type downloadTicketStore struct {
	mu      sync.Mutex
	tickets map[string]downloadTicket
}

func (st *downloadTicketStore) issue(t downloadTicket) string {
	now := time.Now()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.tickets == nil {
		st.tickets = map[string]downloadTicket{}
	}
	for k, v := range st.tickets {
		if now.After(v.expiresAt) {
			delete(st.tickets, k)
		}
	}
	for len(st.tickets) >= downloadTicketCap {
		var oldestKey string
		var oldestExp time.Time
		for k, v := range st.tickets {
			if oldestKey == "" || v.expiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = v.expiresAt
			}
		}
		if oldestKey == "" {
			break
		}
		delete(st.tickets, oldestKey)
	}
	tok := randomToken()
	t.expiresAt = now.Add(downloadTicketTTL)
	st.tickets[tok] = t
	return tok
}

func (st *downloadTicketStore) setProof(tok string, proofHash [32]byte) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if t, ok := st.tickets[tok]; ok {
		t.proofHash = proofHash
		t.hasProof = true
		st.tickets[tok] = t
	}
}

func (st *downloadTicketStore) peek(tok string) (downloadTicket, bool) {
	if !validPreviewToken(tok) {
		return downloadTicket{}, false
	}
	now := time.Now()
	st.mu.Lock()
	defer st.mu.Unlock()
	t, ok := st.tickets[tok]
	if !ok {
		return downloadTicket{}, false
	}
	if now.After(t.expiresAt) {
		delete(st.tickets, tok)
		return downloadTicket{}, false
	}
	return t, true
}

func (st *downloadTicketStore) consume(tok string) bool {
	if !validPreviewToken(tok) {
		return false
	}
	now := time.Now()
	st.mu.Lock()
	defer st.mu.Unlock()
	t, ok := st.tickets[tok]
	if !ok {
		return false
	}
	delete(st.tickets, tok)
	return !now.After(t.expiresAt)
}

func downloadTicketProof(ticket, rawToken string) [32]byte {
	return sha256.Sum256([]byte("duomu-dl:" + ticket + ":" + rawToken))
}

func requestRawAuthToken(r *http.Request) string {
	if c, _, ok := requestTokenCookie(r); ok && cookieAllowed(r) {
		return c.Value
	}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	return ""
}

// mintDownloadTicket issues a short-lived, one-time, principal-bound native
// download URL so browsers without OPFS (e.g. mobile Safari) downloading from
// a remote Hub using Authorization headers can stream straight to disk without
// buffering hundreds of megabytes in JS memory.
func (s *Server) mintDownloadTicket(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	principal := s.xferPrincipal(r)
	if principal == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	var body struct {
		Path    string `json:"path"`
		Machine string `json:"machine"`
	}
	if !decode(w, r, &body) {
		return
	}
	p := strings.TrimSpace(body.Path)
	if p == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing file path"})
		return
	}
	var devHash string
	if master, d := s.identity(r); !master && d != nil {
		devHash = d.Hash
	}
	tok := s.dlTickets.issue(downloadTicket{
		path:       p,
		machine:    strings.TrimSpace(body.Machine),
		principal:  principal,
		deviceHash: devHash,
	})
	if rawTok := requestRawAuthToken(r); rawTok != "" {
		s.dlTickets.setProof(tok, downloadTicketProof(tok, rawTok))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"url":    downloadTicketPrefix + tok,
		"ticket": tok,
	})
}

func (s *Server) serveDownloadTicket(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	tok := r.PathValue("ticket")
	t, ok := s.dlTickets.peek(tok)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if t.deviceHash != "" && s.auths != nil && !s.auths.has(t.deviceHash) {
		s.dlTickets.consume(tok)
		http.NotFound(w, r)
		return
	}

	// Verify caller ownership BEFORE consuming the ticket so another user or
	// unauthenticated probe cannot steal or burn the minting browser's ticket.
	authorized := false
	reqPrincipal := s.xferPrincipal(r)
	if reqPrincipal != "" {
		if reqPrincipal != t.principal {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		authorized = true
	} else if r.Method == http.MethodPost && t.hasProof {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		gotHex := strings.ToLower(strings.TrimSpace(r.FormValue("proof")))
		if raw, err := hex.DecodeString(gotHex); err == nil && len(raw) == len(t.proofHash) {
			if subtle.ConstantTimeCompare(raw, t.proofHash[:]) == 1 {
				authorized = true
			}
		}
	}
	if !authorized {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	if r.Method != http.MethodHead {
		if !s.dlTickets.consume(tok) {
			http.NotFound(w, r)
			return
		}
	}
	q := url.Values{}
	q.Set("path", t.path)
	q.Set("download", "1")
	if t.machine != "" {
		q.Set("machine", t.machine)
	}
	r2 := r.Clone(r.Context())
	if r2.Method == http.MethodPost {
		r2.Method = http.MethodGet
		r2.Body = http.NoBody
		r2.GetBody = nil
		r2.ContentLength = 0
		r2.TransferEncoding = nil
		r2.Trailer = nil
		r2.Form = nil
		r2.PostForm = nil
		r2.MultipartForm = nil
		r2.Header.Del("Content-Length")
		r2.Header.Del("Content-Type")
		r2.Header.Del("Content-Encoding")
		r2.Header.Del("Transfer-Encoding")
		r2.Header.Del("Expect")
	}
	r2.URL.Path = "/api/file"
	r2.URL.RawQuery = q.Encode()
	s.routed(s.routeFile)(w, r2)
}

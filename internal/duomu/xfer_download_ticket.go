package duomu

import (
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

func (st *downloadTicketStore) take(tok string, consume bool) (downloadTicket, bool) {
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
	if consume {
		delete(st.tickets, tok)
	}
	return t, true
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
	writeJSON(w, http.StatusOK, map[string]any{
		"url": downloadTicketPrefix + tok,
	})
}

func (s *Server) serveDownloadTicket(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	tok := r.PathValue("ticket")
	consume := r.Method == http.MethodGet
	t, ok := s.dlTickets.take(tok, consume)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if t.deviceHash != "" && s.auths != nil && !s.auths.has(t.deviceHash) {
		http.NotFound(w, r)
		return
	}
	q := url.Values{}
	q.Set("path", t.path)
	q.Set("download", "1")
	if t.machine != "" {
		q.Set("machine", t.machine)
	}
	r2 := r.Clone(r.Context())
	r2.URL.Path = "/api/file"
	r2.URL.RawQuery = q.Encode()
	s.routed(s.routeFile)(w, r2)
}

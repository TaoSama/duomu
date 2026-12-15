package duomu

import (
	"net/http"
)

var (
	publicPrivacyHTML []byte
	publicSupportHTML []byte
)

// SetPublicPages stores the embedded public /privacy/ and /support/ HTML pages
// served without authentication so any Hub (and tests) can expose them with HTTP 200.
func SetPublicPages(privacyHTML, supportHTML []byte) {
	publicPrivacyHTML = privacyHTML
	publicSupportHTML = supportHTML
}

func (s *Server) publicPageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /privacy", servePublicHTML(&publicPrivacyHTML))
	mux.HandleFunc("GET /privacy/", servePublicHTML(&publicPrivacyHTML))
	mux.HandleFunc("GET /support", servePublicHTML(&publicSupportHTML))
	mux.HandleFunc("GET /support/", servePublicHTML(&publicSupportHTML))
}

func servePublicHTML(page *[]byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body := *page
		if len(body) == 0 {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
	}
}

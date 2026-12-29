package duomu

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
)

// sessionAccount names who a request is signed in as, so that a page can tell
// signing in again from somebody else signing in (web/app-account.js). It is no
// credential: a paired device's id, or a digest of the master token.
func (s *Server) sessionAccount(r *http.Request) string {
	master, d := s.identity(r)
	if master {
		sum := sha256.Sum256([]byte("duomu-account\x00" + s.token))
		return hex.EncodeToString(sum[:16])
	}
	if d == nil {
		return ""
	}
	return d.ID
}

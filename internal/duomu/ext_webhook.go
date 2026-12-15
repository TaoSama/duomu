package duomu

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/extproto"
)

const (
	managedGitHubID       = "github"
	managedGitHubPath     = "/hooks/managed/github/"
	managedIdentityKey    = "github_webhook_identity"
	managedStateKey       = "github_webhook_state"
	managedIdentityMaxAge = 15 * time.Minute
)

var (
	githubAccountName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)
	githubHookRepo    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,99}/[A-Za-z0-9_.-]{1,100}$`)
)

type managedWebhookIdentity struct {
	extproto.WebhookIdentity
	VerifiedAt time.Time `json:"verified_at"`
}

func (m *ExtManifest) hasManagedWebhook() bool {
	return m.ID == managedGitHubID && m.has(extproto.CapManagedWebhook)
}

func (s *Server) managedWebhookDigest(label string) []byte {
	mac := hmac.New(sha256.New, []byte(s.token))
	mac.Write([]byte("collie-managed-webhook/github/" + label))
	return mac.Sum(nil)
}

func (s *Server) managedWebhookInstance() string {
	return hex.EncodeToString(s.managedWebhookDigest("instance")[:12])
}

func (s *Server) managedWebhookSecret(epoch uint64) string {
	return hex.EncodeToString(s.managedWebhookDigest(fmt.Sprintf("secret/%d", epoch)))
}

func (s *Server) githubWebhookEndpoint(epoch uint64) (extproto.WebhookEndpoint, error) {
	for _, raw := range s.publicURLs {
		base, err := url.Parse(strings.TrimSpace(raw))
		if err != nil || !isPublicHTTPSOrigin(base) {
			continue
		}
		base.Path = managedGitHubPath + s.managedWebhookInstance()
		base.RawPath = ""
		return extproto.WebhookEndpoint{URL: base.String(), Secret: s.managedWebhookSecret(epoch)}, nil
	}
	return extproto.WebhookEndpoint{}, extproto.Errorf(extproto.ErrNotReady, "请用 --url 为 Collie Hub 配置不带子路径的公网 HTTPS 地址")
}

func (r *extRun) webhookEndpoint(params json.RawMessage) (any, error) {
	h := r.h
	if !r.man.hasManagedWebhook() || r.set.Machine != "" || h.s.token == "" {
		return nil, extproto.Errorf(extproto.ErrUnknownMethod, "managed webhook is unavailable to this extension")
	}
	var identity extproto.WebhookIdentity
	if len(params) > 128<<10 || json.Unmarshal(params, &identity) != nil || !githubAccountName.MatchString(identity.Login) ||
		len(identity.TeamIDs) > 4000 || slices.ContainsFunc(identity.TeamIDs, func(id int64) bool { return id <= 0 }) {
		return nil, extproto.Errorf(extproto.ErrInvalidParams, "invalid GitHub account or team IDs")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runs[r.man.ID] != r || !h.sets[r.man.ID].Enabled || h.githubWebhook.Revoked {
		return nil, extproto.Errorf(extproto.ErrHubUnavailable, "extension connection is no longer active")
	}
	endpoint, err := h.s.githubWebhookEndpoint(h.githubWebhook.Epoch)
	if err != nil {
		return nil, err
	}
	if err := h.rememberGitHubWebhookReposLocked(identity.Repos); err != nil {
		return nil, extproto.Errorf(extproto.ErrInternal, "could not save GitHub webhook inventory")
	}
	identity.Repos = nil
	raw, err := json.Marshal(managedWebhookIdentity{WebhookIdentity: identity, VerifiedAt: time.Now()})
	if err != nil {
		return nil, extproto.Errorf(extproto.ErrInternal, "could not encode GitHub account")
	}
	if err := h.store.writeKV(managedIdentityKey, string(raw)); err != nil {
		return nil, extproto.Errorf(extproto.ErrInternal, "could not save GitHub account")
	}
	return endpoint, nil
}

package duomu

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/TaoSama/duomu/internal/apns"
)

const (
	apnsModeRelay    = "relay"
	apnsModeDirect   = "direct"
	apnsModeDisabled = "disabled"

	apnsTimeout                = 10 * time.Second
	apnsLiveFreshness          = 7 * time.Minute
	apnsLiveRefreshInterval    = 5 * time.Minute
	apnsLiveMaxAge             = 7*time.Hour + 30*time.Minute
	apnsLiveMinInterval        = 5 * time.Second
	apnsLiveStartCooldown      = 60 * time.Second
	apnsAnomalyExclusiveWindow = 15 * time.Minute
	apnsMaxPendingAlerts       = 16
)

var (
	apnsLiveRetryBase = 5 * time.Second
	apnsLiveRetryMax  = 60 * time.Second
	errAPNSRevoked    = errors.New("apns registration revoked")
)

// apnsReg is one iOS device's APNs registration (alert token + optional
// ActivityKit push-to-start and active Live Activity update tokens).
type apnsReg struct {
	ID                       string           `json:"id"`
	Device                   string           `json:"device"` // paired Device.ID, "" for master token
	DeviceHash               string           `json:"device_hash,omitempty"`
	HubOrigin                string           `json:"hub_origin,omitempty"`
	DeviceToken              string           `json:"device_token,omitempty"`
	ActivityPushToStartToken string           `json:"activity_push_to_start_token,omitempty"`
	ActivityUpdateToken      string           `json:"activity_update_token,omitempty"`
	ActivityID               string           `json:"activity_id,omitempty"`
	ActivityStartedAt        time.Time        `json:"activity_started_at,omitzero"`
	Environment              apns.Environment `json:"environment"`
	BundleID                 string           `json:"bundle_id,omitempty"`
	PrivacyLockscreen        bool             `json:"privacy_lockscreen,omitempty"`
	LiveActivityEnabled      bool             `json:"live_activity_enabled"`
	LiveRunningEnabled       *bool            `json:"live_running_enabled,omitempty"`
	AlertsEnabled            bool             `json:"alerts_enabled"`
	CreatedAt                time.Time        `json:"created_at"`
	UpdatedAt                time.Time        `json:"updated_at"`
	LastHeartbeatAt          time.Time        `json:"last_heartbeat_at"`
}

func (r apnsReg) hasAnyToken() bool {
	return r.DeviceToken != "" || r.ActivityPushToStartToken != "" || r.ActivityUpdateToken != ""
}

func (r apnsReg) liveRunningEnabled() bool {
	return r.LiveRunningEnabled == nil || *r.LiveRunningEnabled
}

// apnsDeviceLiveState tracks confirmed Live Activity deliveries and backoff per device.
type apnsDeviceLiveState struct {
	lastSig         string
	lastEvent       apns.LiveEvent
	lastDeliveredAt time.Time
	lastStartAt     time.Time
	startPending    bool
	retryAfter      time.Time
	failCount       int
}

// apnsPush manages iOS APNs registrations, alert delivery, and Live Activity syncing.
type apnsPush struct {
	db        *sql.DB
	client    *http.Client
	hubID     string
	authCheck func(deviceID, deviceHash string) bool

	mode        string
	relayURL    string
	relayBundle string
	relayToken  string
	relaySecret string
	direct      *apns.DirectSender
	nowFn       func() time.Time

	mu               sync.Mutex
	regs             map[string]*apnsReg
	last             map[string]pushResult
	pendingAlerts    []pushNote // APNs-only completion / error alerts
	deviceLive       map[string]*apnsDeviceLiveState
	anomalyEnteredAt map[string]time.Time
	inflight         map[string]map[uint64]context.CancelFunc
	inflightSeq      uint64
	liveSyncing      bool
}

func apnsHubID(vapidPub string) string {
	sum := sha256.Sum256([]byte("duomu-apns-hub:" + vapidPub))
	return hex.EncodeToString(sum[:16])
}

// apnsMasterRegID derives an opaque, non-reversible registration ID for
// master-token mode so raw APNs tokens never become registration IDs or logs.
func apnsMasterRegID(token string) string {
	t := strings.ToLower(strings.TrimSpace(token))
	if t == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("duomu-apns-master:" + t))
	return "master-" + hex.EncodeToString(sum[:8])
}

// apnsLogID ensures any registration identifier emitted to logs is free of raw APNs tokens.
func apnsLogID(id string) string {
	if strings.HasPrefix(id, "master:") {
		return apnsMasterRegID(strings.TrimPrefix(id, "master:"))
	}
	return apns.RedactTokens(id)
}

func newAPNSPush(db *sql.DB, hubID string) (*apnsPush, error) {
	ap := &apnsPush{
		db:               db,
		client:           &http.Client{Timeout: apnsTimeout},
		hubID:            hubID,
		regs:             map[string]*apnsReg{},
		last:             map[string]pushResult{},
		deviceLive:       map[string]*apnsDeviceLiveState{},
		anomalyEnteredAt: map[string]time.Time{},
		inflight:         map[string]map[uint64]context.CancelFunc{},
	}
	if err := ap.configureFromEnv(); err != nil {
		log.Printf("apns: %v; falling back to disabled", err)
		ap.mode = apnsModeDisabled
	}
	if db != nil {
		var legacyMasterIDs []string
		if err := loadRows(db, `SELECT data FROM apns_tokens`, func(r *apnsReg) {
			if r.ID == "" || !r.hasAnyToken() {
				return
			}
			if strings.HasPrefix(r.ID, "master:") {
				legacyMasterIDs = append(legacyMasterIDs, r.ID)
				r.ID = apnsMasterRegID(strings.TrimPrefix(r.ID, "master:"))
			}
			ap.regs[r.ID] = r
		}); err != nil {
			return nil, err
		}
		for _, oldID := range legacyMasterIDs {
			_, _ = db.Exec(`DELETE FROM apns_tokens WHERE id=?`, oldID)
			if r := ap.regs[apnsMasterRegID(strings.TrimPrefix(oldID, "master:"))]; r != nil {
				_ = ap.saveLocked(r)
			}
		}
	}
	return ap, nil
}

func (ap *apnsPush) configureFromEnv() error {
	relayRaw := strings.TrimSpace(duomuEnv("APNS_RELAY"))
	keyPath := strings.TrimSpace(duomuEnv("APNS_KEY_PATH"))
	keyPEM := strings.TrimSpace(duomuEnv("APNS_KEY_PEM"))
	keyID := strings.TrimSpace(duomuEnv("APNS_KEY_ID"))
	teamID := strings.TrimSpace(duomuEnv("APNS_TEAM_ID"))
	bundleID := strings.TrimSpace(duomuEnv("APNS_BUNDLE_ID"))
	switch strings.ToLower(relayRaw) {
	case "off", "none", "disabled", "0", "false":
		ap.mode = apnsModeDisabled
		return nil
	}

	// Direct APNs mode when a .p8 key is explicitly configured and no relay URL overrides it.
	if strings.EqualFold(relayRaw, "direct") || (relayRaw == "" && (keyPath != "" || keyPEM != "" || keyID != "" || teamID != "")) {
		if keyPath == "" && keyPEM == "" {
			return errors.New("direct APNs requires DUOMU_APNS_KEY_PATH or DUOMU_APNS_KEY_PEM")
		}
		if bundleID == "" {
			bundleID = apns.DefaultBundleID
		}
		var (
			signer *apns.TokenSigner
			err    error
		)
		if keyPEM != "" {
			signer, err = apns.NewTokenSigner([]byte(keyPEM), keyID, teamID)
		} else {
			signer, err = apns.NewTokenSignerFromFile(keyPath, keyID, teamID)
		}
		if err != nil {
			return fmt.Errorf("direct config invalid: %w", err)
		}
		var extraBundles []string
		if rawExtra := strings.TrimSpace(duomuEnv("APNS_ALLOWED_BUNDLE_IDS")); rawExtra != "" {
			for _, part := range strings.Split(rawExtra, ",") {
				if part = strings.TrimSpace(part); part != "" {
					extraBundles = append(extraBundles, part)
				}
			}
		}
		sender, err := apns.NewDirectSender(signer, bundleID, extraBundles)
		if err != nil {
			return fmt.Errorf("direct sender invalid: %w", err)
		}
		ap.mode = apnsModeDirect
		ap.direct = sender
		return nil
	}

	if relayRaw == "" {
		ap.mode = apnsModeDisabled
		return nil
	}
	u, err := url.Parse(relayRaw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return errors.New("DUOMU_APNS_RELAY must be an HTTP(S) URL with a hostname and without userinfo or a fragment")
	}
	if bundleID != "" {
		bundleID, err = apns.ValidateBundleID(bundleID)
		if err != nil {
			return fmt.Errorf("relay bundle ID invalid: %w", err)
		}
	}
	ap.mode = apnsModeRelay
	ap.relayURL = relayRaw
	ap.relayBundle = bundleID
	ap.relayToken = strings.TrimSpace(duomuEnv("APNS_RELAY_TOKEN"))
	ap.relaySecret = strings.TrimSpace(duomuEnv("APNS_RELAY_SECRET"))
	return nil
}

func (ap *apnsPush) now() time.Time {
	if ap != nil && ap.nowFn != nil {
		return ap.nowFn()
	}
	return time.Now()
}

func (ap *apnsPush) enabled() bool {
	return ap != nil && (ap.mode == apnsModeDirect || ap.mode == apnsModeRelay)
}

func (ap *apnsPush) hasAlert() bool {
	if !ap.enabled() {
		return false
	}
	ap.mu.Lock()
	defer ap.mu.Unlock()
	for _, r := range ap.regs {
		if r.AlertsEnabled && r.DeviceToken != "" {
			return true
		}
	}
	return false
}

func (ap *apnsPush) hasLiveActivity() bool {
	if !ap.enabled() {
		return false
	}
	ap.mu.Lock()
	defer ap.mu.Unlock()
	for _, r := range ap.regs {
		if r.LiveActivityEnabled && (r.ActivityUpdateToken != "" || r.ActivityPushToStartToken != "") {
			return true
		}
	}
	return false
}

func (ap *apnsPush) get(id string) *apnsReg {
	if ap == nil || id == "" {
		return nil
	}
	ap.mu.Lock()
	defer ap.mu.Unlock()
	if r := ap.regs[id]; r != nil {
		c := *r
		return &c
	}
	return nil
}

func (ap *apnsPush) lastResult(id string) *pushResult {
	if ap == nil || id == "" {
		return nil
	}
	ap.mu.Lock()
	defer ap.mu.Unlock()
	if res, ok := ap.last[id]; ok {
		return &res
	}
	return nil
}

func (ap *apnsPush) saveLocked(r *apnsReg) error {
	if ap.db == nil {
		return nil
	}
	b, _ := json.Marshal(r)
	_, err := ap.db.Exec(`INSERT INTO apns_tokens(id, device, data) VALUES(?,?,?)
		ON CONFLICT(id) DO UPDATE SET device=excluded.device, data=excluded.data`, r.ID, r.Device, string(b))
	return err
}

func (ap *apnsPush) cancelInflightLocked(id string) {
	if cancels := ap.inflight[id]; len(cancels) > 0 {
		for _, cancel := range cancels {
			cancel()
		}
		delete(ap.inflight, id)
	}
}

func (ap *apnsPush) trackInflightLocked(ctx context.Context, id string) (context.Context, func()) {
	dctx, cancel := context.WithCancel(ctx)
	ap.inflightSeq++
	seq := ap.inflightSeq
	if ap.inflight[id] == nil {
		ap.inflight[id] = map[uint64]context.CancelFunc{}
	}
	ap.inflight[id][seq] = cancel
	done := func() {
		cancel()
		ap.mu.Lock()
		if m := ap.inflight[id]; m != nil {
			delete(m, seq)
			if len(m) == 0 {
				delete(ap.inflight, id)
			}
		}
		ap.mu.Unlock()
	}
	return dctx, done
}

func (ap *apnsPush) isRegActiveLocked(r *apnsReg) bool {
	if r == nil {
		return false
	}
	if r.Device == "" || ap.authCheck == nil {
		return true
	}
	return ap.authCheck(r.Device, r.DeviceHash)
}

func (ap *apnsPush) registerWaiter(ctx context.Context, id string) (context.Context, func(), bool) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	cur := ap.regs[id]
	if cur == nil {
		return nil, nil, false
	}
	if !ap.isRegActiveLocked(cur) {
		ap.deleteLocked(id)
		return nil, nil, false
	}
	dctx, done := ap.trackInflightLocked(ctx, id)
	return dctx, done, true
}

func (ap *apnsPush) beginAlertDelivery(ctx context.Context, id, expectedToken string, force bool) (apnsReg, context.Context, func(), error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	cur := ap.regs[id]
	if cur == nil {
		return apnsReg{}, nil, nil, errAPNSRevoked
	}
	if !ap.isRegActiveLocked(cur) {
		ap.deleteLocked(id)
		return apnsReg{}, nil, nil, errAPNSRevoked
	}
	if cur.DeviceToken == "" || (expectedToken != "" && cur.DeviceToken != expectedToken) || (!force && !cur.AlertsEnabled) {
		return apnsReg{}, nil, nil, errAPNSRevoked
	}
	dctx, done := ap.trackInflightLocked(ctx, id)
	return *cur, dctx, done, nil
}

func (ap *apnsPush) beginLiveDelivery(ctx context.Context, id string, event apns.LiveEvent, expectedToken, stateKind string, force bool) (apnsReg, context.Context, func(), error) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	cur := ap.regs[id]
	if cur == nil {
		return apnsReg{}, nil, nil, errAPNSRevoked
	}
	if !ap.isRegActiveLocked(cur) {
		ap.deleteLocked(id)
		return apnsReg{}, nil, nil, errAPNSRevoked
	}
	var tok string
	switch event {
	case apns.LiveEventStart:
		tok = cur.ActivityPushToStartToken
	case apns.LiveEventUpdate, apns.LiveEventEnd:
		tok = cur.ActivityUpdateToken
	default:
		return apnsReg{}, nil, nil, fmt.Errorf("unknown live event %q", event)
	}
	if tok == "" || (expectedToken != "" && tok != expectedToken) {
		return apnsReg{}, nil, nil, errAPNSRevoked
	}
	if !force && event != apns.LiveEventEnd {
		if !cur.LiveActivityEnabled {
			return apnsReg{}, nil, nil, errAPNSRevoked
		}
		if stateKind == "running" && !cur.liveRunningEnabled() {
			return apnsReg{}, nil, nil, errAPNSRevoked
		}
	}
	dctx, done := ap.trackInflightLocked(ctx, id)
	return *cur, dctx, done, nil
}

func (ap *apnsPush) deleteLocked(id string) {
	ap.cancelInflightLocked(id)
	if ap.db != nil {
		if _, err := ap.db.Exec(`DELETE FROM apns_tokens WHERE id=?`, id); err != nil {
			log.Printf("apns: forget %s: %v", apnsLogID(id), err)
		}
	}
	delete(ap.regs, id)
	delete(ap.last, id)
	delete(ap.deviceLive, id)
}

func (ap *apnsPush) resetDeviceLiveLocked(id string) {
	if st := ap.deviceLive[id]; st != nil {
		st.lastSig = ""
		st.startPending = false
		st.retryAfter = time.Time{}
		st.failCount = 0
	}
}

func (ap *apnsPush) remove(id string) {
	if ap == nil || id == "" {
		return
	}
	ap.mu.Lock()
	defer ap.mu.Unlock()
	ap.deleteLocked(id)
}

func (ap *apnsPush) clearActivity(id string) bool {
	if ap == nil || id == "" {
		return false
	}
	ap.mu.Lock()
	defer ap.mu.Unlock()
	r := ap.regs[id]
	if r == nil {
		return false
	}
	r.ActivityPushToStartToken = ""
	r.ActivityUpdateToken = ""
	r.ActivityID = ""
	r.ActivityStartedAt = time.Time{}
	r.UpdatedAt = ap.now()
	delete(ap.deviceLive, id)
	if !r.hasAnyToken() {
		ap.deleteLocked(id)
		return true
	}
	if err := ap.saveLocked(r); err != nil {
		log.Printf("apns: clear activity %s: %v", apnsLogID(id), err)
	}
	return true
}

// dropDevice removes all APNs registrations associated with a revoked or evicted
// device and immediately cancels any in-flight APNs deliveries for it.
func (ap *apnsPush) dropDevice(deviceID string) {
	if ap == nil || deviceID == "" {
		return
	}
	ap.mu.Lock()
	defer ap.mu.Unlock()
	ap.cancelInflightLocked(deviceID)
	if ap.db != nil {
		if _, err := ap.db.Exec(`DELETE FROM apns_tokens WHERE device=?`, deviceID); err != nil {
			log.Printf("apns: forget device %s: %v", apnsLogID(deviceID), err)
		}
	}
	for id, r := range ap.regs {
		if r.Device == deviceID {
			ap.cancelInflightLocked(id)
			delete(ap.regs, id)
			delete(ap.last, id)
			delete(ap.deviceLive, id)
		}
	}
}

func (ap *apnsPush) clearInvalidToken(id string, kind string, badToken string) {
	ap.mu.Lock()
	defer ap.mu.Unlock()
	r := ap.regs[id]
	if r == nil {
		return
	}
	changed := false
	switch kind {
	case "device":
		if r.DeviceToken == badToken {
			r.DeviceToken = ""
			changed = true
		}
	case "start":
		if r.ActivityPushToStartToken == badToken {
			r.ActivityPushToStartToken = ""
			ap.resetDeviceLiveLocked(id)
			changed = true
		}
	case "update":
		if r.ActivityUpdateToken == badToken {
			r.ActivityUpdateToken = ""
			r.ActivityID = ""
			r.ActivityStartedAt = time.Time{}
			ap.resetDeviceLiveLocked(id)
			changed = true
		}
	}
	if !changed {
		return
	}
	r.UpdatedAt = ap.now()
	if !r.hasAnyToken() {
		ap.deleteLocked(id)
		return
	}
	if err := ap.saveLocked(r); err != nil {
		log.Printf("apns: prune token %s: %v", apnsLogID(id), err)
	}
}

func (ap *apnsPush) queueAlert(n pushNote) {
	if !ap.hasAlert() {
		return
	}
	ap.mu.Lock()
	defer ap.mu.Unlock()
	if len(ap.pendingAlerts) >= apnsMaxPendingAlerts {
		ap.pendingAlerts = ap.pendingAlerts[1:]
	}
	ap.pendingAlerts = append(ap.pendingAlerts, n)
}

func (ap *apnsPush) hasPendingAlerts() bool {
	if ap == nil {
		return false
	}
	ap.mu.Lock()
	defer ap.mu.Unlock()
	return len(ap.pendingAlerts) > 0
}

func (ap *apnsPush) takePendingAlerts() []pushNote {
	if ap == nil {
		return nil
	}
	ap.mu.Lock()
	defer ap.mu.Unlock()
	out := ap.pendingAlerts
	ap.pendingAlerts = nil
	return out
}

func (ap *apnsPush) sendEnvelope(ctx context.Context, req apns.RelayRequest) (apns.RelayResponse, error) {
	switch ap.mode {
	case apnsModeDirect:
		if ap.direct == nil {
			return apns.RelayResponse{Status: http.StatusServiceUnavailable, Error: "apns direct sender unavailable"}, errors.New("apns direct sender unavailable")
		}
		res, err := ap.direct.Send(ctx, req)
		res.Error = apns.RedactTokens(res.Error)
		res.Reason = apns.RedactTokens(res.Reason)
		if err != nil {
			return res, errors.New(apns.RedactTokens(err.Error()))
		}
		return res, nil

	case apnsModeRelay:
		if req.BundleID == "" {
			req.BundleID = ap.relayBundle
		}
		body, err := json.Marshal(req)
		if err != nil {
			return apns.RelayResponse{Status: http.StatusBadRequest, Error: "encode apns request failed"}, errors.New("encode apns request failed")
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, ap.relayURL, bytes.NewReader(body))
		if err != nil {
			msg := apns.SanitizeTransportError("apns relay", err)
			return apns.RelayResponse{Status: http.StatusBadGateway, Error: msg}, errors.New(msg)
		}
		httpReq.Header.Set("Content-Type", "application/json")
		if ap.hubID != "" {
			httpReq.Header.Set(apns.HeaderHubID, ap.hubID)
		}
		if ap.relayToken != "" {
			httpReq.Header.Set("Authorization", "Bearer "+ap.relayToken)
		}
		if ap.relaySecret != "" {
			ts := ap.now().Unix()
			httpReq.Header.Set(apns.HeaderTimestamp, strconv.FormatInt(ts, 10))
			httpReq.Header.Set(apns.HeaderSignature, apns.SignRelayBody(ap.relaySecret, ts, body))
		}
		resp, err := ap.client.Do(httpReq)
		if err != nil {
			msg := apns.SanitizeTransportError("apns relay", err)
			return apns.RelayResponse{Status: 0, Error: msg}, errors.New(msg)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var out apns.RelayResponse
		_ = json.Unmarshal(raw, &out)
		if out.Status == 0 {
			out.Status = resp.StatusCode
		}
		out.Error = apns.RedactTokens(out.Error)
		out.Reason = apns.RedactTokens(out.Reason)
		if resp.StatusCode == http.StatusOK && out.OK {
			return out, nil
		}
		if resp.StatusCode == http.StatusGone {
			out.Unregister = true
		}
		msg := out.Error
		if msg == "" {
			msg = out.Reason
		}
		if msg == "" {
			msg = resp.Status
		}
		msg = apns.RedactTokens(msg)
		out.Error = msg
		return out, fmt.Errorf("apns relay %d: %s", out.Status, msg)

	default:
		return apns.RelayResponse{Status: http.StatusServiceUnavailable, Error: "apns disabled"}, errors.New("apns disabled")
	}
}

func (ap *apnsPush) recordResult(id string, status int, err error) {
	res := pushResult{At: ap.now(), Status: status}
	if err != nil {
		res.Error = clip(apns.RedactTokens(err.Error()), 200)
	}
	ap.mu.Lock()
	if ap.regs[id] != nil {
		ap.last[id] = res
	}
	ap.mu.Unlock()
}

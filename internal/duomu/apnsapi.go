package duomu

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/TaoSama/duomu/internal/apns"
)

// apnsTestMaxDelay caps optional delay_sec on POST /api/push/apns/test.
var apnsTestMaxDelay = 10 * time.Second

func (s *Server) apnsRoutes(mux *http.ServeMux) {
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.auth(h)) }
	api("GET /api/push/apns", s.apnsStatus)
	api("POST /api/push/apns/register", s.apnsRegister)
	api("POST /api/push/apns/heartbeat", s.apnsHeartbeat)
	api("POST /api/push/apns/unregister", s.apnsUnregister)
	api("POST /api/push/apns/test", s.apnsTest)
}

// apnsIdentity resolves the caller's APNs registration identity.
// Paired devices always bind to their Device.ID and Device.Hash.
// Master-token mode is ONLY permitted when explicitly authenticated as the
// master token (never as a fallback for a revoked device), and uses an opaque
// hashed ID so raw APNs tokens never appear in registration IDs or logs.
func (s *Server) apnsIdentity(r *http.Request, fallbackToken string) (id, device, deviceHash string, master, ok bool) {
	master, d := s.identity(r)
	if d != nil {
		return d.ID, d.ID, d.Hash, false, true
	}
	if master {
		if fallbackToken != "" {
			return apnsMasterRegID(fallbackToken), "", "", true, true
		}
		return "", "", "", true, true
	}
	return "", "", "", false, false
}

// canonicalHTTPSOrigin validates and normalizes a Hub HTTPS origin matching
// Swift `HubOrigin.canonicalOrigin` 1:1.
func canonicalHTTPSOrigin(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("invalid hub_origin %q: must be canonical https://host[:port]", raw)
	}
	host := strings.ToLower(u.Hostname())
	portPart := ""
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return "", fmt.Errorf("invalid hub_origin port %q", p)
		}
		if n != 443 {
			portPart = ":" + strconv.Itoa(n)
		}
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return "https://" + host + portPart, nil
}

func firstForwardedToken(v string) string {
	if i := strings.IndexByte(v, ','); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v)
}

// resolveAPNSHubOrigin determines the canonical HTTPS origin for quick-ack
// Live Activity scope checks. Explicit client hub_origin wins (validated),
// followed by HTTPS request host/forwarded host, then Hub's configured public
// HTTPS URLs.
func (s *Server) resolveAPNSHubOrigin(r *http.Request, explicit string) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		return canonicalHTTPSOrigin(explicit)
	}
	if r != nil && (r.TLS != nil || strings.EqualFold(firstForwardedToken(r.Header.Get("X-Forwarded-Proto")), "https")) {
		host := firstForwardedToken(r.Header.Get("X-Forwarded-Host"))
		if host == "" {
			host = strings.TrimSpace(r.Host)
		}
		if host != "" {
			if origin, err := canonicalHTTPSOrigin("https://" + host); err == nil {
				return origin, nil
			}
		}
	}
	if addr := s.pairingHTTPSAddress(); addr != "" {
		if origin, err := canonicalHTTPSOrigin(addr); err == nil {
			return origin, nil
		}
	}
	for _, raw := range s.publicURLs {
		if origin, err := canonicalHTTPSOrigin(raw); err == nil {
			return origin, nil
		}
	}
	return "", nil
}

// applyAPNSActivityUpdateLocked updates a registration's active Live Activity
// fields while preserving ActivityStartedAt across update-token rotations for
// the same ActivityID (resetting the 7.5h renewal clock only when a genuinely
// new activity starts or after an explicit clear).
func applyAPNSActivityUpdateLocked(ap *apnsPush, id string, reg *apnsReg, updateTok, rawActivityID string, clear bool, now time.Time) {
	if clear {
		reg.ActivityUpdateToken = ""
		reg.ActivityID = ""
		reg.ActivityStartedAt = time.Time{}
		ap.resetDeviceLiveLocked(id)
	}
	aid := clip(strings.TrimSpace(rawActivityID), 80)
	if updateTok != "" {
		changed := reg.ActivityUpdateToken != updateTok || (aid != "" && reg.ActivityID != aid)
		if reg.ActivityStartedAt.IsZero() || (aid != "" && reg.ActivityID != "" && aid != reg.ActivityID) {
			reg.ActivityStartedAt = now
		}
		reg.ActivityUpdateToken = updateTok
		if aid != "" {
			reg.ActivityID = aid
		}
		if changed {
			ap.resetDeviceLiveLocked(id)
		} else if st := ap.deviceLive[id]; st != nil {
			st.startPending = false
		}
	} else if aid != "" && !clear {
		if reg.ActivityID != "" && reg.ActivityID != aid && !reg.ActivityStartedAt.IsZero() {
			reg.ActivityStartedAt = now
		}
		reg.ActivityID = aid
	}
}

func (s *Server) apnsStatus(w http.ResponseWriter, r *http.Request) {
	ap := s.currentSuper().apns
	if ap == nil {
		writeJSON(w, 200, map[string]any{"configured": false, "mode": apnsModeDisabled, "registered": false})
		return
	}
	id, _, _, _, ok := s.apnsIdentity(r, strings.ToLower(strings.TrimSpace(r.URL.Query().Get("device_token"))))
	if !ok {
		writeJSON(w, 401, map[string]any{"error": "unauthorized"})
		return
	}
	reg := ap.get(id)
	// Configuration is local. The last delivery result records upstream availability for this device.
	out := map[string]any{
		"configured": ap.enabled(),
		"mode":       ap.mode,
		"registered": reg != nil && reg.hasAnyToken(),
	}
	if ap.mode == apnsModeRelay {
		out["relay_url"] = ap.relayURL
	}
	if reg != nil {
		out["has_device_token"] = reg.DeviceToken != ""
		out["has_push_to_start_token"] = reg.ActivityPushToStartToken != ""
		out["has_activity_update_token"] = reg.ActivityUpdateToken != ""
		out["environment"] = reg.Environment
		out["bundle_id"] = reg.BundleID
		if reg.HubOrigin != "" {
			out["hub_origin"] = reg.HubOrigin
		}
		out["privacy_lockscreen"] = reg.PrivacyLockscreen
		out["live_activity_enabled"] = reg.LiveActivityEnabled
		out["live_running_enabled"] = reg.liveRunningEnabled()
		out["alerts_enabled"] = reg.AlertsEnabled
		out["activity_id"] = reg.ActivityID
		out["last_seen"] = reg.LastHeartbeatAt
	}
	if last := ap.lastResult(id); last != nil {
		out["last"] = last
	}
	writeJSON(w, 200, out)
}

type apnsRegisterBody struct {
	DeviceToken              string `json:"device_token"`
	ActivityPushToStartToken string `json:"activity_push_to_start_token"`
	ActivityUpdateToken      string `json:"activity_update_token"`
	ActivityID               string `json:"activity_id"`
	Environment              string `json:"environment"`
	BundleID                 string `json:"bundle_id"`
	HubOrigin                string `json:"hub_origin"`
	PrivacyLockscreen        *bool  `json:"privacy_lockscreen"`
	LiveActivityEnabled      *bool  `json:"live_activity_enabled"`
	LiveRunningEnabled       *bool  `json:"live_running_enabled"`
	AlertsEnabled            *bool  `json:"alerts_enabled"`
	ClearActivityUpdate      bool   `json:"clear_activity_update"`
}

func (s *Server) apnsRegister(w http.ResponseWriter, r *http.Request) {
	ap := s.currentSuper().apns
	if !ap.enabled() {
		writeJSON(w, http.StatusNotImplemented, map[string]any{"error": "APNs 未启用。请在 Hub 配置直连凭证或中继地址。"})
		return
	}
	var body apnsRegisterBody
	if !decode(w, r, &body) {
		return
	}

	var devTok, startTok, updateTok string
	var err error
	if strings.TrimSpace(body.DeviceToken) != "" {
		if devTok, err = apns.ValidateToken(body.DeviceToken); err != nil {
			writeJSON(w, 400, map[string]any{"error": "device_token: " + err.Error()})
			return
		}
	}
	if strings.TrimSpace(body.ActivityPushToStartToken) != "" {
		if startTok, err = apns.ValidateToken(body.ActivityPushToStartToken); err != nil {
			writeJSON(w, 400, map[string]any{"error": "activity_push_to_start_token: " + err.Error()})
			return
		}
	}
	if strings.TrimSpace(body.ActivityUpdateToken) != "" {
		if updateTok, err = apns.ValidateToken(body.ActivityUpdateToken); err != nil {
			writeJSON(w, 400, map[string]any{"error": "activity_update_token: " + err.Error()})
			return
		}
	}
	env, err := apns.NormalizeEnvironment(body.Environment)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	bundleID := strings.TrimSpace(body.BundleID)
	if bundleID != "" {
		if bundleID, err = apns.ValidateBundleID(bundleID); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
	}
	hubOrigin, err := s.resolveAPNSHubOrigin(r, body.HubOrigin)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}

	firstTok := devTok
	if firstTok == "" {
		firstTok = startTok
	}
	if firstTok == "" {
		firstTok = updateTok
	}
	id, device, deviceHash, master, ok := s.apnsIdentity(r, firstTok)
	if !ok {
		writeJSON(w, 401, map[string]any{"error": "unauthorized"})
		return
	}
	if id == "" {
		writeJSON(w, 400, map[string]any{"error": "at least one apns token is required"})
		return
	}

	now := ap.now()
	ap.mu.Lock()
	if !master && !s.deviceActive(device, deviceHash) {
		ap.deleteLocked(id)
		ap.mu.Unlock()
		writeJSON(w, 401, map[string]any{"error": "unauthorized"})
		return
	}
	var reg apnsReg
	if cur := ap.regs[id]; cur != nil {
		reg = *cur
	} else {
		reg = apnsReg{
			ID:                  id,
			Device:              device,
			DeviceHash:          deviceHash,
			Environment:         apns.EnvProduction,
			LiveActivityEnabled: true,
			AlertsEnabled:       true,
			CreatedAt:           now,
		}
	}
	if deviceHash != "" {
		reg.DeviceHash = deviceHash
	}
	if devTok != "" {
		reg.DeviceToken = devTok
	}
	if startTok != "" {
		if reg.ActivityPushToStartToken != startTok {
			ap.resetDeviceLiveLocked(id)
		}
		reg.ActivityPushToStartToken = startTok
	}
	applyAPNSActivityUpdateLocked(ap, id, &reg, updateTok, body.ActivityID, body.ClearActivityUpdate, now)
	if strings.TrimSpace(body.Environment) != "" {
		reg.Environment = env
	}
	if bundleID != "" {
		reg.BundleID = bundleID
	}
	if hubOrigin != "" {
		if reg.HubOrigin != hubOrigin {
			ap.resetDeviceLiveLocked(id)
		}
		reg.HubOrigin = hubOrigin
	}
	if body.PrivacyLockscreen != nil {
		if reg.PrivacyLockscreen != *body.PrivacyLockscreen {
			ap.resetDeviceLiveLocked(id)
		}
		reg.PrivacyLockscreen = *body.PrivacyLockscreen
	}
	if body.LiveActivityEnabled != nil {
		if reg.LiveActivityEnabled != *body.LiveActivityEnabled {
			ap.resetDeviceLiveLocked(id)
		}
		reg.LiveActivityEnabled = *body.LiveActivityEnabled
	}
	if body.LiveRunningEnabled != nil {
		if reg.liveRunningEnabled() != *body.LiveRunningEnabled {
			ap.resetDeviceLiveLocked(id)
		}
		v := *body.LiveRunningEnabled
		reg.LiveRunningEnabled = &v
	}
	if body.AlertsEnabled != nil {
		reg.AlertsEnabled = *body.AlertsEnabled
	}
	if !reg.hasAnyToken() {
		ap.mu.Unlock()
		writeJSON(w, 400, map[string]any{"error": "at least one apns token is required"})
		return
	}
	reg.UpdatedAt = now
	reg.LastHeartbeatAt = now
	if err := ap.saveLocked(&reg); err != nil {
		ap.mu.Unlock()
		fail(w, err)
		return
	}
	ap.regs[id] = &reg
	ap.mu.Unlock()

	writeJSON(w, 200, map[string]any{
		"ok":         true,
		"registered": true,
		"configured": ap.enabled(),
		"mode":       ap.mode,
		"last_seen":  reg.LastHeartbeatAt,
	})
}

func (s *Server) apnsHeartbeat(w http.ResponseWriter, r *http.Request) {
	ap := s.currentSuper().apns
	if ap == nil {
		writeJSON(w, 503, map[string]any{"error": "apns unavailable"})
		return
	}
	var body struct {
		DeviceToken         string `json:"device_token"`
		ActivityUpdateToken string `json:"activity_update_token"`
		ActivityID          string `json:"activity_id"`
		HubOrigin           string `json:"hub_origin"`
		ClearActivityUpdate bool   `json:"clear_activity_update"`
		PrivacyLockscreen   *bool  `json:"privacy_lockscreen"`
		LiveActivityEnabled *bool  `json:"live_activity_enabled"`
		LiveRunningEnabled  *bool  `json:"live_running_enabled"`
		AlertsEnabled       *bool  `json:"alerts_enabled"`
	}
	if r.ContentLength != 0 {
		if !decode(w, r, &body) {
			return
		}
	}
	var updateTok string
	var err error
	if strings.TrimSpace(body.ActivityUpdateToken) != "" {
		if updateTok, err = apns.ValidateToken(body.ActivityUpdateToken); err != nil {
			writeJSON(w, 400, map[string]any{"error": "activity_update_token: " + err.Error()})
			return
		}
	}
	hubOrigin, err := s.resolveAPNSHubOrigin(r, body.HubOrigin)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	fallback := strings.ToLower(strings.TrimSpace(body.DeviceToken))
	id, device, deviceHash, master, ok := s.apnsIdentity(r, fallback)
	if !ok {
		writeJSON(w, 401, map[string]any{"error": "unauthorized"})
		return
	}
	if id == "" {
		writeJSON(w, 404, map[string]any{"error": "apns registration not found"})
		return
	}

	now := ap.now()
	ap.mu.Lock()
	if !master && !s.deviceActive(device, deviceHash) {
		ap.deleteLocked(id)
		ap.mu.Unlock()
		writeJSON(w, 401, map[string]any{"error": "unauthorized"})
		return
	}
	cur := ap.regs[id]
	if cur == nil {
		ap.mu.Unlock()
		writeJSON(w, 404, map[string]any{"error": "apns registration not found"})
		return
	}
	reg := *cur
	if deviceHash != "" {
		reg.DeviceHash = deviceHash
	}
	applyAPNSActivityUpdateLocked(ap, id, &reg, updateTok, body.ActivityID, body.ClearActivityUpdate, now)
	if hubOrigin != "" {
		if reg.HubOrigin != hubOrigin {
			ap.resetDeviceLiveLocked(id)
		}
		reg.HubOrigin = hubOrigin
	}
	if body.PrivacyLockscreen != nil {
		if reg.PrivacyLockscreen != *body.PrivacyLockscreen {
			ap.resetDeviceLiveLocked(id)
		}
		reg.PrivacyLockscreen = *body.PrivacyLockscreen
	}
	if body.LiveActivityEnabled != nil {
		if reg.LiveActivityEnabled != *body.LiveActivityEnabled {
			ap.resetDeviceLiveLocked(id)
		}
		reg.LiveActivityEnabled = *body.LiveActivityEnabled
	}
	if body.LiveRunningEnabled != nil {
		if reg.liveRunningEnabled() != *body.LiveRunningEnabled {
			ap.resetDeviceLiveLocked(id)
		}
		v := *body.LiveRunningEnabled
		reg.LiveRunningEnabled = &v
	}
	if body.AlertsEnabled != nil {
		reg.AlertsEnabled = *body.AlertsEnabled
	}
	reg.LastHeartbeatAt = now
	reg.UpdatedAt = now
	if err := ap.saveLocked(&reg); err != nil {
		ap.mu.Unlock()
		fail(w, err)
		return
	}
	ap.regs[id] = &reg
	ap.mu.Unlock()

	writeJSON(w, 200, map[string]any{
		"ok":         true,
		"registered": true,
		"last_seen":  reg.LastHeartbeatAt,
	})
}

func (s *Server) apnsUnregister(w http.ResponseWriter, r *http.Request) {
	ap := s.currentSuper().apns
	if ap == nil {
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	var body struct {
		DeviceToken  string `json:"device_token"`
		ActivityOnly bool   `json:"activity_only"`
	}
	if r.ContentLength != 0 {
		if !decode(w, r, &body) {
			return
		}
	}
	id, _, _, _, ok := s.apnsIdentity(r, strings.ToLower(strings.TrimSpace(body.DeviceToken)))
	if !ok {
		writeJSON(w, 401, map[string]any{"error": "unauthorized"})
		return
	}
	if id != "" {
		if body.ActivityOnly {
			ap.clearActivity(id)
		} else {
			ap.remove(id)
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) apnsTest(w http.ResponseWriter, r *http.Request) {
	ap := s.currentSuper().apns
	if ap == nil || !ap.enabled() {
		writeJSON(w, 503, map[string]any{"error": "APNs 未启用。请在 Hub 配置直连凭证或中继地址。"})
		return
	}
	var body struct {
		DeviceToken string `json:"device_token"`
		Kind        string `json:"kind"` // "" | "alert" | "live_activity"
		DelaySec    int    `json:"delay_sec"`
	}
	if r.ContentLength != 0 {
		if !decode(w, r, &body) {
			return
		}
	}
	id, device, deviceHash, master, ok := s.apnsIdentity(r, strings.ToLower(strings.TrimSpace(body.DeviceToken)))
	if !ok {
		writeJSON(w, 401, map[string]any{"error": "unauthorized"})
		return
	}
	reg := ap.get(id)
	if reg == nil || !reg.hasAnyToken() {
		writeJSON(w, 404, map[string]any{"error": "hub 上没有这台设备的 APNs 登记，请重新开启通知权限"})
		return
	}
	delay := time.Duration(max(body.DelaySec, 0)) * time.Second
	if delay > apnsTestMaxDelay {
		delay = apnsTestMaxDelay
	}
	if delay > 0 {
		wctx, done, ok := ap.registerWaiter(r.Context(), id)
		if !ok {
			if !master && !s.deviceActive(device, deviceHash) {
				writeJSON(w, 401, map[string]any{"error": "unauthorized"})
				return
			}
			writeJSON(w, 404, map[string]any{"error": "hub 上没有这台设备的 APNs 登记，请重新开启通知权限"})
			return
		}
		timer := time.NewTimer(delay)
		select {
		case <-timer.C:
			done()
		case <-wctx.Done():
			timer.Stop()
			done()
			if !master && !s.deviceActive(device, deviceHash) {
				writeJSON(w, 401, map[string]any{"error": "unauthorized"})
				return
			}
			writeJSON(w, 404, map[string]any{"error": "hub 上没有这台设备的 APNs 登记，请重新开启通知权限"})
			return
		}
	}
	if !master && !s.deviceActive(device, deviceHash) {
		ap.remove(id)
		writeJSON(w, 401, map[string]any{"error": "unauthorized"})
		return
	}
	reg = ap.get(id)
	if reg == nil || !reg.hasAnyToken() {
		writeJSON(w, 404, map[string]any{"error": "hub 上没有这台设备的 APNs 登记，请重新开启通知权限"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), apnsTimeout)
	defer cancel()

	var err error
	switch strings.ToLower(strings.TrimSpace(body.Kind)) {
	case "live_activity":
		state := apns.LiveState{
			Kind:      "decision",
			Title:     "APNs 实况测试",
			Summary:   "灵动岛远程更新链路正常",
			Route:     "#/prefs",
			Decisions: 1,
			UpdatedAt: ap.now().Unix(),
		}
		if reg.ActivityUpdateToken != "" {
			_, err = ap.deliverLiveWithForce(ctx, *reg, apns.LiveEventUpdate, state, nil, true)
		} else if reg.ActivityPushToStartToken != "" {
			_, err = ap.deliverLiveWithForce(ctx, *reg, apns.LiveEventStart, state, &apns.AlertData{
				Title: pushTitle,
				Body:  "灵动岛远程启动测试成功",
			}, true)
		} else {
			writeJSON(w, 404, map[string]any{"error": "设备尚未登记 Live Activity 令牌"})
			return
		}
	default:
		if reg.DeviceToken == "" {
			writeJSON(w, 404, map[string]any{"error": "设备尚未登记 APNs 通知令牌"})
			return
		}
		n := pushNote{
			Title:  pushTitle,
			Body:   "APNs 推送已连通：锁屏也能收到待确认提醒",
			Tag:    "apns-test",
			Hash:   "#/prefs",
			Always: true,
		}
		err = ap.deliverAlertWithForce(ctx, *reg, n, true)
	}

	if err != nil {
		if errors.Is(err, errAPNSRevoked) {
			if !master && !s.deviceActive(device, deviceHash) {
				writeJSON(w, 401, map[string]any{"error": "unauthorized"})
				return
			}
			writeJSON(w, 404, map[string]any{"error": "hub 上没有这台设备的 APNs 登记，请重新开启通知权限"})
			return
		}
		cur := ap.get(id)
		writeJSON(w, 502, map[string]any{
			"error": apns.RedactTokens(err.Error()),
			"gone":  cur == nil || !cur.hasAnyToken(),
			"last":  ap.lastResult(id),
		})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "last": ap.lastResult(id)})
}

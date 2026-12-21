// Package apns implements the wire protocol, ES256 JWT token signing,
// payload construction, and direct HTTP/2 delivery for Apple Push Notification
// service (APNs), supporting both standard alert notifications and iOS 17+
// ActivityKit Live Activities (start / update / end).
//
// It intentionally depends only on the Go standard library so both the Hub
// and the standalone stateless relay can share it without pulling in Hub
// internals.
package apns

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	// ProductionEndpoint is Apple's production APNs HTTP/2 endpoint.
	ProductionEndpoint = "https://api.push.apple.com"
	// SandboxEndpoint is Apple's sandbox/development APNs HTTP/2 endpoint.
	SandboxEndpoint = "https://api.sandbox.push.apple.com"

	// DefaultBundleID is the primary Duomu iOS bundle identifier.
	DefaultBundleID = "site.taoai.duomu"
	// DefaultAttributesType is the module-qualified Swift type for Live Activity push-to-start.
	DefaultAttributesType = "DuomuCore.DuomuActivityAttributes"

	// MaxPayloadBytes is Apple's maximum APNs JSON payload size (4 KiB).
	MaxPayloadBytes = 4096
	// MaxCollapseIDBytes is Apple's maximum apns-collapse-id header length.
	MaxCollapseIDBytes = 64

	// HeaderTimestamp and HeaderSignature carry optional HMAC-SHA256 request authentication between Hub and relay.
	HeaderTimestamp = "X-Duomu-Timestamp"
	HeaderSignature = "X-Duomu-Signature"
	// HeaderHubID carries a pseudonymous per-Hub identifier for fair rate limiting on the public relay.
	HeaderHubID = "X-Duomu-Hub-ID"

	// SignatureSkewWindow is the allowed clock skew for HMAC-signed relay requests.
	SignatureSkewWindow = 5 * time.Minute
)

// Environment selects Apple's production or sandbox APNs gateway.
type Environment string

const (
	EnvProduction Environment = "production"
	EnvSandbox    Environment = "sandbox"
)

// NormalizeEnvironment validates and normalizes an APNs environment string.
// Empty defaults to production.
func NormalizeEnvironment(s string) (Environment, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "production", "prod":
		return EnvProduction, nil
	case "sandbox", "development", "dev":
		return EnvSandbox, nil
	default:
		return "", fmt.Errorf("invalid apns environment %q", s)
	}
}

// PushType selects the Apple apns-push-type header and topic format.
type PushType string

const (
	PushTypeAlert        PushType = "alert"
	PushTypeLiveActivity PushType = "liveactivity"
)

// LiveEvent is the ActivityKit Live Activity remote push event.
type LiveEvent string

const (
	LiveEventStart  LiveEvent = "start"
	LiveEventUpdate LiveEvent = "update"
	LiveEventEnd    LiveEvent = "end"
)

// RelayRequest is the stateless JSON envelope sent from a Hub to the APNs relay
// (or consumed directly by DirectSender).
type RelayRequest struct {
	Token       string      `json:"token"`
	Environment Environment `json:"environment,omitempty"`
	BundleID    string      `json:"bundle_id,omitempty"`
	PushType    PushType    `json:"push_type"`
	CollapseID  string      `json:"collapse_id,omitempty"`
	Priority    int         `json:"priority,omitempty"`
	Expiration  int64       `json:"expiration,omitempty"`
	Alert       *AlertData  `json:"alert,omitempty"`
	Live        *LiveData   `json:"live,omitempty"`
}

// AlertData holds the privacy-safe alert notification fields.
type AlertData struct {
	Title             string `json:"title"`
	Subtitle          string `json:"subtitle,omitempty"`
	Body              string `json:"body"`
	ThreadID          string `json:"thread_id,omitempty"`
	Category          string `json:"category,omitempty"`
	InterruptionLevel string `json:"interruption_level,omitempty"` // "active" | "time-sensitive" | "passive"
	Hash              string `json:"hash,omitempty"`
	DecisionID        string `json:"decision_id,omitempty"`
	PaneID            string `json:"pane_id,omitempty"`
	Tag               string `json:"tag,omitempty"`
	Sound             string `json:"sound,omitempty"`
	Badge             *int   `json:"badge,omitempty"`
}

// LiveData holds an ActivityKit Live Activity remote push event and state.
type LiveData struct {
	Event          LiveEvent      `json:"event"`
	Timestamp      int64          `json:"timestamp,omitempty"`
	StaleDate      int64          `json:"stale_date,omitempty"`
	DismissalDate  int64          `json:"dismissal_date,omitempty"`
	RelevanceScore float64        `json:"relevance_score,omitempty"`
	AttributesType string         `json:"attributes_type,omitempty"`
	Attributes     map[string]any `json:"attributes,omitempty"`
	ContentState   LiveState      `json:"content_state"`
}

// LiveState is the compact, privacy-safe ActivityKit ContentState payload
// shared 1:1 with Swift `DuomuLiveContentState` (DuomuActivityAttributes.swift).
type LiveState struct {
	Kind              string `json:"kind"` // "decision" | "session" | "anomaly" | "running" | "idle"
	Title             string `json:"title,omitempty"`
	Summary           string `json:"summary,omitempty"`
	Route             string `json:"route,omitempty"`
	Decisions         int    `json:"decisions"`
	Sessions          int    `json:"sessions"`
	Anomalies         int    `json:"anomalies"`
	Running           int    `json:"running"`
	Completed         int    `json:"completed"`
	ProgressCompleted *int   `json:"progress_completed,omitempty"`
	ProgressTotal     *int   `json:"progress_total,omitempty"`
	UpdatedAt         int64  `json:"updated_at"`
	Privacy           bool   `json:"privacy,omitempty"`
	DecisionID        string `json:"decision_id,omitempty"`
	CanAcknowledge    bool   `json:"can_acknowledge,omitempty"`
}

// SetProgress sets measured progress counts when total > 0 (preserving 0/N in JSON)
// and clears both fields when progress is unknown.
func (s *LiveState) SetProgress(completed, total int) {
	if total <= 0 {
		s.ProgressCompleted = nil
		s.ProgressTotal = nil
		return
	}
	c, t := completed, total
	s.ProgressCompleted = &c
	s.ProgressTotal = &t
}

// RelayResponse is the stateless response returned by the APNs relay and DirectSender.
type RelayResponse struct {
	OK         bool   `json:"ok"`
	Status     int    `json:"status"`
	APNSID     string `json:"apns_id,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Unregister bool   `json:"unregister,omitempty"`
	Error      string `json:"error,omitempty"`
}

// ValidateToken verifies that token is a hex-encoded APNs device or Live Activity token
// and returns the normalized lowercase hex string.
func ValidateToken(token string) (string, error) {
	t := strings.ToLower(strings.TrimSpace(token))
	if len(t) < 32 || len(t) > 512 || len(t)%2 != 0 {
		return "", errors.New("invalid apns token length")
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", errors.New("apns token must be hexadecimal")
		}
	}
	return t, nil
}

// ValidateBundleID checks that a bundle ID has safe reverse-DNS characters.
func ValidateBundleID(id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 || !strings.Contains(id, ".") {
		return "", fmt.Errorf("invalid bundle_id %q", id)
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-'
		if !ok {
			return "", fmt.Errorf("invalid bundle_id %q", id)
		}
	}
	return id, nil
}

// BuildApplePayload validates req and returns the APNs topic suffix ("" or
// ".push-type.liveactivity") and the JSON payload bytes ready for Apple APNs.
func BuildApplePayload(req RelayRequest, now time.Time) (topicSuffix string, payload []byte, err error) {
	if _, err := ValidateToken(req.Token); err != nil {
		return "", nil, err
	}
	if _, err := NormalizeEnvironment(string(req.Environment)); err != nil {
		return "", nil, err
	}
	if len(req.CollapseID) > MaxCollapseIDBytes {
		return "", nil, fmt.Errorf("collapse_id exceeds %d bytes", MaxCollapseIDBytes)
	}
	if req.Priority != 0 && req.Priority != 5 && req.Priority != 10 {
		return "", nil, fmt.Errorf("invalid apns priority %d", req.Priority)
	}

	root := map[string]any{}
	switch req.PushType {
	case PushTypeAlert:
		if req.Alert == nil {
			return "", nil, errors.New("alert payload is required for push_type=alert")
		}
		if strings.TrimSpace(req.Alert.Title) == "" && strings.TrimSpace(req.Alert.Body) == "" {
			return "", nil, errors.New("alert title or body is required")
		}
		alertObj := map[string]any{}
		if req.Alert.Title != "" {
			alertObj["title"] = req.Alert.Title
		}
		if req.Alert.Subtitle != "" {
			alertObj["subtitle"] = req.Alert.Subtitle
		}
		if req.Alert.Body != "" {
			alertObj["body"] = req.Alert.Body
		}
		aps := map[string]any{
			"alert": alertObj,
		}
		sound := req.Alert.Sound
		if sound == "" {
			sound = "default"
		}
		aps["sound"] = sound
		if req.Alert.Badge != nil {
			aps["badge"] = *req.Alert.Badge
		}
		if req.Alert.ThreadID != "" {
			aps["thread-id"] = req.Alert.ThreadID
		}
		if req.Alert.Category != "" {
			aps["category"] = req.Alert.Category
		}
		if req.Alert.InterruptionLevel != "" {
			aps["interruption-level"] = req.Alert.InterruptionLevel
		}
		root["aps"] = aps
		duomu := map[string]any{}
		if req.Alert.Hash != "" {
			duomu["hash"] = req.Alert.Hash
		}
		if req.Alert.DecisionID != "" {
			duomu["decision_id"] = req.Alert.DecisionID
		}
		if req.Alert.PaneID != "" {
			duomu["pane_id"] = req.Alert.PaneID
		}
		if req.Alert.Tag != "" {
			duomu["tag"] = req.Alert.Tag
		}
		if len(duomu) > 0 {
			root["duomu"] = duomu
		}

	case PushTypeLiveActivity:
		if req.Live == nil {
			return "", nil, errors.New("live payload is required for push_type=liveactivity")
		}
		switch req.Live.Event {
		case LiveEventStart, LiveEventUpdate, LiveEventEnd:
		default:
			return "", nil, fmt.Errorf("invalid live activity event %q", req.Live.Event)
		}
		ts := req.Live.Timestamp
		if ts <= 0 {
			ts = now.Unix()
		}
		aps := map[string]any{
			"timestamp":     ts,
			"event":         string(req.Live.Event),
			"content-state": req.Live.ContentState,
		}
		if req.Live.StaleDate > 0 {
			aps["stale-date"] = req.Live.StaleDate
		}
		if req.Live.Event == LiveEventEnd && req.Live.DismissalDate > 0 {
			aps["dismissal-date"] = req.Live.DismissalDate
		}
		if req.Live.RelevanceScore > 0 {
			aps["relevance-score"] = req.Live.RelevanceScore
		}
		if req.Live.Event == LiveEventStart {
			attrType := strings.TrimSpace(req.Live.AttributesType)
			if attrType == "" {
				attrType = DefaultAttributesType
			}
			attrs := req.Live.Attributes
			if attrs == nil {
				attrs = map[string]any{}
			}
			aps["attributes-type"] = attrType
			aps["attributes"] = attrs
			if req.Alert != nil && (req.Alert.Title != "" || req.Alert.Body != "") {
				alertObj := map[string]any{}
				if req.Alert.Title != "" {
					alertObj["title"] = req.Alert.Title
				}
				if req.Alert.Body != "" {
					alertObj["body"] = req.Alert.Body
				}
				aps["alert"] = alertObj
			}
		}
		root["aps"] = aps
		topicSuffix = ".push-type.liveactivity"

	default:
		return "", nil, fmt.Errorf("invalid push_type %q", req.PushType)
	}

	b, err := json.Marshal(root)
	if err != nil {
		return "", nil, err
	}
	if len(b) > MaxPayloadBytes {
		return "", nil, fmt.Errorf("apns payload too large (%d > %d bytes)", len(b), MaxPayloadBytes)
	}
	return topicSuffix, b, nil
}

// SignRelayBody computes the HMAC-SHA256 signature header value ("sha256=<hex>")
// over timestamp + "." + body.
func SignRelayBody(secret string, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte{'.'})
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// VerifyRelayBody verifies the timestamped HMAC-SHA256 signature against secret and now.
func VerifyRelayBody(secret, tsHeader, sigHeader string, body []byte, now time.Time) error {
	if secret == "" {
		return nil
	}
	ts, err := strconv.ParseInt(strings.TrimSpace(tsHeader), 10, 64)
	if err != nil {
		return errors.New("missing or invalid signature timestamp")
	}
	delta := now.Sub(time.Unix(ts, 0))
	if delta < -SignatureSkewWindow || delta > SignatureSkewWindow {
		return errors.New("signature timestamp outside allowed window")
	}
	want := SignRelayBody(secret, ts, body)
	if subtle.ConstantTimeCompare([]byte(want), []byte(strings.TrimSpace(sigHeader))) != 1 {
		return errors.New("invalid request signature")
	}
	return nil
}

// ShouldUnregister reports whether an Apple APNs HTTP status and error reason
// mean the token is permanently invalid and should be deleted by the Hub.
func ShouldUnregister(status int, reason string) bool {
	if status == 410 {
		return true
	}
	switch reason {
	case "Unregistered", "BadDeviceToken", "DeviceTokenNotForTopic":
		return true
	}
	return false
}

// RedactTokens strips any URL path after "/3/device/" and masks long hexadecimal
// runs (>= 32 hex chars) so APNs device/activity tokens never leak into errors or logs.
func RedactTokens(s string) string {
	if s == "" {
		return ""
	}
	if idx := strings.Index(s, "/3/device/"); idx >= 0 {
		prefix := s[:idx]
		rest := s[idx+len("/3/device/"):]
		end := strings.IndexAny(rest, " \"'\t\r\n:;,)")
		if end < 0 {
			s = prefix + "/3/device/[redacted]"
		} else {
			s = prefix + "/3/device/[redacted]" + rest[end:]
		}
	}
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); {
		if isHexByte(s[i]) {
			j := i
			for j < len(s) && isHexByte(s[j]) {
				j++
			}
			if j-i >= 32 {
				out.WriteString("[redacted-token]")
			} else {
				out.WriteString(s[i:j])
			}
			i = j
			continue
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String()
}

func isHexByte(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

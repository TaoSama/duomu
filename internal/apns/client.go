package apns

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DirectSender delivers APNs requests directly to Apple's HTTP/2 gateways
// using an ES256 TokenSigner.
type DirectSender struct {
	Signer          *TokenSigner
	DefaultBundleID string
	AllowedBundles  map[string]bool
	Client          *http.Client
	ProdEndpoint    string
	SandboxEndpoint string
}

// NewDirectSender creates a DirectSender with an HTTP/2-capable client.
func NewDirectSender(signer *TokenSigner, defaultBundleID string, allowedBundles []string) (*DirectSender, error) {
	if signer == nil {
		return nil, errors.New("apns signer is required")
	}
	bundle, err := ValidateBundleID(defaultBundleID)
	if err != nil {
		return nil, err
	}
	allowed := map[string]bool{bundle: true}
	for _, b := range allowedBundles {
		b = strings.TrimSpace(b)
		if b == "" {
			continue
		}
		valid, err := ValidateBundleID(b)
		if err != nil {
			return nil, err
		}
		allowed[valid] = true
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ForceAttemptHTTP2 = true
	return &DirectSender{
		Signer:          signer,
		DefaultBundleID: bundle,
		AllowedBundles:  allowed,
		Client:          &http.Client{Transport: tr, Timeout: 15 * time.Second},
		ProdEndpoint:    ProductionEndpoint,
		SandboxEndpoint: SandboxEndpoint,
	}, nil
}

// ResolveBundleID checks reqBundle against the allowlist (falling back to DefaultBundleID).
func (d *DirectSender) ResolveBundleID(reqBundle string) (string, error) {
	reqBundle = strings.TrimSpace(reqBundle)
	if reqBundle == "" {
		return d.DefaultBundleID, nil
	}
	valid, err := ValidateBundleID(reqBundle)
	if err != nil {
		return "", err
	}
	if len(d.AllowedBundles) > 0 && !d.AllowedBundles[valid] {
		return "", fmt.Errorf("bundle_id %q is not allowed", valid)
	}
	return valid, nil
}

// Send delivers req to Apple APNs and returns a RelayResponse describing Apple's reply.
func (d *DirectSender) Send(ctx context.Context, req RelayRequest) (RelayResponse, error) {
	token, err := ValidateToken(req.Token)
	if err != nil {
		return RelayResponse{Status: http.StatusBadRequest, Error: err.Error()}, err
	}
	env, err := NormalizeEnvironment(string(req.Environment))
	if err != nil {
		return RelayResponse{Status: http.StatusBadRequest, Error: err.Error()}, err
	}
	bundleID, err := d.ResolveBundleID(req.BundleID)
	if err != nil {
		return RelayResponse{Status: http.StatusForbidden, Error: err.Error()}, err
	}
	now := time.Now()
	topicSuffix, payload, err := BuildApplePayload(req, now)
	if err != nil {
		return RelayResponse{Status: http.StatusBadRequest, Error: err.Error()}, err
	}
	jwtToken, err := d.Signer.Token()
	if err != nil {
		return RelayResponse{Status: http.StatusInternalServerError, Error: "sign apns token failed"}, err
	}

	base := d.ProdEndpoint
	if env == EnvSandbox {
		base = d.SandboxEndpoint
	}
	if base == "" {
		base = ProductionEndpoint
		if env == EnvSandbox {
			base = SandboxEndpoint
		}
	}
	endpoint := strings.TrimRight(base, "/") + "/3/device/" + token
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		msg := SanitizeTransportError("apns gateway", err)
		return RelayResponse{Status: http.StatusBadGateway, Error: msg}, errors.New(msg)
	}
	httpReq.Header.Set("authorization", "bearer "+jwtToken)
	httpReq.Header.Set("apns-topic", bundleID+topicSuffix)
	httpReq.Header.Set("apns-push-type", string(req.PushType))
	priority := req.Priority
	if priority == 0 {
		priority = 10
	}
	httpReq.Header.Set("apns-priority", strconv.Itoa(priority))
	if req.Expiration > 0 {
		httpReq.Header.Set("apns-expiration", strconv.FormatInt(req.Expiration, 10))
	}
	if req.CollapseID != "" {
		httpReq.Header.Set("apns-collapse-id", req.CollapseID)
	}
	httpReq.Header.Set("content-type", "application/json")

	client := d.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		msg := SanitizeTransportError("apns gateway", err)
		return RelayResponse{Status: http.StatusBadGateway, Error: msg}, errors.New(msg)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	apnsID := resp.Header.Get("apns-id")
	if resp.StatusCode == http.StatusOK {
		return RelayResponse{OK: true, Status: http.StatusOK, APNSID: apnsID}, nil
	}
	var appleErr struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(body, &appleErr)
	unreg := ShouldUnregister(resp.StatusCode, appleErr.Reason)
	msg := appleErr.Reason
	if msg == "" {
		msg = resp.Status
	}
	msg = RedactTokens(msg)
	out := RelayResponse{
		OK:         false,
		Status:     resp.StatusCode,
		APNSID:     apnsID,
		Reason:     RedactTokens(appleErr.Reason),
		Unregister: unreg,
		Error:      msg,
	}
	return out, fmt.Errorf("apns %d: %s", resp.StatusCode, msg)
}

// SanitizeTransportError converts an HTTP transport error into a short,
// URL-free and token-free error string safe for relay responses, diagnostics, and logs.
func SanitizeTransportError(target string, err error) string {
	if err == nil {
		return ""
	}
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		err = ue.Err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return target + " request timed out"
	}
	if errors.Is(err, context.Canceled) {
		return target + " request canceled"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return target + " request timed out"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return target + " dns lookup failed"
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) {
		return target + " connection failed"
	}
	return target + " request failed"
}

// Command apns-relay is a lightweight, stateless Apple Push Notification
// service (APNs) forwarding relay for self-hosted Duomu Hubs.
//
// It holds zero persistent state and never logs notification content or device
// tokens: it validates incoming requests, enforces basic rate limiting and
// bundle ID allowlists, signs Apple ES256 provider JWTs from the configured
// .p8 key, and forwards alerts and Live Activity updates directly to Apple.
package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/TaoSama/duomu/internal/apns"
)

const (
	defaultListenAddr   = ":8787"
	defaultRatePerMin   = 60
	defaultBurst        = 15
	maxRelayRequestSize = 8 * 1024 // APNs max payload is 4 KiB; envelope fits well under 8 KiB
)

type relayConfig struct {
	Addr           string
	KeyPath        string
	KeyPEM         string
	KeyID          string
	TeamID         string
	BundleID       string
	AllowedBundles []string
	AuthToken      string
	HMACSecret     string
	RatePerMin     int
	Burst          int
	TrustProxy     bool
}

type apnsForwarder interface {
	Send(ctx context.Context, req apns.RelayRequest) (apns.RelayResponse, error)
}

type relayServer struct {
	sender         apnsForwarder
	allowedBundles []string
	authToken      string
	hmacSecret     string
	trustProxy     bool
	limiter        *rateLimiter
	nowFn          func() time.Time
}

func newRelayServer(sender apnsForwarder, allowedBundles []string, cfg relayConfig) *relayServer {
	ratePerMin := cfg.RatePerMin
	if ratePerMin <= 0 {
		ratePerMin = defaultRatePerMin
	}
	burst := cfg.Burst
	if burst <= 0 {
		burst = defaultBurst
	}
	bundles := append([]string(nil), allowedBundles...)
	sort.Strings(bundles)
	return &relayServer{
		sender:         sender,
		allowedBundles: bundles,
		authToken:      strings.TrimSpace(cfg.AuthToken),
		hmacSecret:     strings.TrimSpace(cfg.HMACSecret),
		trustProxy:     cfg.TrustProxy,
		limiter:        newRateLimiter(float64(ratePerMin)/60.0, float64(burst)),
	}
}

func (rs *relayServer) now() time.Time {
	if rs.nowFn != nil {
		return rs.nowFn()
	}
	return time.Now()
}

func (rs *relayServer) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", rs.handleHealthz)
	mux.HandleFunc("POST /v1/apns", rs.handlePush)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

func (rs *relayServer) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeRelayJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"service":    "duomu-apns-relay",
		"bundle_ids": rs.allowedBundles,
	})
}

func (rs *relayServer) handlePush(w http.ResponseWriter, r *http.Request) {
	now := rs.now()
	if rs.authToken != "" {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") || !equalSecret(got, rs.authToken) {
			writeRelayJSON(w, http.StatusUnauthorized, apns.RelayResponse{
				Status: http.StatusUnauthorized,
				Error:  "unauthorized",
			})
			return
		}
	}

	ipKey := "ip:" + rs.clientIP(r)
	if !rs.limiter.allow(ipKey, now) {
		w.Header().Set("Retry-After", "5")
		writeRelayJSON(w, http.StatusTooManyRequests, apns.RelayResponse{
			Status: http.StatusTooManyRequests,
			Error:  "rate limit exceeded",
		})
		return
	}
	if hubID := strings.TrimSpace(r.Header.Get(apns.HeaderHubID)); hubID != "" && len(hubID) <= 64 {
		if !rs.limiter.allow("hub:"+hubID, now) {
			w.Header().Set("Retry-After", "5")
			writeRelayJSON(w, http.StatusTooManyRequests, apns.RelayResponse{
				Status: http.StatusTooManyRequests,
				Error:  "rate limit exceeded",
			})
			return
		}
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRelayRequestSize)
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		status := http.StatusBadRequest
		if errors.As(err, &maxErr) {
			status = http.StatusRequestEntityTooLarge
		}
		writeRelayJSON(w, status, apns.RelayResponse{Status: status, Error: "request body invalid or too large"})
		return
	}

	if rs.hmacSecret != "" {
		if err := apns.VerifyRelayBody(rs.hmacSecret, r.Header.Get(apns.HeaderTimestamp), r.Header.Get(apns.HeaderSignature), rawBody, now); err != nil {
			writeRelayJSON(w, http.StatusUnauthorized, apns.RelayResponse{
				Status: http.StatusUnauthorized,
				Error:  err.Error(),
			})
			return
		}
	}

	var req apns.RelayRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		writeRelayJSON(w, http.StatusBadRequest, apns.RelayResponse{
			Status: http.StatusBadRequest,
			Error:  "invalid JSON body",
		})
		return
	}

	res, err := rs.sender.Send(r.Context(), req)
	status := res.Status
	if status == 0 {
		if err == nil {
			status = http.StatusOK
		} else {
			status = http.StatusBadGateway
		}
		res.Status = status
	}
	res.Error = apns.RedactTokens(res.Error)
	res.Reason = apns.RedactTokens(res.Reason)
	writeRelayJSON(w, status, res)
}

func (rs *relayServer) clientIP(r *http.Request) string {
	if rs.trustProxy {
		if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
			return cf
		}
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			if first, _, _ := strings.Cut(xff, ","); strings.TrimSpace(first) != "" {
				return strings.TrimSpace(first)
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && host != "" {
		return host
	}
	return r.RemoteAddr
}

func equalSecret(a, b string) bool {
	ha := sha256.Sum256([]byte(a))
	hb := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

func writeRelayJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// rateLimiter is an in-memory per-key token bucket with bounded map growth.
type rateLimiter struct {
	ratePerSec float64
	burst      float64

	mu      sync.Mutex
	buckets map[string]*tokenBucket
	lastGC  time.Time
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

func newRateLimiter(ratePerSec, burst float64) *rateLimiter {
	return &rateLimiter{
		ratePerSec: ratePerSec,
		burst:      burst,
		buckets:    map[string]*tokenBucket{},
	}
}

func (l *rateLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buckets) > 1024 && now.Sub(l.lastGC) > time.Minute {
		for k, b := range l.buckets {
			if now.Sub(b.last) > 10*time.Minute {
				delete(l.buckets, k)
			}
		}
		l.lastGC = now
	}
	b, ok := l.buckets[key]
	if !ok {
		l.buckets[key] = &tokenBucket{tokens: l.burst - 1, last: now}
		return true
	}
	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens = math.Min(l.burst, b.tokens+elapsed*l.ratePerSec)
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func loadConfigFromEnv() relayConfig {
	cfg := relayConfig{
		Addr:       envOr("APNS_RELAY_ADDR", defaultListenAddr),
		KeyPath:    strings.TrimSpace(os.Getenv("APNS_KEY_PATH")),
		KeyPEM:     strings.TrimSpace(os.Getenv("APNS_KEY_PEM")),
		KeyID:      strings.TrimSpace(os.Getenv("APNS_KEY_ID")),
		TeamID:     strings.TrimSpace(os.Getenv("APNS_TEAM_ID")),
		BundleID:   strings.TrimSpace(os.Getenv("APNS_BUNDLE_ID")),
		AuthToken:  strings.TrimSpace(os.Getenv("APNS_RELAY_AUTH_TOKEN")),
		HMACSecret: strings.TrimSpace(os.Getenv("APNS_RELAY_HMAC_SECRET")),
		RatePerMin: envInt("APNS_RELAY_RATE_PER_MIN", defaultRatePerMin),
		Burst:      envInt("APNS_RELAY_BURST", defaultBurst),
		TrustProxy: envBool("APNS_RELAY_TRUST_PROXY"),
	}
	if extra := strings.TrimSpace(os.Getenv("APNS_ALLOWED_BUNDLE_IDS")); extra != "" {
		for _, part := range strings.Split(extra, ",") {
			if part = strings.TrimSpace(part); part != "" {
				cfg.AllowedBundles = append(cfg.AllowedBundles, part)
			}
		}
	}
	return cfg
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func envBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func main() {
	cfg := loadConfigFromEnv()
	flag.StringVar(&cfg.Addr, "addr", cfg.Addr, "listen address (env: APNS_RELAY_ADDR)")
	flag.StringVar(&cfg.KeyPath, "key", cfg.KeyPath, "path to Apple APNs .p8 private key (env: APNS_KEY_PATH)")
	flag.StringVar(&cfg.KeyID, "key-id", cfg.KeyID, "Apple APNs Key ID (env: APNS_KEY_ID)")
	flag.StringVar(&cfg.TeamID, "team-id", cfg.TeamID, "Apple Developer Team ID (env: APNS_TEAM_ID)")
	flag.StringVar(&cfg.BundleID, "bundle-id", cfg.BundleID, "primary iOS Bundle ID (env: APNS_BUNDLE_ID)")
	flag.Parse()

	var (
		signer *apns.TokenSigner
		err    error
	)
	switch {
	case cfg.KeyPEM != "":
		signer, err = apns.NewTokenSigner([]byte(cfg.KeyPEM), cfg.KeyID, cfg.TeamID)
	case cfg.KeyPath != "":
		signer, err = apns.NewTokenSignerFromFile(cfg.KeyPath, cfg.KeyID, cfg.TeamID)
	default:
		log.Fatal("apns-relay: APNS_KEY_PATH or APNS_KEY_PEM is required")
	}
	if err != nil {
		log.Fatalf("apns-relay: load signer: %v", err)
	}
	if cfg.BundleID == "" {
		log.Fatal("apns-relay: APNS_BUNDLE_ID is required")
	}
	sender, err := apns.NewDirectSender(signer, cfg.BundleID, cfg.AllowedBundles)
	if err != nil {
		log.Fatalf("apns-relay: init sender: %v", err)
	}
	allowed := make([]string, 0, len(sender.AllowedBundles))
	for b := range sender.AllowedBundles {
		allowed = append(allowed, b)
	}
	srv := newRelayServer(sender, allowed, cfg)
	httpSrv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      20 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shCtx)
	}()

	log.Printf("duomu apns-relay listening on %s (bundles: %s)", cfg.Addr, strings.Join(srv.allowedBundles, ", "))
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("apns-relay: %v", err)
	}
}

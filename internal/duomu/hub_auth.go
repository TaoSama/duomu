package duomu

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------- devices and pairing

// A Device is something allowed in: a phone or browser (cookie) or a computer
// running `duomu node` (bearer token, may also use the CLI).
type Device struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"` // "browser" | "machine"
	Name      string    `json:"name"`
	OS        string    `json:"os,omitempty"`
	Hash      string    `json:"hash"`
	Review    bool      `json:"review,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	LastSeen  time.Time `json:"last_seen"`
}

const (
	reviewPairMinCodeLen   = 8
	reviewPairDefaultCap   = 32
	reviewPairMaxCap       = 256
)

type reviewPairing struct {
	codeHash   [32]byte
	expires    time.Time
	maxDevices int
}

type pairCode struct {
	kind    string
	expires time.Time
}

type Auth struct {
	db       *sql.DB
	master   string
	nowFn    func() time.Time
	onRevoke func(*Device) // invoked outside mu when a device is automatically evicted

	saveMu     sync.Mutex // serializes kv.devices SQLite writes (lock order: saveMu -> mu)
	mu         sync.Mutex
	devices    map[string]*Device // by hash
	accountKey []byte             // see sessionAccount; empty when it could not be stored
	codes      map[string]pairCode
	reviewPair *reviewPairing // opt-in reusable browser-only code for isolated review Hubs; nil by default
	dirty      bool
	rev        uint64
}

func newAuth(db *sql.DB, master string) *Auth {
	a := &Auth{
		db:         db,
		master:     master,
		devices:    map[string]*Device{},
		codes:      map[string]pairCode{},
		reviewPair: reviewPairingFromEnv(),
	}
	var raw string
	if db.QueryRow(`SELECT v FROM kv WHERE k='devices'`).Scan(&raw) == nil {
		var list []*Device
		json.Unmarshal([]byte(raw), &list)
		for _, d := range list {
			a.devices[d.Hash] = d
		}
	}
	key, err := loadAccountKey(db)
	if err != nil {
		log.Printf("读取登录身份密钥: %v", err)
	}
	a.accountKey = key
	return a
}

func (a *Auth) now() time.Time {
	if a != nil && a.nowFn != nil {
		return a.nowFn()
	}
	return time.Now()
}

// reviewPairingFromEnv enables a reusable browser-only pairing credential ONLY
// when DUOMU_REVIEW_PAIR_CODE is explicitly configured on an isolated review
// Hub. By default (empty env var) it returns nil, leaving normal 10-minute
// one-time pairing codes untouched.
func reviewPairingFromEnv() *reviewPairing {
	rawCode := strings.ToUpper(strings.TrimSpace(duomuEnv("REVIEW_PAIR_CODE")))
	if rawCode == "" {
		return nil
	}
	if len(rawCode) < reviewPairMinCodeLen {
		log.Printf("auth: ignoring DUOMU_REVIEW_PAIR_CODE shorter than %d chars", reviewPairMinCodeLen)
		return nil
	}
	var exp time.Time
	if rawExp := strings.TrimSpace(duomuEnv("REVIEW_PAIR_EXPIRES")); rawExp != "" {
		t, err := time.Parse(time.RFC3339, rawExp)
		if err != nil {
			log.Printf("auth: ignoring DUOMU_REVIEW_PAIR_CODE because DUOMU_REVIEW_PAIR_EXPIRES is invalid RFC3339: %v", err)
			return nil
		}
		exp = t
	}
	capN := reviewPairDefaultCap
	if rawCap := strings.TrimSpace(duomuEnv("REVIEW_PAIR_MAX_DEVICES")); rawCap != "" {
		if n, err := strconv.Atoi(rawCap); err == nil && n > 0 {
			capN = min(n, reviewPairMaxCap)
		}
	}
	return &reviewPairing{
		codeHash:   sha256.Sum256([]byte(rawCode)),
		expires:    exp,
		maxDevices: capN,
	}
}

func hashToken(t string) string { h := sha256.Sum256([]byte(t)); return hex.EncodeToString(h[:]) }

func randomToken() string {
	b := make([]byte, 24)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// has reports whether a device with this token hash is still paired.
func (a *Auth) has(hash string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.devices[hash] != nil
}

// hasDevice reports whether the paired device is still active. When hash is
// non-empty it verifies both the token hash and device ID so a recreated device
// with the same ID cannot satisfy a revoked device's check.
func (a *Auth) hasDevice(id, hash string) bool {
	if a == nil || id == "" {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if hash != "" {
		d := a.devices[hash]
		return d != nil && d.ID == id
	}
	for _, d := range a.devices {
		if d.ID == id {
			return true
		}
	}
	return false
}

// who identifies a token: the master token, a device, or nothing.
func (a *Auth) who(token string) (master bool, d *Device) {
	if token == "" {
		return false, nil
	}
	x, y := sha256.Sum256([]byte(token)), sha256.Sum256([]byte(a.master))
	if subtle.ConstantTimeCompare(x[:], y[:]) == 1 {
		return true, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	d = a.devices[hashToken(token)]
	if d != nil && time.Since(d.LastSeen) > time.Minute {
		d.LastSeen = time.Now()
		a.dirty = true
		a.rev++
	}
	return false, d
}

func (a *Auth) newCode(kind string) (string, time.Time) {
	b := make([]byte, 5)
	rand.Read(b)
	code := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b) // 8 chars
	now := a.now()
	exp := now.Add(10 * time.Minute)
	a.mu.Lock()
	defer a.mu.Unlock()
	for c, p := range a.codes {
		if now.After(p.expires) {
			delete(a.codes, c)
		}
	}
	a.codes[code] = pairCode{kind, exp}
	return code, exp
}

// redeem turns a one-time code (or an explicitly configured review-Hub reusable
// browser code) into a device with its own token.
func (a *Auth) redeem(code, kind, name, osName string) (*Device, string, error) {
	d, token, _, err := a.redeemWithEvicted(code, kind, name, osName)
	return d, token, err
}

func (a *Auth) redeemWithEvicted(code, kind, name, osName string) (*Device, string, []*Device, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	now := a.now()
	a.mu.Lock()
	if p, ok := a.codes[code]; ok {
		if now.After(p.expires) {
			delete(a.codes, code)
			a.mu.Unlock()
			return nil, "", nil, fmt.Errorf("配对码无效或已过期")
		}
		if p.kind != kind {
			a.mu.Unlock()
			return nil, "", nil, fmt.Errorf("这个配对码不是给%s用的", map[string]string{"browser": "手机或浏览器", "machine": "电脑"}[kind])
		}
		delete(a.codes, code)
		token := randomToken()
		d := &Device{ID: a.uniqueID(kind, name), Kind: kind, Name: name, OS: osName, Hash: hashToken(token), CreatedAt: now, LastSeen: now}
		a.devices[d.Hash] = d
		a.dirty = true
		a.rev++
		a.mu.Unlock()
		return d, token, nil, nil
	}
	if a.reviewPair != nil && code != "" {
		got := sha256.Sum256([]byte(code))
		if subtle.ConstantTimeCompare(got[:], a.reviewPair.codeHash[:]) == 1 {
			if !a.reviewPair.expires.IsZero() && now.After(a.reviewPair.expires) {
				a.mu.Unlock()
				return nil, "", nil, fmt.Errorf("配对码无效或已过期")
			}
			if kind != "browser" {
				a.mu.Unlock()
				return nil, "", nil, fmt.Errorf("这个配对码不是给%s用的", map[string]string{"browser": "手机或浏览器", "machine": "电脑"}[kind])
			}
			evicted := a.evictReviewDevicesLocked(a.reviewPair.maxDevices)
			token := randomToken()
			d := &Device{ID: a.uniqueReviewIDLocked(), Kind: kind, Name: name, OS: osName, Hash: hashToken(token), Review: true, CreatedAt: now, LastSeen: now}
			a.devices[d.Hash] = d
			a.dirty = true
			a.rev++
			onRevoke := a.onRevoke
			a.mu.Unlock()
			if onRevoke != nil {
				for _, ev := range evicted {
					onRevoke(ev)
				}
			}
			return d, token, evicted, nil
		}
	}
	a.mu.Unlock()
	return nil, "", nil, fmt.Errorf("配对码无效或已过期")
}

// uniqueReviewIDLocked generates a non-reusable random ID for review-paired
// devices so an evicted device's ID can never be reallocated to a new device.
func (a *Auth) uniqueReviewIDLocked() string {
	taken := map[string]bool{}
	for _, d := range a.devices {
		taken[d.ID] = true
	}
	for {
		b := make([]byte, 6)
		_, _ = rand.Read(b)
		id := "review-" + hex.EncodeToString(b)
		if !taken[id] {
			return id
		}
	}
}

func (a *Auth) evictReviewDevicesLocked(limit int) []*Device {
	if limit <= 0 {
		return nil
	}
	var reviewDevs []*Device
	for _, d := range a.devices {
		if d.Review && d.Kind == "browser" {
			reviewDevs = append(reviewDevs, d)
		}
	}
	if len(reviewDevs) < limit {
		return nil
	}
	sort.Slice(reviewDevs, func(i, j int) bool {
		return reviewDevs[i].CreatedAt.Before(reviewDevs[j].CreatedAt)
	})
	drop := len(reviewDevs) - limit + 1
	evicted := make([]*Device, 0, drop)
	for i := 0; i < drop; i++ {
		cp := *reviewDevs[i]
		evicted = append(evicted, &cp)
		delete(a.devices, reviewDevs[i].Hash)
	}
	return evicted
}

var slugRe = regexp.MustCompile(`[^a-z0-9-]+`)

func (a *Auth) uniqueID(kind, name string) string {
	base := strings.Trim(slugRe.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(base) > 20 {
		base = base[:20]
	}
	if base == "" {
		base = kind
	}
	taken := map[string]bool{}
	for _, d := range a.devices {
		taken[d.ID] = true
	}
	id := base
	for i := 2; taken[id]; i++ {
		id = fmt.Sprintf("%s-%d", base, i)
	}
	return id
}

func (a *Auth) list() []Device {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := []Device{}
	for _, d := range a.devices {
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (a *Auth) hasMachine(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, d := range a.devices {
		if d.Kind == "machine" && d.ID == id {
			return true
		}
	}
	return false
}

func (a *Auth) find(id string) *Device {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, d := range a.devices {
		if d.ID == id {
			cp := *d
			return &cp
		}
	}
	return nil
}

func (a *Auth) remove(id string) *Device {
	a.mu.Lock()
	defer a.mu.Unlock()
	for h, d := range a.devices {
		if d.ID == id {
			delete(a.devices, h)
			a.dirty = true
			a.rev++
			return d
		}
	}
	return nil
}

func (a *Auth) persistDevices(list []Device) error {
	if a.db == nil {
		return nil
	}
	b, err := json.Marshal(list)
	if err != nil {
		return err
	}
	_, err = a.db.Exec(`INSERT INTO kv(k,v) VALUES('devices',?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, string(b))
	return err
}

// removeByHashAndSave persists the device removal to herd.db before mutating
// live in-memory state so a persistence failure leaves both intact and retryable.
func (a *Auth) removeByHashAndSave(id, hash string) (*Device, error) {
	a.saveMu.Lock()
	defer a.saveMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	d, ok := a.devices[hash]
	if !ok || d.ID != id {
		return nil, nil
	}
	list := make([]Device, 0, len(a.devices)-1)
	for h, dev := range a.devices {
		if h != hash {
			list = append(list, *dev)
		}
	}
	if err := a.persistDevices(list); err != nil {
		return nil, err
	}
	delete(a.devices, hash)
	a.rev++
	a.dirty = false
	return d, nil
}

// restoreAndSave re-inserts a removed device into herd.db and live state if a
// paired downstream commit fails after removeByHashAndSave succeeded.
func (a *Auth) restoreAndSave(d *Device) error {
	if d == nil {
		return nil
	}
	a.saveMu.Lock()
	defer a.saveMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	list := make([]Device, 0, len(a.devices)+1)
	exists := false
	for h, dev := range a.devices {
		if h == d.Hash {
			exists = true
		}
		list = append(list, *dev)
	}
	if !exists {
		list = append(list, *d)
	}
	if err := a.persistDevices(list); err != nil {
		return err
	}
	a.devices[d.Hash] = d
	a.rev++
	a.dirty = false
	return nil
}

func (a *Auth) save() {
	if err := a.saveErr(); err != nil {
		log.Printf("save devices: %v", err)
	}
}

func (a *Auth) saveErr() error {
	a.saveMu.Lock()
	defer a.saveMu.Unlock()
	a.mu.Lock()
	if !a.dirty {
		a.mu.Unlock()
		return nil
	}
	rev := a.rev
	list := make([]Device, 0, len(a.devices))
	for _, d := range a.devices {
		list = append(list, *d)
	}
	a.mu.Unlock()
	if err := a.persistDevices(list); err != nil {
		return err
	}
	a.mu.Lock()
	if a.rev == rev {
		a.dirty = false
	}
	a.mu.Unlock()
	return nil
}

// reloadFromDB replaces the in-memory device table with the devices persisted in
// db (used after HA snapshot takeover or failback reverse-sync).
func (a *Auth) reloadFromDB(db *sql.DB) error {
	if a == nil || db == nil {
		return nil
	}
	a.saveMu.Lock()
	defer a.saveMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.db = db
	key, err := loadAccountKey(db)
	if err != nil {
		log.Printf("读取登录身份密钥: %v", err)
	}
	a.accountKey = key
	a.devices = map[string]*Device{}
	var raw string
	if err := db.QueryRow(`SELECT v FROM kv WHERE k='devices'`).Scan(&raw); err == nil && raw != "" {
		var list []*Device
		if err := json.Unmarshal([]byte(raw), &list); err != nil {
			return err
		}
		for _, d := range list {
			if d != nil && d.Hash != "" {
				a.devices[d.Hash] = d
			}
		}
	}
	a.dirty = false
	a.rev++
	return nil
}

func (a *Auth) machineCount() int {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	n := 0
	for _, d := range a.devices {
		if d != nil && d.Kind == "machine" {
			n++
		}
	}
	return n
}

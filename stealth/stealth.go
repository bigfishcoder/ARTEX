// Package stealth implements controllable target-interaction stealth:
// semantic-frozen presentation rewriting, deterministic per-host identity,
// per-host pacing with adaptive backoff, and automatic degradation when a
// host keeps rejecting the disguised identity.
//
// Invariant: stealth only touches presentation headers listed in
// presentationHeaders. Method, URL, body and every other header are frozen;
// ApplyPresentation verifies the frozen surface is unchanged and rolls back
// on any mismatch.
package stealth

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash/fnv"
	"math/rand"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/artex/internal/httpidentity"
)

// CriticalHeader marks a single request as timing-sensitive. The proxy strips
// it before forwarding and skips pacing and identity rewriting for that request.
const CriticalHeader = "X-Artex-Critical"

const (
	DefaultMinIntervalMs = 300
	DefaultJitterMs      = 200

	degradeBlockThreshold = 3
	degradeWindow         = 10 * time.Minute
	baseBackoff           = 2 * time.Second
	maxBackoff            = 30 * time.Second
	maxPaceWait           = 10 * time.Second
	hostStateTTL          = 30 * time.Minute
	maxHostStates         = 2048
)

// Policy is the effective stealth configuration. Zero value is disabled.
type Policy struct {
	Enabled     bool
	MinInterval time.Duration
	Jitter      time.Duration
}

func (p Policy) clamped() Policy {
	if p.MinInterval < 0 {
		p.MinInterval = 0
	}
	if p.Jitter < 0 {
		p.Jitter = 0
	}
	return p
}

type hostState struct {
	next          time.Time
	blockedUntil  time.Time
	degradedUntil time.Time
	fails         int
	lastSeen      time.Time
}

// RequestResult describes what BeforeRequest did for one request.
type RequestResult struct {
	// Tracked is true when the policy was active and the request was not
	// exempt, so its response should feed ObserveResponse.
	Tracked bool
	// Applied is true when the presentation identity was rewritten.
	Applied bool
	// Degraded is true when the host is in degraded mode (pacing only).
	Degraded bool
	// Waited is how long pacing delayed this request.
	Waited time.Duration
}

// Observation is returned by ObserveResponse when a response changes state.
type Observation struct {
	Backoff  time.Duration
	Degraded bool
}

// Controller owns per-host pacing and degradation state.
type Controller struct {
	policy func() Policy

	mu    sync.Mutex
	hosts map[string]*hostState
	rnd   *rand.Rand
	now   func() time.Time
	sleep func(time.Duration)
}

// NewController creates a controller reading its policy from fn on each call.
func NewController(fn func() Policy) *Controller {
	if fn == nil {
		fn = func() Policy { return Policy{} }
	}
	return &Controller{
		policy: fn,
		hosts:  make(map[string]*hostState),
		rnd:    rand.New(rand.NewSource(time.Now().UnixNano())),
		now:    time.Now,
		sleep:  time.Sleep,
	}
}

// TakeCritical removes the critical marker from h and reports whether it was set.
func TakeCritical(h http.Header) bool {
	if h == nil {
		return false
	}
	var values []string
	found := false
	for k, v := range h {
		if strings.EqualFold(k, CriticalHeader) {
			found = true
			values = append(values, v...)
			delete(h, k)
		}
	}
	if !found || len(values) == 0 {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(values[0])) {
	case "", "0", "false":
		return false
	default:
		return true
	}
}

// BeforeRequest applies pacing and, unless exempt or degraded, rewrites the
// request's presentation identity. host and seed must be non-empty; the seed
// pins the identity per host/session. Pacing and degradation state are keyed by
// (host, seed) so one task's identity pressure never degrades another task.
func (c *Controller) BeforeRequest(host, method, seed string, h http.Header, critical bool) RequestResult {
	p := c.policy().clamped()
	if !p.Enabled || critical {
		return RequestResult{}
	}
	key := hostStateKey(host, seed)
	var waited time.Duration
	if !naturalSubresource(h) {
		waited = c.pace(key, p)
	}
	c.mu.Lock()
	degraded := c.now().Before(c.hostLocked(key, c.now()).degradedUntil)
	c.mu.Unlock()
	if degraded {
		return RequestResult{Tracked: true, Degraded: true, Waited: waited}
	}
	applied := ApplyPresentation(h, method, seed)
	return RequestResult{Tracked: true, Applied: applied, Waited: waited}
}

// ObserveResponse feeds a response status back into pacing and degradation.
// 403/429/503 are treated as pressure signals; 2xx/3xx clears the failure count.
// host and seed must match the values used for the request.
func (c *Controller) ObserveResponse(host, seed string, status int) Observation {
	p := c.policy().clamped()
	if !p.Enabled {
		return Observation{}
	}
	now := c.now()
	key := hostStateKey(host, seed)
	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.hostLocked(key, now)
	switch {
	case status == http.StatusForbidden || status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable:
		h.fails++
		backoff := retryBackoff(h.fails)
		if until := now.Add(backoff); until.After(h.blockedUntil) {
			h.blockedUntil = until
		}
		if h.fails >= degradeBlockThreshold {
			h.degradedUntil = now.Add(degradeWindow)
			h.fails = 0
			return Observation{Backoff: backoff, Degraded: true}
		}
		return Observation{Backoff: backoff}
	case status >= 200 && status < 400:
		h.fails = 0
	}
	return Observation{}
}

func retryBackoff(fails int) time.Duration {
	d := baseBackoff
	for i := 1; i < fails && d < maxBackoff; i++ {
		d *= 2
	}
	if d > maxBackoff {
		d = maxBackoff
	}
	return d
}

// hostStateKey isolates pacing/degradation state per host and identity seed.
func hostStateKey(host, seed string) string {
	if seed == "" {
		return host
	}
	return host + "\x00" + seed
}

func (c *Controller) pace(key string, p Policy) time.Duration {
	now := c.now()
	c.mu.Lock()
	h := c.hostLocked(key, now)
	slot := now
	if h.blockedUntil.After(slot) {
		slot = h.blockedUntil
	}
	if h.next.After(slot) {
		slot = h.next
	}
	wait := slot.Sub(now)
	if wait > maxPaceWait {
		wait = maxPaceWait
		slot = now.Add(wait)
	}
	jitter := time.Duration(0)
	if p.Jitter > 0 {
		jitter = time.Duration(c.rnd.Int63n(int64(p.Jitter) + 1))
	}
	h.next = slot.Add(p.MinInterval + jitter)
	h.lastSeen = now
	c.mu.Unlock()
	if wait > 0 {
		c.sleep(wait)
	}
	return wait
}

func (c *Controller) hostLocked(key string, now time.Time) *hostState {
	if h, ok := c.hosts[key]; ok {
		h.lastSeen = now
		return h
	}
	if len(c.hosts) >= maxHostStates {
		for k, h := range c.hosts {
			if now.Sub(h.lastSeen) > hostStateTTL {
				delete(c.hosts, k)
			}
		}
		for k := range c.hosts {
			if len(c.hosts) < maxHostStates {
				break
			}
			delete(c.hosts, k)
		}
	}
	h := &hostState{lastSeen: now}
	c.hosts[key] = h
	return h
}

var presentationHeaders = map[string]bool{
	"User-Agent":                true,
	"Accept-Language":           true,
	"Accept":                    true,
	"Sec-Ch-Ua":                 true,
	"Sec-Ch-Ua-Mobile":          true,
	"Sec-Ch-Ua-Platform":        true,
	"Upgrade-Insecure-Requests": true,
	"Sec-Fetch-Dest":            true,
	"Sec-Fetch-Mode":            true,
	"Sec-Fetch-Site":            true,
	"Sec-Fetch-User":            true,
}

// FrozenDigest hashes method and every non-presentation header, in canonical
// sorted order. ApplyPresentation guarantees this digest is unchanged.
func FrozenDigest(method string, h http.Header) string {
	sum := sha256.New()
	fmt.Fprintf(sum, "%s\n", method)
	keys := make([]string, 0, len(h))
	for k := range h {
		if presentationHeaders[k] {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(sum, "%s:%s\n", k, strings.Join(h[k], "\x00"))
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// ApplyPresentation rewrites a browser-derived identity to the deterministic
// identity chosen by seed. It refuses to touch a custom or empty User-Agent
// (which may be an exploit payload or an explicit omission), leaves a real
// browser's self-consistent identity untouched, preserves any
// header the client set explicitly, and rolls back if the frozen surface
// changes.
func ApplyPresentation(h http.Header, method, seed string) bool {
	if h == nil {
		return false
	}
	values, present := h["User-Agent"]
	if !present || len(values) == 0 || values[0] == "" {
		return false
	}
	oldUA := values[0]
	oldProfile := httpidentity.HeadersForUserAgent(oldUA, method)
	if oldProfile == nil && !httpidentity.IsAutomationUserAgent(oldUA) {
		return false
	}
	// A real browser already owns a self-consistent identity: its wire headers
	// (UA, Sec-Ch-Ua, Accept-Language) come from the same context that defines
	// navigator.userAgent / languages / platform. Rewriting only the wire half
	// makes the request contradict its own JavaScript environment, which
	// anti-bot checks read as tampering and which can break exploitation flows.
	// Shim-injected script clients carry the curated UA without Sec-Fetch-*
	// and are still normalized below.
	if oldProfile != nil && browserFetchHeadersPresent(h) {
		return false
	}
	samples := httpidentity.KnownUserAgents()
	if len(samples) == 0 {
		return false
	}
	newUA := samples[int(hashSeed(seed)%uint64(len(samples)))]
	newProfile := httpidentity.HeadersForUserAgent(newUA, method)
	if newProfile == nil {
		return false
	}
	before := h.Clone()
	beforeDigest := FrozenDigest(method, h)

	for name, oldVal := range oldProfile {
		cur, exists := h[name]
		if !exists || len(cur) != 1 || cur[0] != oldVal {
			continue
		}
		if newVal, ok := newProfile[name]; ok {
			h.Set(name, newVal)
		} else {
			h.Del(name)
		}
	}
	for name, val := range newProfile {
		if _, exists := h[name]; !exists {
			h.Set(name, val)
		}
	}
	h.Set("User-Agent", newUA)

	if FrozenDigest(method, h) != beforeDigest {
		restoreHeader(h, before)
		return false
	}
	return h.Get("User-Agent") == newUA
}

// browserFetchHeadersPresent reports whether the request carries Fetch Metadata
// headers, which only a real browser emits (see naturalSubresource for the
// same signal used to skip pacing on subresource bursts).
func browserFetchHeadersPresent(h http.Header) bool {
	return strings.TrimSpace(h.Get("Sec-Fetch-Dest")) != "" || strings.TrimSpace(h.Get("Sec-Fetch-Mode")) != ""
}

// naturalSubresource reports a browser subresource fetch (page assets). Real
// browsers already burst these concurrently, so pacing them only slows page
// loads and can break browser-based exploitation.
func naturalSubresource(h http.Header) bool {
	switch strings.ToLower(strings.TrimSpace(h.Get("Sec-Fetch-Dest"))) {
	case "image", "script", "style", "font", "manifest", "worker":
		return true
	}
	return false
}

func hashSeed(seed string) uint64 {
	hasher := fnv.New64a()
	_, _ = hasher.Write([]byte(seed))
	return hasher.Sum64()
}

func restoreHeader(dst, src http.Header) {
	for k := range dst {
		delete(dst, k)
	}
	for k, v := range src {
		dst[k] = append([]string(nil), v...)
	}
}

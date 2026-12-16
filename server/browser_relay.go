package server

import (
	"context"
	"log"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/traffic"
)

// recordingProxyURL holds the recording proxy's http://127.0.0.1:<port> while
// traffic capture is on; empty otherwise. Browser launches compare their
// --proxy-server against it to decide whether a relay is needed.
var recordingProxyURL atomic.Pointer[string]

func setRecordingProxyURL(raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		recordingProxyURL.Store(nil)
		return
	}
	recordingProxyURL.Store(&raw)
}

func recordingProxyURLValue() string {
	if p := recordingProxyURL.Load(); p != nil {
		return *p
	}
	return ""
}

// browserSourceIdentity derives the task/session attribution a host-side
// browser process belongs to. The returned key is the relay registry key.
func browserSourceIdentity(ctx context.Context) (traffic.SourceIdentity, string) {
	ri := agent.RunInfoFrom(ctx)
	if ri.TaskID > 0 {
		owner := strconv.FormatInt(ri.TaskID, 10)
		return traffic.SourceIdentity{Scope: "task", OwnerID: owner, IntentID: ri.IntentID}, "task:" + owner
	}
	if sid := strings.TrimSpace(ri.SessionID); sid != "" {
		return traffic.SourceIdentity{Scope: "session", OwnerID: sid, SessionID: sid}, "session:" + sid
	}
	return traffic.SourceIdentity{}, ""
}

// browserRelayRegistry keeps one loopback relay per (identity, recording proxy)
// and reference counts the browser MCP clients using it: the first client
// opens the listener, the last one to close reclaims the port.
type browserRelayRegistry struct {
	mu      sync.Mutex
	entries map[string]*browserRelayEntry
}

type browserRelayEntry struct {
	relay *traffic.LocalContextRelay
	refs  int
}

var browserRelays = &browserRelayRegistry{entries: map[string]*browserRelayEntry{}}

func (r *browserRelayRegistry) acquire(key, recordingProxy string, id traffic.SourceIdentity) (string, func(), error) {
	key = strings.TrimSpace(key)
	recordingProxy = strings.TrimSpace(recordingProxy)
	if key == "" || recordingProxy == "" {
		return "", nil, nil
	}
	full := key + "\x00" + recordingProxy
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.entries[full]; ok {
		e.refs++
		return e.relay.URL(), r.releaseFunc(full), nil
	}
	relay, err := traffic.NewLocalContextRelay(recordingProxy, id)
	if err != nil || relay == nil {
		return "", nil, err
	}
	r.entries[full] = &browserRelayEntry{relay: relay, refs: 1}
	return relay.URL(), r.releaseFunc(full), nil
}

func (r *browserRelayRegistry) release(full string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.entries[full]
	if !ok {
		return
	}
	e.refs--
	if e.refs > 0 {
		return
	}
	_ = e.relay.Close()
	delete(r.entries, full)
}

func (r *browserRelayRegistry) releaseFunc(full string) func() {
	var once sync.Once
	return func() { once.Do(func() { r.release(full) }) }
}

// rewriteBrowserProxyToRelay swaps --proxy-server for the per-identity relay
// when it points at the recording proxy. Browsers routed elsewhere (or without
// run attribution) are returned unchanged with a nil release.
func rewriteBrowserProxyToRelay(ctx context.Context, args []string) ([]string, func()) {
	recording := recordingProxyURLValue()
	if recording == "" {
		return args, nil
	}
	target, ok := proxyServerArg(args)
	if !ok || !sameProxyAddress(target, recording) {
		return args, nil
	}
	id, key := browserSourceIdentity(ctx)
	if key == "" {
		return args, nil
	}
	relayURL, release, err := browserRelays.acquire(key, recording, id)
	if err != nil {
		log.Printf("[mcp] 本机浏览器归因 relay 启动失败，沿用原代理配置: %v", err)
		return args, nil
	}
	if relayURL == "" {
		return args, nil
	}
	return replaceProxyServerArg(args, relayURL), release
}

func proxyServerArg(args []string) (string, bool) {
	for i := 0; i < len(args); i++ {
		if args[i] == "--proxy-server" && i+1 < len(args) {
			return args[i+1], true
		}
		if strings.HasPrefix(args[i], "--proxy-server=") {
			return strings.TrimPrefix(args[i], "--proxy-server="), true
		}
	}
	return "", false
}

func replaceProxyServerArg(args []string, value string) []string {
	out := append([]string(nil), args...)
	for i := 0; i < len(out); i++ {
		if out[i] == "--proxy-server" && i+1 < len(out) {
			out[i+1] = value
			return out
		}
		if strings.HasPrefix(out[i], "--proxy-server=") {
			out[i] = "--proxy-server=" + value
			return out
		}
	}
	return out
}

func sameProxyAddress(a, b string) bool {
	ua, err := url.Parse(strings.TrimSpace(a))
	if err != nil {
		return false
	}
	ub, err := url.Parse(strings.TrimSpace(b))
	if err != nil {
		return false
	}
	return strings.EqualFold(ua.Host, ub.Host)
}

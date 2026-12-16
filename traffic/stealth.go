package traffic

import (
	"log"
	"strings"

	"github.com/Autumn-27/artex/stealth"
	mproxy "github.com/lqqyt2423/go-mitmproxy/proxy"
)

// SetStealthPolicyProvider installs the stealth policy source. The proxy reads
// it on each request; nil disables stealth.
func (t *Traffic) SetStealthPolicyProvider(fn func() stealth.Policy) {
	if t == nil {
		return
	}
	if fn == nil {
		t.stealthCtl.Store(nil)
		return
	}
	t.stealthCtl.Store(stealth.NewController(fn))
}

// stealthFlow identifies the stealth state bucket for a tracked flow's
// response so backoff feeds the same (host, seed) identity that made the request.
type stealthFlow struct {
	host string
	seed string
}

func (t *Traffic) applyStealthRequest(f *mproxy.Flow) {
	if f == nil || f.Request == nil {
		return
	}
	critical := stealth.TakeCritical(f.Request.Header)
	ctl := t.stealthCtl.Load()
	if ctl == nil {
		return
	}
	host := ""
	if f.Request.URL != nil {
		host = strings.ToLower(f.Request.URL.Hostname())
	}
	if host == "" {
		host = strings.ToLower(hostOnly(f.Request.Header.Get("Host")))
	}
	if host == "" {
		return
	}
	var src SourceIdentity
	if v, ok := t.flowAttr.Load(f.Id); ok {
		src, _ = v.(SourceIdentity)
	}
	seed := stealthSeed(src, host)
	res := ctl.BeforeRequest(host, f.Request.Method, seed, f.Request.Header, critical)
	if res.Tracked {
		t.stealthFlows.Store(f.Id, stealthFlow{host: host, seed: seed})
	}
}

// stealthSeed pins identity per host and per originating session/container so a
// task keeps one coherent browser identity instead of rotating every request.
func stealthSeed(src SourceIdentity, host string) string {
	parts := []string{host}
	candidates := []string{src.SessionID, src.ContainerID, src.OwnerID, src.SrcIP}
	if src.Scope != "" || src.OwnerID != "" {
		candidates = append(candidates, src.Scope+"/"+src.OwnerID)
	}
	for _, v := range candidates {
		if v = strings.TrimSpace(v); v != "" && v != "/" {
			parts = append(parts, v)
			break
		}
	}
	return strings.Join(parts, "|")
}

func (t *Traffic) observeStealthResponse(f *mproxy.Flow) {
	if f == nil {
		return
	}
	v, ok := t.stealthFlows.LoadAndDelete(f.Id)
	if !ok || f.Response == nil {
		return
	}
	ctl := t.stealthCtl.Load()
	if ctl == nil {
		return
	}
	flow, _ := v.(stealthFlow)
	if obs := ctl.ObserveResponse(flow.host, flow.seed, f.Response.StatusCode); obs.Degraded {
		log.Printf("[stealth] %s 连续返回受限状态，暂停该身份的表现层改写（保持节律，降级窗口 10 分钟）", flow.host)
	}
}

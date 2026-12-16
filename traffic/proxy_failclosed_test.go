package traffic

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"
)

func TestBlockedUpstreamFailsClosedInsteadOfDialingDirect(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var accepted atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = c.Close()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := dialTCPThroughUpstream(ctx, BlockedUpstream, ln.Addr().String(), time.Second); err == nil {
		t.Fatal("dial through unavailable egress route succeeded; expected fail-closed error")
	}
	if n := accepted.Load(); n != 0 {
		t.Fatalf("target accepted %d direct connections through an unavailable egress route", n)
	}
}

func TestResolveUpstreamReturnsBlockedSentinel(t *testing.T) {
	tr := &Traffic{}
	tr.SetUpstreamResolver(func(src SourceIdentity) (*url.URL, bool) {
		if src.Scope == "task" && src.OwnerID == "unavailable" {
			return BlockedUpstream, true
		}
		return nil, false
	})
	if u := tr.resolveUpstreamForSource(SourceIdentity{Scope: "task", OwnerID: "unavailable"}); !IsBlockedUpstream(u) {
		t.Fatalf("unavailable route resolved to %v, want BlockedUpstream", u)
	}
}

func TestProxyFailClosedWhenRouteUnavailable(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("reached"))
	}))
	defer target.Close()

	tr, addr := startProxy(t, false)
	tr.SetUpstreamResolver(func(src SourceIdentity) (*url.URL, bool) {
		if src.Scope == "task" && src.OwnerID == "noroute" {
			return BlockedUpstream, true
		}
		return nil, false
	})
	proxyURL, err := url.Parse(FormatProxyContextURL("http://"+addr, SourceIdentity{Scope: "task", OwnerID: "noroute"}))
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   3 * time.Second,
	}
	// go-mitmproxy answers a failed upstream dial with an HTTP 502 rather than a
	// transport error, so the assertion is on the status code plus zero target hits.
	resp, err := client.Get(target.URL)
	if err != nil {
		t.Fatalf("proxy should surface a 502 response, got transport error: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("unavailable egress route returned %d, want 502", resp.StatusCode)
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("target received %d direct requests while egress route was unavailable", n)
	}
}

func TestRemotePolicyUnresolvedProxyRouteIsFailClosed(t *testing.T) {
	state := NewRemotePolicyState("", nil, nil, nil)
	state.Apply(GatewayPolicySnapshot{
		GlobalUpstreamURL: "http://127.0.0.1:19999",
		ContainerRoutes: map[string]GatewayContainerRoute{
			"task:pool-empty": {Scope: "task", OwnerID: "pool-empty", Mode: "pool"},
			"task:proxy-bad":  {Scope: "task", OwnerID: "proxy-bad", Mode: "proxy", ProxyURL: "not-a-url"},
			"task:direct":     {Scope: "task", OwnerID: "direct", Mode: "direct"},
		},
	})
	for _, id := range []string{"pool-empty", "proxy-bad"} {
		if u := state.ResolveUpstream(SourceIdentity{Scope: "task", OwnerID: id}); !IsBlockedUpstream(u) {
			t.Fatalf("task:%s resolved to %v, want BlockedUpstream", id, u)
		}
	}
	if u := state.ResolveUpstream(SourceIdentity{Scope: "task", OwnerID: "direct"}); u != nil {
		t.Fatalf("explicit direct route resolved to %v, want nil", u)
	}
	if u := state.ResolveUpstream(SourceIdentity{Scope: "task", OwnerID: "unset"}); u == nil || IsBlockedUpstream(u) {
		t.Fatalf("unset task should inherit the global proxy, got %v", u)
	}
}

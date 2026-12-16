package traffic

import (
	"net"
	"net/url"
	"testing"
)

func TestProxyRoutedChecksSkipLocalDNS(t *testing.T) {
	oldLookup := lookupHostIPs
	calls := 0
	lookupHostIPs = func(host string) ([]net.IP, error) {
		calls++
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}
	defer func() { lookupHostIPs = oldLookup }()

	tr := &Traffic{}
	tr.EnableSSRFGuard(SSRFGuardConfig{Enabled: true})
	tr.SetEgressBlacklist([]EgressBlacklistRule{
		{ID: "cidr-1", Enabled: true, Kind: "cidr", Pattern: "93.184.216.0/24"},
	})
	up, _ := url.Parse("http://127.0.0.1:19999")
	tr.SetUpstreamResolver(func(src SourceIdentity) (*url.URL, bool) {
		if src.Scope == "task" && src.OwnerID == "routed" {
			return up, true
		}
		return nil, false
	})
	routed := SourceIdentity{Scope: "task", OwnerID: "routed"}
	direct := SourceIdentity{Scope: "task", OwnerID: "direct"}

	// Proxy-routed traffic: hostname checks (guard + blacklist) must not resolve
	// locally, so the target domain never reaches the host's DNS resolver.
	if m := tr.checkOutboundForSource("target.example", "https", routed); m != nil {
		t.Fatalf("proxy-routed hostname unexpectedly blocked: %+v", m)
	}
	if calls != 0 {
		t.Fatalf("proxy-routed checks performed %d local DNS lookups, want 0", calls)
	}

	// Direct traffic keeps the resolver-backed rebinding check.
	if m := tr.checkOutboundForSource("target.example", "https", direct); m == nil {
		t.Fatal("direct traffic should resolve and match the CIDR rule")
	}
	if calls == 0 {
		t.Fatal("direct traffic did not resolve locally")
	}

	// Literal-IP rules still apply without DNS resolution.
	if m := tr.checkOutboundForSource("127.0.0.1:80", "http", routed); m == nil {
		t.Fatal("literal SSRF target must stay blocked for proxy-routed traffic")
	}
	if m := tr.checkOutboundForSource("93.184.216.34:443", "https", routed); m == nil {
		t.Fatal("literal IP blacklist match must stay blocked without DNS")
	}
}

func TestRemotePolicyProxyRoutedChecksSkipLocalDNS(t *testing.T) {
	oldLookup := lookupHostIPs
	calls := 0
	lookupHostIPs = func(host string) ([]net.IP, error) {
		calls++
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}
	defer func() { lookupHostIPs = oldLookup }()

	state := NewRemotePolicyState("", nil, nil, nil)
	state.Apply(GatewayPolicySnapshot{
		SSRF:              &GatewaySSRFPolicy{Enabled: true},
		GlobalUpstreamURL: "http://127.0.0.1:19999",
	})
	src := SourceIdentity{Scope: "task", OwnerID: "7"}
	if d := state.CheckOutbound("target.example", "https", src); d != nil {
		t.Fatalf("proxy-routed gateway check unexpectedly blocked: %+v", d)
	}
	if calls != 0 {
		t.Fatalf("gateway check performed %d local DNS lookups, want 0", calls)
	}
	if d := state.CheckOutbound("127.0.0.1:80", "http", src); d == nil {
		t.Fatal("literal SSRF target must stay blocked in gateway check")
	}
}

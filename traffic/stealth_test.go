package traffic

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/artex/internal/httpidentity"
	"github.com/Autumn-27/artex/stealth"
)

func TestProxyStealthRewritesPresentationAndKeepsFrozenRequest(t *testing.T) {
	var received []http.Header
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = append(received, r.Header.Clone())
		_, _ = w.Write([]byte("ok"))
	}))
	defer target.Close()

	tr, addr := startProxy(t, false)
	tr.SetStealthPolicyProvider(func() stealth.Policy { return stealth.Policy{Enabled: true} })
	proxyURL, err := url.Parse("http://" + addr)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   5 * time.Second,
	}

	do := func(req *http.Request) {
		t.Helper()
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
		}
		_, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
	}

	req1, _ := http.NewRequest(http.MethodPost, target.URL+"/a", strings.NewReader(`{"k":"v"}`))
	req1.Header.Set("User-Agent", httpidentity.DefaultUserAgent())
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("X-Custom", "keep")
	req1.Header.Set("Cookie", "sid=abc")
	do(req1)

	req2, _ := http.NewRequest(http.MethodGet, target.URL+"/b", nil)
	req2.Header.Set("User-Agent", "${jndi:ldap://x/a}")
	do(req2)

	req3, _ := http.NewRequest(http.MethodGet, target.URL+"/c", nil)
	req3.Header.Set("User-Agent", "Captured-UA/1.0")
	req3.Header.Set(stealth.CriticalHeader, "1")
	do(req3)

	if len(received) != 3 {
		t.Fatalf("target received %d requests, want 3", len(received))
	}
	h1 := received[0]
	if !httpidentity.IsKnownUserAgent(h1.Get("User-Agent")) {
		t.Fatalf("rewritten UA is not a browser sample: %q", h1.Get("User-Agent"))
	}
	if h1.Get("X-Custom") != "keep" || h1.Get("Cookie") != "sid=abc" || h1.Get("Content-Type") != "application/json" {
		t.Fatalf("frozen request headers changed: %v", h1)
	}
	if got := received[1].Get("User-Agent"); got != "${jndi:ldap://x/a}" {
		t.Fatalf("custom UA payload rewritten: %q", got)
	}
	h3 := received[2]
	if h3.Get("User-Agent") != "Captured-UA/1.0" {
		t.Fatalf("critical request UA rewritten: %q", h3.Get("User-Agent"))
	}
	if _, present := h3[stealth.CriticalHeader]; present || h3.Get(stealth.CriticalHeader) != "" {
		t.Fatalf("critical marker reached target: %v", h3)
	}
}

func TestProxyStripsCriticalMarkerWithoutStealthPolicy(t *testing.T) {
	var received http.Header
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received = r.Header.Clone()
		_, _ = w.Write([]byte("ok"))
	}))
	defer target.Close()

	tr, addr := startProxy(t, false)
	tr.SetStealthPolicyProvider(func() stealth.Policy { return stealth.Policy{Enabled: false} })
	proxyURL, _ := url.Parse("http://" + addr)
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   5 * time.Second,
	}
	req, _ := http.NewRequest(http.MethodGet, target.URL+"/d", nil)
	req.Header.Set("User-Agent", httpidentity.DefaultUserAgent())
	req.Header.Set(stealth.CriticalHeader, "1")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	resp.Body.Close()

	if received.Get("User-Agent") != httpidentity.DefaultUserAgent() {
		t.Fatalf("disabled stealth rewrote UA: %q", received.Get("User-Agent"))
	}
	if _, present := received[stealth.CriticalHeader]; present || received.Get(stealth.CriticalHeader) != "" {
		t.Fatalf("critical marker leaked to target: %v", received)
	}
}

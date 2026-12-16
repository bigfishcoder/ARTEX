package traffic

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// headCapture is a raw TCP endpoint that records the first request head it
// receives and answers with a fixed response, standing in for the recording
// proxy when only the on-wire bytes matter.
func headCapture(t *testing.T) (addr string, heads chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	heads = make(chan string, 4)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
				buf := make([]byte, 0, 1024)
				tmp := make([]byte, 512)
				for {
					n, rerr := c.Read(tmp)
					buf = append(buf, tmp[:n]...)
					if strings.Contains(string(buf), "\r\n\r\n") || rerr != nil {
						break
					}
				}
				heads <- string(buf)
				_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
			}(conn)
		}
	}()
	return ln.Addr().String(), heads
}

func relayRoundTrip(t *testing.T, relayAddr, rawRequest string) string {
	t.Helper()
	conn, err := net.DialTimeout("tcp", relayAddr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err = io.WriteString(conn, rawRequest); err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestLocalContextRelayInjectsTagOnFirstHead(t *testing.T) {
	upstream, heads := headCapture(t)
	id := SourceIdentity{Scope: "task", OwnerID: "42", IntentID: 7}
	relay, err := NewLocalContextRelay("http://"+upstream, id)
	if err != nil {
		t.Fatal(err)
	}
	if relay == nil {
		t.Fatal("relay not created for a tagged identity")
	}
	defer relay.Close()

	resp := relayRoundTrip(t, relay.Addr(), "GET http://target.example/api HTTP/1.1\r\nHost: target.example\r\n\r\n")
	if !strings.Contains(resp, "200 OK") {
		t.Fatalf("response through relay = %q", resp)
	}

	head := <-heads
	req, err := http.ReadRequest(bufio.NewReader(strings.NewReader(head)))
	if err != nil {
		t.Fatalf("forwarded head is not a valid request: %v\n%s", err, head)
	}
	if got, want := req.Header.Get("Proxy-Authorization"), ProxyAuthorizationHeader(id); got != want {
		t.Fatalf("Proxy-Authorization = %q, want %q", got, want)
	}
	parsed, _, ok := parseAndStripProxyContext(req.Header)
	if !ok || parsed.Scope != "task" || parsed.OwnerID != "42" || parsed.IntentID != 7 {
		t.Fatalf("tag did not round-trip: %+v ok=%v", parsed, ok)
	}
	if req.Header.Get("Proxy-Authorization") != "" {
		t.Fatal("parseAndStripProxyContext left the tag on the request")
	}
}

func TestLocalContextRelayKeepsClientProxyAuthorization(t *testing.T) {
	upstream, heads := headCapture(t)
	relay, err := NewLocalContextRelay("http://"+upstream, SourceIdentity{Scope: "task", OwnerID: "42"})
	if err != nil || relay == nil {
		t.Fatalf("relay = %v, err = %v", relay, err)
	}
	defer relay.Close()

	relayRoundTrip(t, relay.Addr(), "GET http://target.example/ HTTP/1.1\r\nHost: target.example\r\nProxy-Authorization: Basic Zm9vOmJhcg==\r\n\r\n")
	head := <-heads
	if n := strings.Count(strings.ToLower(head), "proxy-authorization:"); n != 1 {
		t.Fatalf("Proxy-Authorization count = %d, want 1:\n%s", n, head)
	}
	if !strings.Contains(head, "Basic Zm9vOmJhcg==") {
		t.Fatalf("client Proxy-Authorization was replaced:\n%s", head)
	}
}

func TestLocalContextRelaySkipsEmptyIdentity(t *testing.T) {
	relay, err := NewLocalContextRelay("http://127.0.0.1:1", SourceIdentity{})
	if err != nil || relay != nil {
		t.Fatalf("empty identity produced relay=%v err=%v", relay, err)
	}
}

func TestLocalContextRelayPreservesTaskAttributionThroughProxy(t *testing.T) {
	tr, proxyAddr := startProxy(t, false)
	sources := make(chan SourceIdentity, 8)
	tr.SetUpstreamResolver(func(src SourceIdentity) (*url.URL, bool) {
		select {
		case sources <- src:
		default:
		}
		return nil, false
	})

	id := SourceIdentity{Scope: "task", OwnerID: "42", IntentID: 7}
	relay, err := NewLocalContextRelay("http://"+proxyAddr, id)
	if err != nil || relay == nil {
		t.Fatalf("relay = %v, err = %v", relay, err)
	}
	defer relay.Close()

	leaked := make(chan string, 1)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked <- r.Header.Get("Proxy-Authorization")
		_, _ = io.WriteString(w, "reached")
	}))
	defer target.Close()

	proxyURL, _ := url.Parse(relay.URL())
	client := &http.Client{
		Timeout:   3 * time.Second,
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
	}
	resp, err := client.Get(target.URL + "/api")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "reached" {
		t.Fatalf("target body = %q", body)
	}
	select {
	case got := <-leaked:
		if got != "" {
			t.Fatalf("Proxy-Authorization leaked to the target: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("target handler never ran")
	}

	deadline := time.After(2 * time.Second)
	for {
		select {
		case src := <-sources:
			if src.Scope == "task" && src.OwnerID == "42" && src.IntentID == 7 {
				return
			}
		case <-deadline:
			t.Fatal("proxy never saw the relayed task attribution")
		}
	}
}

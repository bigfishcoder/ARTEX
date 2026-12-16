package server

import (
	"context"
	"net/url"
	"testing"

	"github.com/Autumn-27/artex/agent"
	"github.com/Autumn-27/artex/traffic"
)

func TestBrowserSourceIdentityFromRunInfo(t *testing.T) {
	taskCtx := agent.WithRunInfo(context.Background(), agent.RunInfo{TaskID: 5, IntentID: 9})
	id, key := browserSourceIdentity(taskCtx)
	if key != "task:5" || id.Scope != "task" || id.OwnerID != "5" || id.IntentID != 9 {
		t.Fatalf("task identity = %+v key=%q", id, key)
	}
	chatCtx := agent.WithRunInfo(context.Background(), agent.RunInfo{SessionID: "conv-1"})
	id, key = browserSourceIdentity(chatCtx)
	if key != "session:conv-1" || id.Scope != "session" || id.OwnerID != "conv-1" || id.SessionID != "conv-1" {
		t.Fatalf("session identity = %+v key=%q", id, key)
	}
	if id, key := browserSourceIdentity(context.Background()); key != "" || id != (traffic.SourceIdentity{}) {
		t.Fatalf("bare context produced identity %+v key=%q", id, key)
	}
}

func TestRewriteBrowserProxyToRelaySwapsRecordingProxy(t *testing.T) {
	const recording = "http://127.0.0.1:8788"
	setRecordingProxyURL(recording)
	t.Cleanup(func() { setRecordingProxyURL("") })

	ctx := agent.WithRunInfo(context.Background(), agent.RunInfo{TaskID: 11, IntentID: 3})
	original := []string{"--headless", "--proxy-server", recording}

	out, release := rewriteBrowserProxyToRelay(ctx, original)
	if release == nil {
		t.Fatal("browser routed through the recording proxy was not relayed")
	}
	if original[2] != recording {
		t.Fatalf("rewrite mutated its input slice: %v", original)
	}
	got, ok := proxyServerArg(out)
	if !ok || got == recording {
		t.Fatalf("--proxy-server = %q, want a relay address", got)
	}
	u, err := url.Parse(got)
	if err != nil || u.Hostname() != "127.0.0.1" || u.User != nil {
		t.Fatalf("relay address %q is not a credential-free loopback URL", got)
	}

	// A second browser client for the same task shares the listener.
	out2, release2 := rewriteBrowserProxyToRelay(ctx, original)
	if release2 == nil {
		t.Fatal("second launch did not reuse the relay")
	}
	got2, _ := proxyServerArg(out2)
	if got2 != got {
		t.Fatalf("same task got two relay addresses: %q vs %q", got, got2)
	}

	release()
	if _, stillOpen := browserRelays.entries["task:11\x00"+recording]; !stillOpen {
		t.Fatal("relay was torn down while a browser client still held it")
	}
	release2()
	if _, stillOpen := browserRelays.entries["task:11\x00"+recording]; stillOpen {
		t.Fatal("relay leaked after the last browser client closed")
	}
}

func TestRewriteBrowserProxyToRelayEqualsFormAndSkips(t *testing.T) {
	const recording = "http://127.0.0.1:8788"
	setRecordingProxyURL(recording)
	t.Cleanup(func() { setRecordingProxyURL("") })
	ctx := agent.WithRunInfo(context.Background(), agent.RunInfo{TaskID: 12})

	out, release := rewriteBrowserProxyToRelay(ctx, []string{"--proxy-server=" + recording})
	if release == nil {
		t.Fatal("--proxy-server=<recording> form was not relayed")
	}
	defer release()
	got, ok := proxyServerArg(out)
	if !ok || got == recording || out[0] != "--proxy-server="+got {
		t.Fatalf("equals form not rewritten: %v", out)
	}

	other := []string{"--proxy-server", "http://127.0.0.1:9999"}
	if out, release := rewriteBrowserProxyToRelay(ctx, other); release != nil || out[1] != other[1] {
		t.Fatalf("foreign proxy target was relayed: %v", out)
	}

	if out, release := rewriteBrowserProxyToRelay(context.Background(), []string{"--proxy-server", recording}); release != nil || out[1] != recording {
		t.Fatalf("unattributed launch was relayed: %v", out)
	}

	setRecordingProxyURL("")
	if out, release := rewriteBrowserProxyToRelay(ctx, []string{"--proxy-server", recording}); release != nil || out[1] != recording {
		t.Fatalf("launch relayed while capture is off: %v", out)
	}
}

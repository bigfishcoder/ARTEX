package httpidentity

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestApplyOnWire(t *testing.T) {
	for _, tc := range []struct{ name, value, want string }{
		{"empty", "", ""},
		{"configured", " Captured-UA/1.0 ", "Captured-UA/1.0"},
		{"whitespace", "   ", ""},
		{"injection", "ok\r\nX-Injected: yes", ""},
		{"non-ascii", "客户端", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ARTEX_HTTP_USER_AGENT", tc.value)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got := r.UserAgent()
				if tc.want == "" && !slices.Contains(userAgents[:], got) {
					t.Errorf("default User-Agent is not a browser sample: %q", got)
				} else if tc.want != "" && got != tc.want {
					t.Errorf("User-Agent = %q, want %q", got, tc.want)
				}
				if r.Header.Get("X-Injected") != "" {
					t.Error("header injection")
				}
			}))
			defer server.Close()
			req, err := http.NewRequest(http.MethodGet, server.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			Apply(req)
			resp, err := server.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
		})
	}
}

func TestRandomUserAgentSelection(t *testing.T) {
	if len(userAgents) != 20 {
		t.Fatalf("pool size = %d, want 20", len(userAgents))
	}
	seen := make(map[string]bool, len(userAgents))
	// Exercise every choice deterministically without a statistical/flaky test.
	for index, want := range userAgents {
		if seen[want] {
			t.Errorf("duplicate sample: %q", want)
		}
		seen[want] = true
		if got := randomUserAgent(bytes.NewReader([]byte{byte(index)})); got != want {
			t.Errorf("choice %d = %q, want %q", index, got, want)
		}
	}
	if got := randomUserAgent(bytes.NewReader(nil)); got != userAgents[0] {
		t.Errorf("entropy failure fallback = %q", got)
	}
}

func TestApplyUserAgentAddsMatchingHeaders(t *testing.T) {
	for _, sample := range userAgents {
		t.Run(sample, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, "http://example.test/", nil)
			if err != nil {
				t.Fatal(err)
			}
			ApplyUserAgent(req, sample)
			if got := req.Header.Get("User-Agent"); got != sample {
				t.Fatalf("User-Agent = %q, want %q", got, sample)
			}
			if req.Header.Get("Accept") == "" || req.Header.Get("Accept-Language") == "" {
				t.Fatalf("missing browser navigation headers: %v", req.Header)
			}
			if req.Header.Get("Sec-Fetch-Mode") != "navigate" {
				t.Fatalf("Sec-Fetch-Mode = %q", req.Header.Get("Sec-Fetch-Mode"))
			}
			profile, ok := profileFor(sample)
			if !ok {
				t.Fatalf("profile not found for %q", sample)
			}
			chromium := profile.browser == "chrome" || profile.browser == "edge"
			if chromium {
				hint := req.Header.Get("Sec-Ch-Ua")
				if hint == "" || req.Header.Get("Sec-Ch-Ua-Platform") == "" {
					t.Fatalf("missing client hints: %v", req.Header)
				}
				if !strings.Contains(hint, `v="`+profile.major+`"`) {
					t.Fatalf("client hint %q does not match UA major %q", hint, profile.major)
				}
			} else if req.Header.Get("Sec-Ch-Ua") != "" {
				t.Fatalf("non-Chromium UA sent client hints: %q", req.Header.Get("Sec-Ch-Ua"))
			}
		})
	}
}

func TestApplyUserAgentPreservesExplicitHeaders(t *testing.T) {
	sample := userAgents[0]
	req, err := http.NewRequest(http.MethodGet, "http://example.test/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/custom")
	req.Header.Set("Accept-Language", "fr-FR")
	req.Header.Set("Sec-Ch-Ua", "custom-brand")
	ApplyUserAgent(req, sample)
	if got := req.Header.Get("Accept"); got != "application/custom" {
		t.Errorf("Accept = %q", got)
	}
	if got := req.Header.Get("Accept-Language"); got != "fr-FR" {
		t.Errorf("Accept-Language = %q", got)
	}
	if got := req.Header.Get("Sec-Ch-Ua"); got != "custom-brand" {
		t.Errorf("Sec-Ch-Ua = %q", got)
	}
	if req.Header.Get("Sec-Fetch-Mode") != "navigate" {
		t.Error("missing derived Sec-Fetch-Mode")
	}
}

func TestApplyUserAgentCustomValueGetsNoBrowserHeaders(t *testing.T) {
	for _, ua := range []string{"", "Captured-UA/1.0"} {
		req, err := http.NewRequest(http.MethodGet, "http://example.test/", nil)
		if err != nil {
			t.Fatal(err)
		}
		ApplyUserAgent(req, ua)
		if got := req.Header.Get("User-Agent"); got != ua {
			t.Errorf("User-Agent = %q, want %q", got, ua)
		}
		if req.Header.Get("Accept") != "" || req.Header.Get("Sec-Ch-Ua") != "" || req.Header.Get("Sec-Fetch-Mode") != "" {
			t.Errorf("custom UA received browser headers: %v", req.Header)
		}
	}
}

func TestApplyUserAgentPostUsesFetchHeaders(t *testing.T) {
	req, err := http.NewRequest(http.MethodPost, "http://example.test/api", nil)
	if err != nil {
		t.Fatal(err)
	}
	ApplyUserAgent(req, userAgents[0])
	if got := req.Header.Get("Sec-Fetch-Mode"); got != "cors" {
		t.Errorf("Sec-Fetch-Mode = %q, want cors", got)
	}
	if got := req.Header.Get("Accept"); got != "*/*" {
		t.Errorf("Accept = %q, want */*", got)
	}
}

func TestIsAutomationUserAgent(t *testing.T) {
	for _, ua := range []string{
		"curl/7.88.1", "curl/8.24.0", "Wget/1.21.4", "python-requests/2.31.0",
		"Python-urllib/3.11", "Go-http-client/1.1", "requests",
	} {
		if !IsAutomationUserAgent(ua) {
			t.Errorf("IsAutomationUserAgent(%q) = false, want true", ua)
		}
	}
	for _, ua := range []string{"", "Captured-UA/1.0", userAgents[0], userAgents[18]} {
		if IsAutomationUserAgent(ua) {
			t.Errorf("IsAutomationUserAgent(%q) = true, want false", ua)
		}
	}
}

func TestNormalizeProxyHeaders(t *testing.T) {
	header := http.Header{
		"User-Agent":          {"curl/7.88.1"},
		"Accept":              {"*/*"},
		"Proxy-Connection":    {"Keep-Alive"},
		"Proxy-Authorization": {"Basic eA=="},
	}
	NormalizeProxyHeaders(header, http.MethodGet)
	if got := header.Get("User-Agent"); got != DefaultUserAgent() {
		t.Fatalf("User-Agent = %q, want %q", got, DefaultUserAgent())
	}
	if header.Get("Proxy-Connection") != "" || header.Get("Proxy-Authorization") != "" {
		t.Fatalf("proxy headers not stripped: %v", header)
	}
	if header.Get("Accept") != "*/*" {
		t.Errorf("explicit Accept = %q, want preserved */*", header.Get("Accept"))
	}
	if header.Get("Accept-Language") == "" || header.Get("Sec-Ch-Ua") == "" {
		t.Errorf("missing derived browser headers: %v", header)
	}

	custom := http.Header{"User-Agent": {"Captured-UA/1.0"}}
	NormalizeProxyHeaders(custom, http.MethodGet)
	if got := custom.Get("User-Agent"); got != "Captured-UA/1.0" {
		t.Errorf("custom UA rewritten: %q", got)
	}
	absent := http.Header{}
	NormalizeProxyHeaders(absent, http.MethodGet)
	if _, present := absent["User-Agent"]; present {
		t.Error("missing UA was reintroduced")
	}
}

func TestBrowserUserAgentMatchesPlatform(t *testing.T) {
	for _, tc := range []struct {
		goos     string
		platform string
	}{
		{"windows", `"Windows"`},
		{"darwin", `"macOS"`},
		{"linux", `"Linux"`},
	} {
		ua := BrowserUserAgent(tc.goos)
		if !slices.Contains(userAgents[:], ua) {
			t.Errorf("BrowserUserAgent(%s) not in pool: %q", tc.goos, ua)
		}
		if strings.Contains(ua, "HeadlessChrome") {
			t.Errorf("BrowserUserAgent(%s) exposes headless: %q", tc.goos, ua)
		}
		headers := HeadersForUserAgent(ua, http.MethodGet)
		if headers["Sec-Ch-Ua-Platform"] != tc.platform {
			t.Errorf("BrowserUserAgent(%s) platform = %q, want %q", tc.goos, headers["Sec-Ch-Ua-Platform"], tc.platform)
		}
	}
}

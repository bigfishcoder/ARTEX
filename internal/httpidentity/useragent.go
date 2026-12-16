// Package httpidentity defines the explicit identity for target-facing HTTP requests.
package httpidentity

import (
	"crypto/rand"
	"io"
	"math/big"
	"net/http"
	"os"
	"strings"
)

// Keep these 20 standard desktop browser UA samples in sync with the standalone
// Python templates. Reviewed 2026-11-11; see HTTP_USER_AGENT.md for versions and
// vendor format references. Keep normal reduced platform/version fields and no
// tool identifiers, device-specific details or custom suffixes.
var userAgents = [...]string{
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36",
	"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36",
	"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/155.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/155.0.0.0 Safari/537.36",
	"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/155.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/154.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/154.0.0.0 Safari/537.36",
	"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/154.0.0.0 Safari/537.36",
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36 Edg/157.0.0.0",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/157.0.0.0 Safari/537.36 Edg/157.0.0.0",
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36 Edg/156.0.0.0",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36 Edg/156.0.0.0",
	"Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:159.0) Gecko/20100101 Firefox/159.0",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10.15; rv:159.0) Gecko/20100101 Firefox/159.0",
	"Mozilla/5.0 (X11; Linux x86_64; rv:159.0) Gecko/20100101 Firefox/159.0",
	"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/27.1 Safari/605.1.15",
}

// UserAgent returns the configured printable ASCII value, or a random browser
// sample when unset, empty or malformed. Call once per logical request and reuse
// the selected value for redirects and retries.
func UserAgent() string {
	value := strings.Trim(os.Getenv("ARTEX_HTTP_USER_AGENT"), " ")
	for _, c := range value {
		if c < 32 || c > 126 {
			return randomUserAgent(rand.Reader)
		}
	}
	if value != "" {
		return value
	}
	return randomUserAgent(rand.Reader)
}

func randomUserAgent(source io.Reader) string {
	index, err := rand.Int(source, big.NewInt(int64(len(userAgents))))
	if err != nil {
		return userAgents[0] // Keep a valid nonempty UA if system entropy fails.
	}
	return userAgents[index.Int64()]
}

// KnownUserAgents returns a copy of the fixed browser UA samples.
func KnownUserAgents() []string {
	return append([]string(nil), userAgents[:]...)
}

// IsKnownUserAgent reports whether ua is one of the fixed browser samples.
func IsKnownUserAgent(ua string) bool {
	_, ok := profileFor(ua)
	return ok
}

// DefaultUserAgent is the stable desktop Chrome identity the proxy falls back
// to when a client identifies itself as a scripting tool.
func DefaultUserAgent() string { return userAgents[0] }

// BrowserUserAgent returns a fixed desktop Chrome UA whose advertised platform
// matches goos (windows, darwin, otherwise linux). Automated browser contexts
// use it as their explicit --user-agent so headless Chromium does not expose
// its HeadlessChrome UA.
func BrowserUserAgent(goos string) string {
	switch strings.ToLower(strings.TrimSpace(goos)) {
	case "windows":
		return userAgents[0]
	case "darwin":
		return userAgents[1]
	default:
		return userAgents[2]
	}
}

type browserProfile struct {
	browser  string // chrome, edge, firefox or safari
	platform string // Windows, macOS or Linux
	major    string
}

func profileFor(ua string) (browserProfile, bool) {
	known := false
	for _, sample := range userAgents {
		if sample == ua {
			known = true
			break
		}
	}
	if !known {
		return browserProfile{}, false
	}
	var p browserProfile
	switch {
	case strings.Contains(ua, "Windows NT"):
		p.platform = "Windows"
	case strings.Contains(ua, "Macintosh"):
		p.platform = "macOS"
	default:
		p.platform = "Linux"
	}
	switch {
	case strings.Contains(ua, "Edg/"):
		p.browser = "edge"
		p.major = versionAfter(ua, "Chrome/")
	case strings.Contains(ua, "Firefox/"):
		p.browser = "firefox"
		p.major = versionAfter(ua, "Firefox/")
	case strings.Contains(ua, "Version/") && strings.Contains(ua, "Safari/"):
		p.browser = "safari"
		p.major = versionAfter(ua, "Version/")
	default:
		p.browser = "chrome"
		p.major = versionAfter(ua, "Chrome/")
	}
	return p, p.major != ""
}

func versionAfter(ua, token string) string {
	index := strings.Index(ua, token)
	if index < 0 {
		return ""
	}
	rest := ua[index+len(token):]
	if dot := strings.IndexByte(rest, '.'); dot >= 0 {
		rest = rest[:dot]
	}
	return rest
}

// browserHeaders returns the headers a real browser sends with this UA so the
// header set does not contradict the advertised browser.
func (p browserProfile) browserHeaders(method string) map[string]string {
	headers := map[string]string{
		"Accept-Language": "en-US,en;q=0.9",
	}
	if p.browser == "chrome" || p.browser == "edge" {
		brand := `"Chromium";v="` + p.major + `", "Google Chrome";v="` + p.major + `", "Not_A Brand";v="24"`
		if p.browser == "edge" {
			brand = `"Chromium";v="` + p.major + `", "Microsoft Edge";v="` + p.major + `", "Not_A Brand";v="24"`
		}
		headers["Sec-Ch-Ua"] = brand
		headers["Sec-Ch-Ua-Mobile"] = "?0"
		headers["Sec-Ch-Ua-Platform"] = `"` + p.platform + `"`
	}
	if method == http.MethodGet || method == http.MethodHead {
		if p.browser == "chrome" || p.browser == "edge" {
			headers["Accept"] = "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,image/apng,*/*;q=0.8,application/signed-exchange;v=b3;q=0.7"
		} else {
			headers["Accept"] = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
		}
		headers["Upgrade-Insecure-Requests"] = "1"
		headers["Sec-Fetch-Dest"] = "document"
		headers["Sec-Fetch-Mode"] = "navigate"
		headers["Sec-Fetch-Site"] = "none"
		headers["Sec-Fetch-User"] = "?1"
	} else {
		headers["Accept"] = "*/*"
		headers["Sec-Fetch-Dest"] = "empty"
		headers["Sec-Fetch-Mode"] = "cors"
		headers["Sec-Fetch-Site"] = "same-origin"
	}
	return headers
}

// ApplyUserAgent sets req's User-Agent to ua (an explicit empty value suppresses
// it on the wire) and, when ua is one of the fixed browser samples, fills in the
// matching browser headers that are still absent. Explicitly configured headers
// are never overwritten.
func ApplyUserAgent(req *http.Request, ua string) {
	req.Header.Set("User-Agent", ua)
	profile, ok := profileFor(ua)
	if !ok {
		return
	}
	for name, value := range profile.browserHeaders(req.Method) {
		if _, present := req.Header[name]; !present {
			req.Header.Set(name, value)
		}
	}
}

// Apply selects an identity for this request; net/http preserves the chosen
// User-Agent and paired headers on redirects.
func Apply(req *http.Request) { ApplyUserAgent(req, UserAgent()) }

var automationUAPrefixes = []string{
	"curl/", "wget/", "requests", "python-requests/", "python-urllib/", "python-httpx/",
	"go-http-client/", "java/", "okhttp/", "node-fetch/", "undici", "axios/",
	"libwww-perl/", "guzzlehttp/", "httpie/", "aiohttp/", "apache-httpclient/",
	"powershell/", "mozilla/5.0 (compatible;",
}

// HeadersForUserAgent returns the browser header set matching ua for method
// when ua is one of the fixed browser samples; it returns nil for any other value.
func HeadersForUserAgent(ua, method string) map[string]string {
	profile, ok := profileFor(ua)
	if !ok {
		return nil
	}
	return profile.browserHeaders(method)
}

// IsAutomationUserAgent reports whether ua identifies a scripting client or
// HTTP library rather than a browser.
func IsAutomationUserAgent(ua string) bool {
	lower := strings.ToLower(strings.TrimSpace(ua))
	if lower == "" {
		return false
	}
	for _, prefix := range automationUAPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// NormalizeProxyHeaders strips proxy hop headers and replaces a known automation
// User-Agent (curl, Wget, requests, Go-http-client, ...) with the stable desktop
// browser identity plus its matching headers. Missing and explicit non-tool UAs
// are left untouched so the recording proxy never invents a client identity.
func NormalizeProxyHeaders(header http.Header, method string) {
	if header == nil {
		return
	}
	header.Del("Proxy-Connection")
	header.Del("Proxy-Authorization")
	header.Del("Proxy-Authenticate")
	values, present := header["User-Agent"]
	if !present || len(values) == 0 {
		return
	}
	if !IsAutomationUserAgent(values[0]) {
		return
	}
	fallback := DefaultUserAgent()
	header.Set("User-Agent", fallback)
	if profile, ok := profileFor(fallback); ok {
		for name, value := range profile.browserHeaders(method) {
			if _, present := header[name]; !present {
				header.Set(name, value)
			}
		}
	}
}

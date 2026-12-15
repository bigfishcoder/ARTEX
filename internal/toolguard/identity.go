package toolguard

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"github.com/Autumn-27/artex/internal/httpidentity"
)

const (
	identityAssetDirName      = ".artex-identity"
	identityBrowserScriptName = "browser-identity.js"
	sandboxIdentityDir        = "/workspace/" + identityAssetDirName
	sandboxDefaultPATH        = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	proxyBypassBlocked        = "【ARTEX 平台管控·非目标防御】禁止通过 unset/env -u 删除代理变量、--noproxy 或 NO_PROXY=* 绕过平台代理直连目标。请保留平台注入的 HTTP_PROXY/HTTPS_PROXY/ALL_PROXY；curl/wget/Python 的浏览器身份由平台自动注入，直接使用即可。"
)

var (
	proxyUnsetPattern         = regexp.MustCompile("(?i)(^|[;&|()\\s`])(unset(\\s+-v)?|export\\s+-n)[^\\n;&|]*\\b(https?|all|no)_proxy\\b")
	proxyEnvClearPattern      = regexp.MustCompile("(?i)(^|[;&|()\\s`])env\\s+(-u|--unset(=|\\s)|-i|--ignore-environment)")
	proxyEmptyAssignPattern   = regexp.MustCompile(`(?i)\b(https?|all|no)_proxy\s*=\s*(""|''|\s|$|[;&|])`)
	noProxyAssignPattern      = regexp.MustCompile("(?i)(^|[;&|()\\s`])(export\\s+)?no_proxy\\s*=")
	proxyBypassPattern        = regexp.MustCompile(`(?i)--noproxy(=|\s|$)|(^|[;&|()\s` + "`" + `])(no_proxy)=(\*|"|'|$)`)
	pythonEnvClearPattern     = regexp.MustCompile(`(?i)(os\.environ\s*\.\s*(pop|__delitem__)\s*\(\s*['"](https?|all|no)_proxy['"]|del\s+os\.environ\s*\[\s*['"](https?|all|no)_proxy['"]|os\.unsetenv\s*\(\s*['"](https?|all|no)_proxy['"])`)
	powershellEnvClearPattern = regexp.MustCompile(`(?i)(remove-item\s+(env:)?(https?|all|no)_proxy|\$env:(https?|all|no)_proxy\s*=\s*(''|""|\$null))`)
)

var commandIdentityBlockPatterns = []*regexp.Regexp{
	proxyUnsetPattern,
	proxyEnvClearPattern,
	proxyEmptyAssignPattern,
	noProxyAssignPattern,
	proxyBypassPattern,
	pythonEnvClearPattern,
	powershellEnvClearPattern,
}

// CheckCommandIdentity rejects shell commands that strip or bypass the platform's
// egress proxy environment. Keeping the proxy env intact is what guarantees
// target traffic stays on the platform's controlled egress path.
func CheckCommandIdentity(command string) error {
	if command == "" {
		return nil
	}
	for _, pattern := range commandIdentityBlockPatterns {
		if pattern.MatchString(command) {
			return errors.New(proxyBypassBlocked)
		}
	}
	return nil
}

// SandboxIdentityEnv writes browser-identity shims for curl, wget, Python and
// the browser init script under localRoot (the host side of the sandbox
// /workspace mount) and returns environment overrides for the sandbox process.
func SandboxIdentityEnv(localRoot string) ([]string, error) {
	if strings.TrimSpace(localRoot) == "" {
		return nil, errors.New("empty sandbox local root")
	}
	dir := filepath.Join(localRoot, identityAssetDirName)
	if err := writeIdentityAssets(dir); err != nil {
		return nil, err
	}
	return []string{
		"PATH=" + sandboxIdentityDir + "/bin:" + sandboxDefaultPATH,
		"PYTHONPATH=" + sandboxIdentityDir + "/py",
		"CURL_HOME=" + sandboxIdentityDir + "/curl",
		"WGETRC=" + sandboxIdentityDir + "/wgetrc",
		"NODE_OPTIONS=--require " + sandboxIdentityDir + "/node/preload.cjs",
		"ARTEX_BROWSER_UA=" + httpidentity.DefaultUserAgent(),
	}, nil
}

// HostIdentityEnv writes the same shims into a host temp directory and returns
// environment overrides for local (non-sandbox) shell/Python runs. Windows is a
// no-op because the shims are POSIX shell scripts.
func HostIdentityEnv() ([]string, error) {
	if runtime.GOOS == "windows" {
		return nil, nil
	}
	dir := filepath.Join(os.TempDir(), "artex-identity")
	if err := writeIdentityAssets(dir); err != nil {
		return nil, err
	}
	path := os.Getenv("PATH")
	if path == "" {
		path = sandboxDefaultPATH
	}
	py := filepath.Join(dir, "py")
	if existing := os.Getenv("PYTHONPATH"); existing != "" {
		py += string(os.PathListSeparator) + existing
	}
	nodeOptions := "--require " + filepath.Join(dir, "node", "preload.cjs")
	if existing := strings.TrimSpace(os.Getenv("NODE_OPTIONS")); existing != "" {
		nodeOptions += " " + existing
	}
	return []string{
		"PATH=" + filepath.Join(dir, "bin") + string(os.PathListSeparator) + path,
		"PYTHONPATH=" + py,
		"CURL_HOME=" + filepath.Join(dir, "curl"),
		"WGETRC=" + filepath.Join(dir, "wgetrc"),
		"NODE_OPTIONS=" + nodeOptions,
		"ARTEX_BROWSER_UA=" + httpidentity.DefaultUserAgent(),
	}, nil
}

// HostBrowserIdentityScript writes the browser init script for a local
// Playwright MCP process and returns its host path.
func HostBrowserIdentityScript() (string, error) {
	dir := filepath.Join(os.TempDir(), "artex-identity")
	if err := writeIdentityAssets(dir); err != nil {
		return "", err
	}
	return filepath.Join(dir, identityBrowserScriptName), nil
}

// SandboxBrowserIdentityScript writes the browser init script into the sandbox
// mount and returns its in-container path.
func SandboxBrowserIdentityScript(localRoot string) (string, error) {
	if strings.TrimSpace(localRoot) == "" {
		return "", errors.New("empty sandbox local root")
	}
	if err := writeIdentityAssets(filepath.Join(localRoot, identityAssetDirName)); err != nil {
		return "", err
	}
	return sandboxIdentityDir + "/" + identityBrowserScriptName, nil
}

// MergeIdentityEnv overlays identity overrides on base, prepending the identity
// shim entries to any PATH/PYTHONPATH already present in base so user-provided
// search paths keep working. listSep is the target environment's separator.
func MergeIdentityEnv(base, identity []string, listSep string) []string {
	if len(identity) == 0 {
		return MergeEnv(base, nil)
	}
	lookup := func(list []string, name string) string {
		for _, kv := range list {
			k, v, ok := strings.Cut(kv, "=")
			if ok && k == name {
				return v
			}
		}
		return ""
	}
	adjusted := append([]string(nil), identity...)
	for i, kv := range adjusted {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if k != "PATH" && k != "PYTHONPATH" && k != "NODE_OPTIONS" {
			continue
		}
		if existing := lookup(base, k); existing != "" {
			if k == "NODE_OPTIONS" {
				adjusted[i] = k + "=" + v + " " + existing
			} else {
				adjusted[i] = k + "=" + v + listSep + existing
			}
		}
	}
	return MergeEnv(base, adjusted)
}

// browserInitScript masks the automation signal Playwright leaves on the
// Navigator prototype. The matching desktop User-Agent is passed separately
// with --user-agent so headless Chromium stops advertising HeadlessChrome.
const browserInitScript = `(() => {
  try {
    Object.defineProperty(Navigator.prototype, 'webdriver', {
      get: () => undefined,
      configurable: true,
    });
  } catch (e) {}
})();
`

func writeIdentityAssets(dir string) error {
	ua := httpidentity.DefaultUserAgent()
	headers := shimHeaders(ua)
	if len(headers) == 0 {
		return fmt.Errorf("no browser identity headers for %q", ua)
	}
	binDir := filepath.Join(dir, "bin")
	curlDir := filepath.Join(dir, "curl")
	pyDir := filepath.Join(dir, "py")
	nodeDir := filepath.Join(dir, "node")
	for _, d := range []string{dir, binDir, curlDir, pyDir, nodeDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
		_ = os.Chmod(d, 0o755)
	}
	files := []struct {
		path string
		mode os.FileMode
		body string
	}{
		{filepath.Join(binDir, "curl"), 0o755, curlShim(ua, headers)},
		{filepath.Join(binDir, "wget"), 0o755, wgetShim(ua, headers)},
		{filepath.Join(curlDir, ".curlrc"), 0o644, fmt.Sprintf("user-agent = %q\n", ua)},
		{filepath.Join(dir, "wgetrc"), 0o644, "user_agent = " + ua + "\n"},
		{filepath.Join(pyDir, "sitecustomize.py"), 0o644, pythonSiteCustomize(headers)},
		{filepath.Join(nodeDir, "preload.cjs"), 0o644, nodePreload(headers)},
		{filepath.Join(dir, identityBrowserScriptName), 0o644, browserInitScript},
	}
	for _, f := range files {
		if err := os.WriteFile(f.path, []byte(f.body), f.mode); err != nil {
			return err
		}
		if err := os.Chmod(f.path, f.mode); err != nil {
			return err
		}
	}
	return nil
}

// shimHeaders is the subset of the browser profile that can be injected into
// generic script clients without altering content negotiation (Accept is left
// to each client's own default).
func shimHeaders(ua string) map[string]string {
	profile := httpidentity.HeadersForUserAgent(ua, http.MethodGet)
	out := map[string]string{"User-Agent": ua}
	for name, value := range profile {
		switch strings.ToLower(name) {
		case "accept-language", "sec-ch-ua", "sec-ch-ua-mobile", "sec-ch-ua-platform":
			out[name] = value
		}
	}
	return out
}

func shSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func sortedHeaderNames(headers map[string]string) []string {
	names := make([]string, 0, len(headers))
	for name := range headers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func headerFlagVar(name string) string {
	var b strings.Builder
	b.WriteString("has_")
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

func caseInsensitivePattern(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteByte('[')
			b.WriteRune(r - 32)
			b.WriteRune(r)
			b.WriteByte(']')
		case r >= 'A' && r <= 'Z':
			b.WriteByte('[')
			b.WriteRune(r)
			b.WriteRune(r + 32)
			b.WriteByte(']')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// headerMatchShell emits a case block matching a shell variable "$hdr" against
// the injected header names and marking each matching flag variable.
func headerMatchShell(headers map[string]string, indent string) string {
	var b strings.Builder
	b.WriteString(indent + "case \"$hdr\" in\n")
	for _, name := range sortedHeaderNames(headers) {
		b.WriteString(indent + "  " + caseInsensitivePattern(name) + ":*) " + headerFlagVar(name) + "=1 ;;\n")
	}
	b.WriteString(indent + "esac\n")
	return b.String()
}

func curlShim(ua string, headers map[string]string) string {
	names := sortedHeaderNames(headers)
	uaVar := headerFlagVar("User-Agent")
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("# ARTEX generated browser identity shim for curl.\n")
	b.WriteString("CURL=/usr/bin/curl\n")
	b.WriteString("[ -x \"$CURL\" ] || CURL=/usr/local/bin/curl\n")
	b.WriteString("UA=" + shSingleQuote(ua) + "\n")
	for _, name := range names {
		b.WriteString(headerFlagVar(name) + "=0\n")
	}
	b.WriteString("skip=0\n")
	b.WriteString("for arg in \"$@\"; do\n")
	b.WriteString("  if [ \"$skip\" = 1 ]; then\n")
	b.WriteString("    skip=0\n")
	b.WriteString("    hdr=\"$arg\"\n")
	b.WriteString(headerMatchShell(headers, "    "))
	b.WriteString("    continue\n")
	b.WriteString("  fi\n")
	b.WriteString("  case \"$arg\" in\n")
	b.WriteString("    -A|--user-agent) " + uaVar + "=1; skip=1 ;;\n")
	b.WriteString("    -A*|--user-agent=*) " + uaVar + "=1 ;;\n")
	b.WriteString("    -H|--header) skip=1 ;;\n")
	b.WriteString("    -H*)\n")
	b.WriteString("      hdr=\"${arg#-H}\"\n")
	b.WriteString(headerMatchShell(headers, "      "))
	b.WriteString("      ;;\n")
	b.WriteString("    --header=*)\n")
	b.WriteString("      hdr=\"${arg#--header=}\"\n")
	b.WriteString(headerMatchShell(headers, "      "))
	b.WriteString("      ;;\n")
	b.WriteString("  esac\n")
	b.WriteString("done\n")
	b.WriteString("if [ \"$" + uaVar + "\" = 0 ]; then\n")
	b.WriteString("  set -- -A \"$UA\" \"$@\"\n")
	for _, name := range names {
		if strings.EqualFold(name, "User-Agent") {
			continue
		}
		varName := headerFlagVar(name)
		b.WriteString("  if [ \"$" + varName + "\" = 0 ]; then\n    set -- -H " + shSingleQuote(name+": "+headers[name]) + " \"$@\"\n  fi\n")
	}
	b.WriteString("fi\n")
	b.WriteString("exec \"$CURL\" \"$@\"\n")
	return b.String()
}

func wgetShim(ua string, headers map[string]string) string {
	names := sortedHeaderNames(headers)
	uaVar := headerFlagVar("User-Agent")
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("# ARTEX generated browser identity shim for wget.\n")
	b.WriteString("WGET=/usr/bin/wget\n")
	b.WriteString("[ -x \"$WGET\" ] || WGET=/usr/local/bin/wget\n")
	b.WriteString("UA=" + shSingleQuote(ua) + "\n")
	for _, name := range names {
		b.WriteString(headerFlagVar(name) + "=0\n")
	}
	b.WriteString("skip=0\n")
	b.WriteString("for arg in \"$@\"; do\n")
	b.WriteString("  if [ \"$skip\" = 1 ]; then\n")
	b.WriteString("    skip=0\n")
	b.WriteString("    hdr=\"$arg\"\n")
	b.WriteString(headerMatchShell(headers, "    "))
	b.WriteString("    continue\n")
	b.WriteString("  fi\n")
	b.WriteString("  case \"$arg\" in\n")
	b.WriteString("    -U|--user-agent) " + uaVar + "=1; skip=1 ;;\n")
	b.WriteString("    -U*|--user-agent=*) " + uaVar + "=1 ;;\n")
	b.WriteString("    --header) skip=1 ;;\n")
	b.WriteString("    --header=*)\n")
	b.WriteString("      hdr=\"${arg#--header=}\"\n")
	b.WriteString(headerMatchShell(headers, "      "))
	b.WriteString("      ;;\n")
	b.WriteString("  esac\n")
	b.WriteString("done\n")
	b.WriteString("if [ \"$" + uaVar + "\" = 0 ]; then\n")
	b.WriteString("  set -- --user-agent=\"$UA\" \"$@\"\n")
	for _, name := range names {
		if strings.EqualFold(name, "User-Agent") {
			continue
		}
		varName := headerFlagVar(name)
		b.WriteString("  if [ \"$" + varName + "\" = 0 ]; then\n    set -- --header=" + shSingleQuote(name+": "+headers[name]) + " \"$@\"\n  fi\n")
	}
	b.WriteString("fi\n")
	b.WriteString("exec \"$WGET\" \"$@\"\n")
	return b.String()
}

func nodePreload(headers map[string]string) string {
	raw, _ := json.Marshal(headers)
	return `// ARTEX generated browser identity preload for Node.js.
(() => {
  const IDENTITY = ` + string(raw) + `;

  function injectOptions(options) {
    const out = Object.assign({}, options || {});
    const src = out.headers;
    if (Array.isArray(src)) return out;
    const dest = {};
    const seen = {};
    if (src && typeof src === "object") {
      if (typeof src.forEach === "function" && typeof src.get === "function") {
        src.forEach((value, key) => {
          dest[key] = value;
          seen[String(key).toLowerCase()] = true;
        });
      } else {
        for (const key of Object.keys(src)) {
          dest[key] = src[key];
          seen[String(key).toLowerCase()] = true;
        }
      }
    }
    for (const key of Object.keys(IDENTITY)) {
      if (!seen[key.toLowerCase()]) dest[key] = IDENTITY[key];
    }
    out.headers = dest;
    return out;
  }

  function patchModule(mod) {
    if (!mod || typeof mod.request !== "function" || mod.__artexIdentityPatched) return;
    const origRequest = mod.request;
    mod.request = function (first, second, third) {
      if (typeof first === "string" || first instanceof URL) {
        let options = {};
        let callback = third;
        if (typeof second === "function") callback = second;
        else if (second && typeof second === "object") options = second;
        return origRequest.call(this, first, injectOptions(options), callback);
      }
      if (first && typeof first === "object") {
        return origRequest.call(this, injectOptions(first), second);
      }
      return origRequest.apply(this, arguments);
    };
    mod.get = function () {
      const req = mod.request.apply(mod, arguments);
      req.end();
      return req;
    };
    mod.__artexIdentityPatched = true;
  }

  try {
    patchModule(require("http"));
    patchModule(require("https"));
  } catch (e) {}

  try {
    if (typeof globalThis.Headers === "function" && typeof globalThis.fetch === "function") {
      const origFetch = globalThis.fetch;
      globalThis.fetch = function (input, init) {
        const next = Object.assign({}, init || {});
        let headers;
        try {
          headers = new globalThis.Headers(next.headers || (input && input.headers) || undefined);
        } catch (e) {
          headers = new globalThis.Headers();
        }
        for (const key of Object.keys(IDENTITY)) {
          if (!headers.has(key)) headers.set(key, IDENTITY[key]);
        }
        next.headers = headers;
        return origFetch.call(this, input, next);
      };
    }
  } catch (e) {}
})();
`
}

func pythonSiteCustomize(headers map[string]string) string {
	raw, _ := json.Marshal(headers)
	quoted, _ := json.Marshal(string(raw))
	return `# ARTEX generated browser identity sitecustomize.
import json as _json

_HEADERS = _json.loads(` + string(quoted) + `)
_HEADERS.setdefault("Accept", "*/*")


def _apply_identity(headers):
    if headers is None:
        merged = {}
    else:
        try:
            merged = dict(headers)
        except Exception:
            try:
                merged = dict(headers.items())
            except Exception:
                return headers
    lowered = {str(k).lower() for k in merged}
    for key, value in _HEADERS.items():
        if key.lower() not in lowered:
            merged[key] = value
    return merged


try:
    import urllib.request as _urllib_request

    _orig_request_init = _urllib_request.Request.__init__

    def _request_init(self, url, data=None, headers=None, origin_req_host=None, unverifiable=False, method=None):
        _orig_request_init(self, url, data, _apply_identity(headers), origin_req_host, unverifiable, method)

    _urllib_request.Request.__init__ = _request_init
except Exception:
    pass

try:
    import http.client as _http_client

    _orig_http_request = _http_client.HTTPConnection.request

    def _http_request(self, method, url, body=None, headers=None, *, encode_chunked=False):
        return _orig_http_request(self, method, url, body, _apply_identity(headers), encode_chunked=encode_chunked)

    _http_client.HTTPConnection.request = _http_request
except Exception:
    pass

try:
    import requests as _requests

    _orig_session_request = _requests.sessions.Session.request

    def _session_request(self, method, url, *args, **kwargs):
        if len(args) >= 3:
            args = list(args)
            args[2] = _apply_identity(args[2])
            args = tuple(args)
        else:
            kwargs["headers"] = _apply_identity(kwargs.get("headers"))
        return _orig_session_request(self, method, url, *args, **kwargs)

    _requests.sessions.Session.request = _session_request

    _orig_prepare_request = _requests.sessions.Session.prepare_request

    def _prepare_request(self, request):
        try:
            request.headers = _requests.structures.CaseInsensitiveDict(_apply_identity(request.headers))
        except Exception:
            pass
        return _orig_prepare_request(self, request)

    _requests.sessions.Session.prepare_request = _prepare_request
except Exception:
    pass

try:
    import httpx as _httpx

    _orig_client_request = _httpx.Client.request

    def _client_request(self, method, url, *args, **kwargs):
        kwargs["headers"] = _apply_identity(kwargs.get("headers"))
        return _orig_client_request(self, method, url, *args, **kwargs)

    _httpx.Client.request = _client_request
    if hasattr(_httpx, "AsyncClient"):
        _orig_async_request = _httpx.AsyncClient.request

        async def _async_request(self, method, url, *args, **kwargs):
            kwargs["headers"] = _apply_identity(kwargs.get("headers"))
            return await _orig_async_request(self, method, url, *args, **kwargs)

        _httpx.AsyncClient.request = _async_request
except Exception:
    pass
`
}

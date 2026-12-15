package toolguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckCommandIdentityBlocksProxyBypass(t *testing.T) {
	blocked := []string{
		"unset HTTP_PROXY; curl http://target/",
		"unset -v https_proxy && curl http://target/",
		"export -n HTTPS_PROXY; curl -s http://target/",
		"env -u HTTP_PROXY curl http://target/",
		"env --unset=https_proxy curl http://target/",
		"env --unset ALL_PROXY curl http://target/",
		"env -i curl http://target/",
		"curl --noproxy '*' http://target/",
		"curl --noproxy=http://target/ http://target/",
		"NO_PROXY=* curl http://target/",
		"no_proxy=target.com curl http://target/",
		"HTTP_PROXY= curl http://target/",
		"HTTPS_PROXY='' curl http://target/",
		`python3 -c "import os; os.environ.pop('HTTP_PROXY')"`,
		`python3 -c "del os.environ['HTTPS_PROXY']"`,
		`python3 -c "import os; os.unsetenv('ALL_PROXY')"`,
		`Remove-Item Env:HTTP_PROXY`,
	}
	for _, command := range blocked {
		if err := CheckCommandIdentity(command); err == nil {
			t.Errorf("expected block for %q", command)
		}
	}

	allowed := []string{
		"",
		"curl http://target/",
		"curl -H 'User-Agent: Test/1.0' http://target/",
		"grep -r 'unset HTTP_PROXY' /workspace/notes.txt",
		"echo $HTTP_PROXY",
		"export FOO=bar; curl http://target/",
		`python3 -c "import requests; print(requests.get('http://target/').status_code)"`,
	}
	for _, command := range allowed {
		if err := CheckCommandIdentity(command); err != nil {
			t.Errorf("unexpected block for %q: %v", command, err)
		}
	}
}

func TestSandboxIdentityEnvWritesBrowserAssets(t *testing.T) {
	root := t.TempDir()
	env, err := SandboxIdentityEnv(root)
	if err != nil {
		t.Fatalf("SandboxIdentityEnv: %v", err)
	}
	values := map[string]string{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("malformed env entry %q", kv)
		}
		values[k] = v
	}
	if values["ARTEX_BROWSER_UA"] == "" {
		t.Fatalf("missing ARTEX_BROWSER_UA in %v", env)
	}
	if !strings.HasPrefix(values["PATH"], sandboxIdentityDir+"/bin:") {
		t.Errorf("PATH = %q, want shim bin first", values["PATH"])
	}
	if values["PYTHONPATH"] != sandboxIdentityDir+"/py" {
		t.Errorf("PYTHONPATH = %q", values["PYTHONPATH"])
	}
	if values["CURL_HOME"] != sandboxIdentityDir+"/curl" || values["WGETRC"] != sandboxIdentityDir+"/wgetrc" {
		t.Errorf("tool identity env = %v", values)
	}
	if values["NODE_OPTIONS"] != "--require "+sandboxIdentityDir+"/node/preload.cjs" {
		t.Errorf("NODE_OPTIONS = %q", values["NODE_OPTIONS"])
	}

	dir := filepath.Join(root, identityAssetDirName)
	read := func(rel string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(data)
	}
	curl := read(filepath.Join("bin", "curl"))
	if !strings.Contains(curl, "/usr/bin/curl") || !strings.Contains(curl, "set -- -A \"$UA\"") {
		t.Errorf("curl shim missing executable or UA injection:\n%s", curl)
	}
	for _, want := range []string{"Accept-Language", "Sec-Ch-Ua", "Sec-Ch-Ua-Mobile", "Sec-Ch-Ua-Platform", "--header=*"} {
		if !strings.Contains(curl, want) {
			t.Errorf("curl shim missing %q:\n%s", want, curl)
		}
	}
	wget := read(filepath.Join("bin", "wget"))
	for _, want := range []string{"/usr/bin/wget", "--user-agent=\"$UA\"", "--header=", "Accept-Language"} {
		if !strings.Contains(wget, want) {
			t.Errorf("wget shim missing %q:\n%s", want, wget)
		}
	}
	initScript := read(identityBrowserScriptName)
	if !strings.Contains(initScript, "Navigator.prototype") || !strings.Contains(initScript, "webdriver") {
		t.Errorf("browser init script does not mask webdriver:\n%s", initScript)
	}
	site := read(filepath.Join("py", "sitecustomize.py"))
	for _, want := range []string{"urllib.request", "HTTPConnection.request", "Session.request", "prepare_request", "httpx"} {
		if !strings.Contains(site, want) {
			t.Errorf("sitecustomize missing %q", want)
		}
	}
	preload := read(filepath.Join("node", "preload.cjs"))
	for _, want := range []string{`require("http")`, `require("https")`, "globalThis.fetch", "User-Agent"} {
		if !strings.Contains(preload, want) {
			t.Errorf("node preload missing %q", want)
		}
	}
}

func TestMergeIdentityEnvPreservesExistingPaths(t *testing.T) {
	merged := MergeIdentityEnv(
		[]string{"PYTHONPATH=/custom/py", "PATH=/custom/bin"},
		[]string{"PATH=/shim/bin:/usr/bin", "PYTHONPATH=/shim/py", "WGETRC=/shim/wgetrc"},
		":",
	)
	got := map[string]string{}
	for _, kv := range merged {
		k, v, ok := strings.Cut(kv, "=")
		if ok {
			got[k] = v
		}
	}
	if got["PATH"] != "/shim/bin:/usr/bin:/custom/bin" {
		t.Errorf("PATH = %q", got["PATH"])
	}
	if got["PYTHONPATH"] != "/shim/py:/custom/py" {
		t.Errorf("PYTHONPATH = %q", got["PYTHONPATH"])
	}
	if got["WGETRC"] != "/shim/wgetrc" {
		t.Errorf("WGETRC = %q", got["WGETRC"])
	}
}

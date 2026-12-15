package intercept

import (
	"encoding/json"
	"testing"
)

func TestUnwrapDeferredCall(t *testing.T) {
	if name, in := UnwrapDeferredCall("Edit", json.RawMessage(`{"file_path":"/a"}`)); name != "Edit" || string(in) != `{"file_path":"/a"}` {
		t.Fatalf("non-deferred call changed: %s %s", name, in)
	}
	name, in := UnwrapDeferredCall("ExecuteExtraTool", json.RawMessage(`{"tool_name":"WebFetch","params":{"url":"https://x"}}`))
	if name != "WebFetch" || string(in) != `{"url":"https://x"}` {
		t.Fatalf("unwrap failed: %s %s", name, in)
	}
	name, in = UnwrapDeferredCall("ExecuteExtraTool", json.RawMessage(`{"tool_name":"LS"}`))
	if name != "LS" || string(in) != `{}` {
		t.Fatalf("empty params should become {}: %s %s", name, in)
	}
	if name, _ := UnwrapDeferredCall("ExecuteExtraTool", json.RawMessage(`not json`)); name != "ExecuteExtraTool" {
		t.Fatalf("malformed input should stay outer: %s", name)
	}
	if name, _ := UnwrapDeferredCall("ExecuteExtraTool", json.RawMessage(`{}`)); name != "ExecuteExtraTool" {
		t.Fatalf("missing tool_name should stay outer: %s", name)
	}
}

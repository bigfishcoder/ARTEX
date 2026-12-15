package intercept

import (
	"encoding/json"

	actool "github.com/Autumn-27/norma/tool"
)

// UnwrapDeferredCall resolves a deferred-tool invocation (ExecuteExtraTool)
// into the real tool name and its params, so hooks, intercept rules, audits
// and activity records key on the tool that actually runs instead of the
// wrapper. Non-deferred calls pass through unchanged, and a malformed
// envelope is left as-is.
func UnwrapDeferredCall(name string, input json.RawMessage) (string, json.RawMessage) {
	if name != actool.ExecuteExtraToolName {
		return name, input
	}
	var env struct {
		ToolName string          `json:"tool_name"`
		Params   json.RawMessage `json:"params"`
	}
	if json.Unmarshal(input, &env) != nil || env.ToolName == "" {
		return name, input
	}
	if len(env.Params) == 0 {
		env.Params = json.RawMessage("{}")
	}
	return env.ToolName, env.Params
}

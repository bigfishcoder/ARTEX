package report

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// HostPathReplacements returns the placeholder table used for deliverable
// exports: the operator's workspace root and home directory, mapped to stable
// placeholders. Paths that are not listed stay untouched so target-side
// evidence (e.g. a /tmp path inside the target) remains readable.
func HostPathReplacements(workspaceDir string) map[string]string {
	out := map[string]string{}
	if dir := strings.TrimSpace(workspaceDir); dir != "" {
		out[filepath.Clean(dir)] = "<workspace>"
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		out[filepath.Clean(home)] = "~"
	}
	return out
}

// RedactHostPaths replaces host-local directory prefixes in deliverable text
// with their placeholders. Each root is matched in its native form, its
// alternate slash form and its JSON-escaped form, so a path survives masking
// whether it was copied into Markdown, CSV or a JSON payload. Longer roots are
// applied first, so a workspace nested under the home directory masks as
// <workspace> rather than ~.
func RedactHostPaths(text string, roots map[string]string) string {
	if text == "" || len(roots) == 0 {
		return text
	}
	type pair struct{ prefix, placeholder string }
	pairs := make([]pair, 0, len(roots)*3)
	for root, placeholder := range roots {
		root = strings.TrimRight(strings.TrimSpace(root), `\/`)
		if root == "" {
			continue
		}
		variants := []string{root, strings.ReplaceAll(root, `\`, `/`)}
		if strings.Contains(root, `\`) {
			variants = append(variants, strings.ReplaceAll(root, `\`, `\\`))
		}
		seen := map[string]bool{}
		for _, variant := range variants {
			if variant == "" || seen[variant] {
				continue
			}
			seen[variant] = true
			pairs = append(pairs, pair{variant, placeholder})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if len(pairs[i].prefix) != len(pairs[j].prefix) {
			return len(pairs[i].prefix) > len(pairs[j].prefix)
		}
		return pairs[i].prefix < pairs[j].prefix
	})
	out := text
	for _, p := range pairs {
		out = strings.ReplaceAll(out, p.prefix, p.placeholder)
	}
	return out
}

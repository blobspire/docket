// Package agentsetup connects Codex to docket on this machine, through its
// hooks and an exec-policy rule. Claude Code gets docket's plugin instead,
// and OpenCode needs nothing: docket reaches its sessions through its
// service (internal/sessions).
package agentsetup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// CodexEvents are the Codex hook events docket listens to, with each hook's
// timeout in seconds.
var CodexEvents = []struct {
	Name    string
	Timeout int
}{
	{"SessionStart", 10}, {"UserPromptSubmit", 10}, {"PermissionRequest", 10},
	{"PostToolUse", 5}, {"Stop", 10}, {"SessionEnd", 10},
}

// CodexWriters are the docket commands an agent runs that write to
// docket's spool, which Codex's sandbox (workspace-write) doesn't allow:
// docket's rule lets exactly these run outside it.
var CodexWriters = []string{"ask", "review", "task", "issue", "fyi", "propose", "progress", "add", "done", "idea", "job", "send"}

// CodexHome is Codex's folder (CODEX_HOME, or ~/.codex).
func CodexHome(home string) string {
	if d := os.Getenv("CODEX_HOME"); d != "" {
		return d
	}
	return filepath.Join(home, ".codex")
}

const rulesHeader = "# Managed by docket (`docket init --agent`; `docket uninstall` removes it).\n# Lets Codex agents file to docket and message other agents from the sandbox.\n"

// isDocketHook reports a hook command docket installed.
func isDocketHook(cmd string) bool {
	return strings.Contains(cmd, "docket") && strings.Contains(cmd, " hook ") && strings.Contains(cmd, "--agent codex")
}

// HasCodex reports Codex set up on this machine (its home folder exists).
func HasCodex(home string) bool {
	fi, err := os.Stat(CodexHome(home))
	return err == nil && fi.IsDir()
}

// InstallCodex adds docket's hooks to Codex's hooks.json (keeping any
// others, and a backup of the file as it was) and writes docket's rule. It
// does nothing where Codex isn't set up. docket is the docket binary's path.
func InstallCodex(home, docket string) (changed bool, err error) {
	if !HasCodex(home) {
		return false, nil
	}
	dir := CodexHome(home)
	path := filepath.Join(dir, "hooks.json")
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	doc := map[string]any{}
	if len(bytes.TrimSpace(old)) > 0 {
		if err := json.Unmarshal(old, &doc); err != nil {
			return false, fmt.Errorf("%s isn't valid JSON, so docket left it alone: %v", path, err)
		}
	}
	hooks, _ := doc["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	stripDocket(hooks)
	for _, e := range CodexEvents {
		groups, _ := hooks[e.Name].([]any)
		hooks[e.Name] = append(groups, map[string]any{"hooks": []any{map[string]any{
			"type":    "command",
			"command": shq(docket) + " hook " + e.Name + " --agent codex",
			"timeout": e.Timeout,
		}}})
	}
	doc["hooks"] = hooks
	b, _ := json.MarshalIndent(doc, "", "  ")
	b = append(b, '\n')
	if !bytes.Equal(b, old) {
		if len(old) > 0 {
			os.WriteFile(path+".docket-backup-"+time.Now().Format("20060102-150405"), old, 0o600)
		}
		if err := writeFile(path, b); err != nil {
			return false, err
		}
		changed = true
	}
	var r strings.Builder
	r.WriteString(rulesHeader)
	for _, c := range CodexWriters {
		fmt.Fprintf(&r, "prefix_rule(pattern=[\"docket\", %q], decision=\"allow\")\n", c)
	}
	rules := filepath.Join(dir, "rules", "docket.rules")
	if cur, _ := os.ReadFile(rules); string(cur) != r.String() {
		if err := os.MkdirAll(filepath.Dir(rules), 0o700); err != nil {
			return changed, err
		}
		if err := writeFile(rules, []byte(r.String())); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// UninstallCodex takes docket's hooks and rule out of Codex's setup.
func UninstallCodex(home string) (changed bool, err error) {
	dir := CodexHome(home)
	path := filepath.Join(dir, "hooks.json")
	if old, err := os.ReadFile(path); err == nil {
		doc := map[string]any{}
		if json.Unmarshal(old, &doc) == nil {
			if hooks, _ := doc["hooks"].(map[string]any); hooks != nil && stripDocket(hooks) {
				changed = true
				if len(hooks) == 0 && len(doc) == 1 {
					os.Remove(path) // nothing but docket's was there
				} else {
					b, _ := json.MarshalIndent(doc, "", "  ")
					if err := writeFile(path, append(b, '\n')); err != nil {
						return false, err
					}
				}
			}
		}
	}
	if os.Remove(filepath.Join(dir, "rules", "docket.rules")) == nil {
		changed = true
	}
	return changed, nil
}

// stripDocket removes docket's hooks, and the groups and events left empty.
func stripDocket(hooks map[string]any) (changed bool) {
	for ev, v := range hooks {
		groups, _ := v.([]any)
		var keep []any
		for _, g := range groups {
			gm, _ := g.(map[string]any)
			hs, _ := gm["hooks"].([]any)
			var left []any
			for _, h := range hs {
				hm, _ := h.(map[string]any)
				if c, _ := hm["command"].(string); isDocketHook(c) {
					changed = true
					continue
				}
				left = append(left, h)
			}
			if len(left) == 0 && len(hs) > 0 {
				continue
			}
			if gm != nil && len(hs) > 0 {
				gm["hooks"] = left
			}
			keep = append(keep, g)
		}
		if len(keep) == 0 {
			delete(hooks, ev)
		} else {
			hooks[ev] = keep
		}
	}
	return changed
}

func writeFile(path string, b []byte) error {
	tmp := path + ".docket-tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

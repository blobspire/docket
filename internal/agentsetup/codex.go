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
	"regexp"
	"strconv"
	"strings"
	"time"
)

// CodexEvents are the Codex hook events docket listens to, with each hook's
// timeout in seconds.
var CodexEvents = []struct {
	Name    string
	Timeout int
	Context bool // hands answers over as additionalContext
}{
	{"SessionStart", 10, true}, {"UserPromptSubmit", 10, true}, {"PermissionRequest", 10, false},
	{"PostToolUse", 5, true}, {"Stop", 10, false}, {"SessionEnd", 3, false}, // Codex gives SessionEnd 3s at most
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
	path := hooksPath(dir)
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	doc, hooks, err := parseHooks(path, old)
	if err != nil {
		return false, err
	}
	stripDocket(hooks)
	for _, e := range CodexEvents {
		groups, _ := hooks[e.Name].([]any)
		h := map[string]any{
			"type":    "command",
			"command": shq(docket) + " hook " + e.Name + " --agent codex",
			"timeout": e.Timeout,
		}
		if e.Context {
			// Codex puts context over 2,500 tokens in a file and shows a
			// preview: a long message would arrive cut.
			h["additionalContextLimit"] = 20000
		}
		hooks[e.Name] = append(groups, map[string]any{"hooks": []any{h}})
	}
	doc["hooks"] = hooks
	b := marshal(doc)
	if !bytes.Equal(b, old) {
		if len(old) > 0 {
			os.WriteFile(path+".docket-backup-"+time.Now().Format("20060102-150405"), old, 0o600)
		}
		if err := writeFile(path, b); err != nil {
			return false, err
		}
		changed = true
	}
	rules := filepath.Join(dir, "rules", "docket.rules")
	pin := hostExecutable(docket)
	if pin == "" {
		// Codex drops every rule file (the user's own too) for one that
		// names a program by another name or a relative path; and without the
		// pin any program called docket would match. No rule, then: Codex
		// asks before running docket's commands outside its sandbox.
		if os.Remove(rules) == nil {
			changed = true
		}
		return changed, fmt.Errorf("docket isn't installed as an absolute path ending in /docket (%q), so Codex gets no rule to run docket's commands outside its sandbox: it will ask each time", docket)
	}
	var r strings.Builder
	r.WriteString(rulesHeader)
	for _, c := range CodexWriters {
		fmt.Fprintf(&r, "prefix_rule(pattern=[\"docket\", %q], decision=\"allow\")\n", c)
	}
	// Only docket itself, where Codex resolves the command to a path (a
	// path, or ./docket): without this any program named docket (one the
	// agent wrote in its workspace) would match. A bare "docket" Codex
	// matches by name, whatever PATH finds: see SECURITY.md.
	r.WriteString(pin)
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

// hostExecutable pins the name docket to the binary at path and where its
// links lead: those that Codex accepts, absolute and named docket. "" if
// none is.
func hostExecutable(path string) string {
	cands := []string{path}
	if r, err := filepath.EvalSymlinks(path); err == nil && r != path {
		cands = append(cands, r)
	}
	var q []string
	for _, p := range cands {
		if filepath.IsAbs(p) && filepath.Base(p) == "docket" {
			q = append(q, strconv.Quote(p))
		}
	}
	if len(q) == 0 {
		return ""
	}
	return "host_executable(name=\"docket\", paths=[" + strings.Join(q, ", ") + "])\n"
}

// UninstallCodex takes docket's hooks and rule out of Codex's setup.
func UninstallCodex(home string) (changed bool, err error) {
	dir := CodexHome(home)
	path := hooksPath(dir)
	if old, err := os.ReadFile(path); err == nil {
		if doc, hooks, err := parseHooks(path, old); err == nil && stripDocket(hooks) {
			changed = true
			if len(hooks) == 0 && len(doc) == 1 {
				os.Remove(path) // nothing but docket's was there
			} else if err := writeFile(path, marshal(doc)); err != nil {
				return false, err
			}
		}
	}
	if os.Remove(filepath.Join(dir, "rules", "docket.rules")) == nil {
		changed = true
	}
	return changed, nil
}

// stripDocket removes docket's hooks, and the groups and events that only
// held docket's.
func stripDocket(hooks map[string]any) (changed bool) {
	for ev, v := range hooks {
		groups, ok := v.([]any)
		if !ok {
			continue
		}
		var keep []any
		removed := false
		for _, g := range groups {
			gm, _ := g.(map[string]any)
			hs, _ := gm["hooks"].([]any)
			var left []any
			for _, h := range hs {
				hm, _ := h.(map[string]any)
				if c, _ := hm["command"].(string); isDocketHook(c) {
					changed, removed = true, true
					continue
				}
				left = append(left, h)
			}
			if len(left) < len(hs) {
				if len(left) == 0 {
					continue // only docket's
				}
				gm["hooks"] = left
			}
			keep = append(keep, g)
		}
		switch {
		case !removed:
		case len(keep) == 0:
			delete(hooks, ev)
		default:
			hooks[ev] = keep
		}
	}
	return changed
}

// docketHook is the command docket writes: the quoted path of a binary named
// docket, then hook <Event> --agent codex.
var docketHook = regexp.MustCompile(`^'(?:[^']|'\\'')*/docket' hook [A-Za-z]+ --agent codex$`)

func isDocketHook(cmd string) bool { return docketHook.MatchString(cmd) }

// hooksPath is Codex's hooks.json, or the file it links to (a dotfiles
// repository's, say), which is where docket's hooks belong.
func hooksPath(dir string) string {
	p := filepath.Join(dir, "hooks.json")
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// parseHooks reads hooks.json: an object, perhaps with a "hooks" object.
// Anything else is left alone.
func parseHooks(path string, b []byte) (doc, hooks map[string]any, err error) {
	if len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, &doc); err != nil {
			return nil, nil, fmt.Errorf("%s isn't valid JSON, so docket left it alone: %v", path, err)
		}
	}
	if doc == nil {
		doc = map[string]any{}
	}
	switch h := doc["hooks"].(type) {
	case nil:
		hooks = map[string]any{}
	case map[string]any:
		hooks = h
	default:
		return nil, nil, fmt.Errorf("%s has \"hooks\" that isn't an object, so docket left it alone", path)
	}
	return doc, hooks, nil
}

// marshal writes JSON as people write it (no \u0026 for &).
func marshal(v any) []byte {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	e.Encode(v)
	return b.Bytes()
}

// writeFile replaces path atomically, keeping its permissions.
func writeFile(path string, b []byte) error {
	mode := os.FileMode(0o600)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp := path + ".docket-tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	os.Chmod(tmp, mode) // past the umask
	return os.Rename(tmp, path)
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

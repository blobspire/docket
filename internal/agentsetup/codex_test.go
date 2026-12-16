package agentsetup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestInstallCodexKeepsOtherHooksAndUninstalls(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".codex")
	t.Setenv("CODEX_HOME", dir)
	if ch, err := InstallCodex(home, "/x/docket"); ch || err != nil {
		t.Fatalf("no Codex here: changed %v, %v", ch, err)
	}
	os.MkdirAll(dir, 0o700)
	mine := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"my-notifier"}]}]},"other":1}`
	os.WriteFile(filepath.Join(dir, "hooks.json"), []byte(mine), 0o600)
	for i := 0; i < 2; i++ {
		ch, err := InstallCodex(home, "/x/docket")
		if err != nil || ch != (i == 0) {
			t.Fatalf("install %d: changed %v, %v", i, ch, err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "hooks.json"))
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "my-notifier") || strings.Count(string(b), "hook Stop --agent codex") != 1 || doc["other"] == nil {
		t.Fatalf("hooks.json:\n%s", b)
	}
	for _, e := range CodexEvents {
		if !strings.Contains(string(b), "'/x/docket' hook "+e.Name+" --agent codex") {
			t.Fatalf("no %s hook:\n%s", e.Name, b)
		}
	}
	rules, _ := os.ReadFile(filepath.Join(dir, "rules", "docket.rules"))
	if !strings.Contains(string(rules), `prefix_rule(pattern=["docket", "send"], decision="allow")`) || strings.Contains(string(rules), `"sync"`) {
		t.Fatalf("rules:\n%s", rules)
	}
	if old, _ := filepath.Glob(filepath.Join(dir, "hooks.json.docket-backup-*")); len(old) != 1 {
		t.Fatalf("backups: %v", old)
	}
	if ch, err := UninstallCodex(home); !ch || err != nil {
		t.Fatalf("uninstall: %v %v", ch, err)
	}
	b, _ = os.ReadFile(filepath.Join(dir, "hooks.json"))
	if strings.Contains(string(b), "docket") || !strings.Contains(string(b), "my-notifier") {
		t.Fatalf("after uninstall:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "rules", "docket.rules")); err == nil {
		t.Fatal("the rule is still there")
	}
}

func TestUninstallCodexRemovesAHooksFileItMade(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".codex")
	t.Setenv("CODEX_HOME", dir)
	os.MkdirAll(dir, 0o700)
	InstallCodex(home, "/x/docket")
	UninstallCodex(home)
	if _, err := os.Stat(filepath.Join(dir, "hooks.json")); err == nil {
		t.Fatal("hooks.json left behind with nothing in it")
	}
}

func TestInstallCodexLeavesBrokenJSONAlone(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".codex")
	t.Setenv("CODEX_HOME", dir)
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "hooks.json"), []byte("{not json"), 0o600)
	if _, err := InstallCodex(home, "/x/docket"); err == nil {
		t.Fatal("no error for a broken hooks.json")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "hooks.json")); string(b) != "{not json" {
		t.Fatalf("changed: %s", b)
	}
}

func TestInstallCodexOddFiles(t *testing.T) {
	setup := func(t *testing.T, content string) (home, dir, path string) {
		home = t.TempDir()
		dir = filepath.Join(home, ".codex")
		t.Setenv("CODEX_HOME", dir)
		os.MkdirAll(dir, 0o700)
		path = filepath.Join(dir, "hooks.json")
		if content != "" {
			os.WriteFile(path, []byte(content), 0o644)
		}
		return
	}
	t.Run("null", func(t *testing.T) {
		home, _, path := setup(t, "null")
		if _, err := InstallCodex(home, "/x/docket"); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(path); !strings.Contains(string(b), "hook Stop --agent codex") {
			t.Fatalf("%s", b)
		}
	})
	t.Run("hooks not an object", func(t *testing.T) {
		home, _, path := setup(t, `{"hooks":[1,2]}`)
		if _, err := InstallCodex(home, "/x/docket"); err == nil {
			t.Fatal("no error")
		}
		if b, _ := os.ReadFile(path); string(b) != `{"hooks":[1,2]}` {
			t.Fatalf("changed: %s", b)
		}
	})
	t.Run("kept as written", func(t *testing.T) {
		mine := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"a && b > c"},{"type":"command","command":"/opt/docket-mirror/relay hook Stop --agent codex"}]}],"PreCompact":[]}}`
		home, _, path := setup(t, mine)
		InstallCodex(home, "/x/docket")
		b, _ := os.ReadFile(path)
		if !strings.Contains(string(b), `"a && b > c"`) {
			t.Fatalf("escaped:\n%s", b)
		}
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o644 {
			t.Fatalf("mode %v", fi.Mode())
		}
		UninstallCodex(home)
		b, _ = os.ReadFile(path)
		var got, want any
		json.Unmarshal(b, &got)
		json.Unmarshal([]byte(mine), &want)
		if gb, _ := json.Marshal(got); string(gb) != string(must(json.Marshal(want))) {
			t.Fatalf("after uninstall:\n%s\nwant\n%s", gb, mine)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		home, dir, path := setup(t, "")
		real := filepath.Join(home, "dotfiles-hooks.json")
		os.WriteFile(real, []byte(`{"hooks":{}}`), 0o600)
		os.Symlink(real, path)
		InstallCodex(home, "/x/docket")
		if fi, _ := os.Lstat(filepath.Join(dir, "hooks.json")); fi.Mode()&os.ModeSymlink == 0 {
			t.Fatal("the link was replaced")
		}
		if b, _ := os.ReadFile(real); !strings.Contains(string(b), "--agent codex") {
			t.Fatalf("the linked file: %s", b)
		}
	})
}

func must(b []byte, _ error) []byte { return b }

func TestCodexRuleIsPinnedToDocket(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".codex")
	t.Setenv("CODEX_HOME", dir)
	os.MkdirAll(dir, 0o700)
	InstallCodex(home, "/x/bin/docket")
	b, _ := os.ReadFile(filepath.Join(dir, "rules", "docket.rules"))
	if !strings.Contains(string(b), `host_executable(name="docket", paths=["/x/bin/docket"])`) {
		t.Fatalf("rules:\n%s", b)
	}
}

// Codex drops every rule file (the user's own too) for one naming a program
// by another name or a relative path: docket never writes such a rule.
func TestCodexRuleOnlyForADocketNamedBinary(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".codex")
	t.Setenv("CODEX_HOME", dir)
	os.MkdirAll(dir, 0o700)
	real := filepath.Join(home, "opt", "docket-dev")
	os.MkdirAll(filepath.Dir(real), 0o700)
	os.WriteFile(real, []byte("#!/bin/sh\n"), 0o755)
	bin := filepath.Join(home, "bin", "docket")
	os.MkdirAll(filepath.Dir(bin), 0o700)
	os.Symlink(real, bin)
	InstallCodex(home, bin)
	b, _ := os.ReadFile(filepath.Join(dir, "rules", "docket.rules"))
	if !strings.Contains(string(b), strconv.Quote(bin)) || strings.Contains(string(b), "docket-dev") {
		t.Fatalf("rules:\n%s", b)
	}
	for _, p := range []string{"docket", real} {
		if _, err := InstallCodex(home, p); err == nil {
			t.Errorf("%s: no error", p)
		}
		if _, err := os.Stat(filepath.Join(dir, "rules", "docket.rules")); err == nil {
			t.Errorf("%s: a rule was left", p)
		}
	}
}

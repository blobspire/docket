package agentsetup

import (
	"encoding/json"
	"os"
	"path/filepath"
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

package claudemd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallIsIdempotentAndUninstallRestores(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	orig := "# My rules\n\nAlways run tests.\n"
	os.WriteFile(filepath.Join(dir, "CLAUDE.md"), []byte(orig), 0o644)

	if changed, err := Install("Cole"); err != nil || !changed {
		t.Fatalf("install: %v %v", changed, err)
	}
	b, _ := os.ReadFile(Path())
	if !strings.HasPrefix(string(b), orig) || !strings.Contains(string(b), "how to reach Cole") || !Installed() {
		t.Fatalf("after install:\n%s", b)
	}
	if changed, _ := Install("Cole"); changed {
		t.Fatal("second install changed the file")
	}
	// A newer block text replaces the old one in place.
	if changed, _ := Install("Sam"); !changed {
		t.Fatal("refresh did not change the file")
	}
	b, _ = os.ReadFile(Path())
	if strings.Count(string(b), "BEGIN docket") != 1 || !strings.Contains(string(b), "how to reach Sam") {
		t.Fatalf("refresh:\n%s", b)
	}
	if changed, err := Uninstall(); err != nil || !changed {
		t.Fatalf("uninstall: %v %v", changed, err)
	}
	b, _ = os.ReadFile(Path())
	if string(b) != orig {
		t.Fatalf("uninstall left:\n%q\nwant\n%q", b, orig)
	}
	backups, _ := filepath.Glob(filepath.Join(dir, "CLAUDE.md.docket-backup-*"))
	if len(backups) == 0 {
		t.Fatal("no backup written")
	}
}

func TestInstallIntoMissingFile(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	if _, err := Install(""); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(Path())
	if !strings.Contains(string(b), "how to reach the user") {
		t.Fatalf("%s", b)
	}
	Uninstall()
	b, _ = os.ReadFile(Path())
	if len(b) != 0 {
		t.Fatalf("expected empty file after uninstall, got %q", b)
	}
}

// The block tells agents that the person sees only what reaches docket, and
// that docket is a message, not where the work is kept.
func TestBlockSaysDocketIsTheMessageNotTheRecord(t *testing.T) {
	for _, person := range []string{"Cole", "Sam", ""} {
		b := Block(person)
		who := person
		if who == "" {
			who = "the user"
		}
		for _, want := range []string{
			"Sessions run for days and " + who + " can't follow them 24/7: unless they're talking with you right now, what reaches them through docket is all they see.",
			"docket is for reaching " + who + ", not for keeping the work: keep results and reports in the project",
			"with `--record` saying where the full version is. You and later agents can't read docket back.",
			"Not docket items: progress updates, merged-PR reports, problems you can fix yourself or track in the repo, and questions with a sensible default (take it and say so). When you finish a major stage (a phase done, a result in, a change of direction), say so in a sentence or two with `docket progress`: it goes on the project's timeline and never asks for their attention.",
		} {
			if !strings.Contains(b, want) {
				t.Errorf("block for %q is missing %q:\n%s", person, want, b)
			}
		}
	}
}

// A CLAUDE.md kept in a dotfiles repo and linked into ~/.claude stays a link.
func TestInstallKeepsALinkedFileLinked(t *testing.T) {
	dir, dots := t.TempDir(), t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	real := filepath.Join(dots, "CLAUDE.md")
	os.WriteFile(real, []byte("# Mine\n"), 0o644)
	if err := os.Symlink(real, Path()); err != nil {
		t.Skip(err)
	}
	if _, err := Install("Sam"); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(Path()); fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link became a regular file")
	}
	if b, _ := os.ReadFile(real); !strings.HasPrefix(string(b), "# Mine\n") || !strings.Contains(string(b), begin) {
		t.Fatalf("the linked file wasn't updated:\n%s", b)
	}
}

func TestCodexBlockAndCovered(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "AGENTS.md")
	if Covered(path) {
		t.Fatal("a missing file is covered")
	}
	os.WriteFile(path, []byte("# Mine\nRun the tests.\n"), 0o600)
	if ch, err := InstallAt(path, CodexBlock("Sam")); !ch || err != nil {
		t.Fatal(ch, err)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), "read ~/.docket/rules.md") || strings.Contains(string(b), "@~/") || !strings.Contains(string(b), "Run the tests.") {
		t.Fatalf("AGENTS.md:\n%s", b)
	}
	if Covered(path) {
		t.Fatal("docket's own block counts as someone else's")
	}
	if ch, _ := UninstallAt(path); !ch {
		t.Fatal("not removed")
	}
	os.WriteFile(path, []byte("copied: docket ask \"x\" --project p\n"), 0o600)
	if !Covered(path) {
		t.Fatal("instructions copied by another tool aren't seen")
	}
}

package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/agentctx"
)

func writeContext(t *testing.T, c agentctx.Context) {
	t.Helper()
	b, _ := json.Marshal(c)
	if err := agentctx.Write(b); err != nil {
		t.Fatal(err)
	}
}

func TestTitlesAndUrgencyAreChecked(t *testing.T) {
	getenv := env(t)
	long := strings.Repeat("word ", 20)
	for _, args := range [][]string{
		{long},
		{"two\nlines"},
		{"Fine title", "--urgency", "asap"},
		{"Fine title", "--expires", "2001-01-01"},
	} {
		if err := File("ask", args, &bytes.Buffer{}, getenv); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
	err := File("ask", []string{long}, &bytes.Buffer{}, getenv)
	if err == nil || !strings.Contains(err.Error(), "--why") {
		t.Errorf("the long-title error should say where details go: %v", err)
	}
}

func TestProjectResolution(t *testing.T) {
	getenv := env(t)
	// No project list yet: file anyway and say so.
	var out bytes.Buffer
	if err := File("ask", []string{"Ship it?"}, &out, getenv); err != nil || !strings.Contains(out.String(), "no project list") {
		t.Fatalf("err=%v out=%q", err, out.String())
	}
	writeContext(t, agentctx.Context{AsOf: time.Now().Unix(), Projects: []agentctx.Project{{Name: "clok", Description: "Timekeeping"}, {Name: "vision-model", Description: "Robots"}},
		Dirs: []agentctx.Dir{{Dir: "/w/robot", Project: "vision-model"}}, Leads: map[string]string{"website": "woodside"}})
	// The lead's project applies when the folder isn't mapped.
	if err := File("ask", []string{"Ship it?"}, &bytes.Buffer{}, getenv); err != nil || last(t).Item.Project != "woodside" {
		t.Fatalf("lead project: err=%v item=%+v", err, last(t).Item)
	}
	noLead := func(k string) string {
		if k == "DOCKET_LEAD" {
			return ""
		}
		return getenv(k)
	}
	// Nothing to go on: an error that lists the projects.
	err := File("ask", []string{"Ship it?"}, &bytes.Buffer{}, noLead)
	if err == nil || !strings.Contains(err.Error(), "vision-model") || !strings.Contains(err.Error(), "--new-project") {
		t.Fatalf("err = %v", err)
	}
	// An unknown name needs a description to become a project.
	if err := File("ask", []string{"Ship it?", "--project", "Finance"}, &bytes.Buffer{}, noLead); err == nil {
		t.Fatal("accepted an unknown project without --new-project")
	}
	if err := File("ask", []string{"Ship it?", "--project", "Finance", "--new-project", "Money"}, &bytes.Buffer{}, noLead); err != nil {
		t.Fatal(err)
	}
	if it := last(t).Item; it.Project != "finance" || it.NewProject != "Money" {
		t.Fatalf("item = %+v", it)
	}
	// It's known locally right away, before the next sync.
	if err := File("ask", []string{"Another?", "--project", "finance"}, &bytes.Buffer{}, noLead); err != nil {
		t.Fatalf("the just-created project wasn't remembered: %v", err)
	}
}

func TestRepoRootIsTheMainRepoForWorktrees(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	os.MkdirAll(filepath.Join(repo, "sub"), 0o755)
	git := func(args ...string) error {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		return cmd.Run()
	}
	if err := git("init", "-q"); err != nil {
		t.Skip("git init failed")
	}
	// A worktree needs a commit; skip where git has no identity configured.
	if err := git("commit", "-q", "--allow-empty", "-m", "x"); err != nil {
		t.Skip("git can't commit here (no identity configured)")
	}
	if err := git("worktree", "add", "-q", filepath.Join(dir, "wt")); err != nil {
		t.Skip("git worktree failed")
	}
	want, _ := filepath.EvalSymlinks(repo)
	for _, d := range []string{filepath.Join(repo, "sub"), filepath.Join(dir, "wt")} {
		got, _ := filepath.EvalSymlinks(RepoRoot(d))
		if got != want {
			t.Errorf("RepoRoot(%s) = %q, want %q", d, got, want)
		}
	}
	if RepoRoot(dir) != "" {
		t.Errorf("outside a repo: %q", RepoRoot(dir))
	}
}

func TestDoneByKeyAndList(t *testing.T) {
	getenv := env(t)
	writeContext(t, agentctx.Context{AsOf: time.Now().Add(-time.Hour).Unix(), Projects: []agentctx.Project{{Name: "clok"}},
		Open: []agentctx.Item{{ID: "dk-11111111", Title: "Old one", Project: "clok", Key: "old", CreatedAt: time.Now().Add(-2 * time.Hour).Unix()}}})
	if err := File("issue", []string{"clok-live killed", "--project", "clok", "--key", "clok-live", "--urgency", "now"}, &bytes.Buffer{}, getenv); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	List([]string{"--all"}, &out, getenv)
	if !strings.Contains(out.String(), "clok-live killed") || !strings.Contains(out.String(), "Old one") {
		t.Fatalf("list = %q", out.String())
	}
	if err := Done([]string{"--key", "clok-live", "--why", "recovered"}, &bytes.Buffer{}, getenv); err != nil {
		t.Fatal(err)
	}
	if d := last(t).Done; d == nil || d.Key != "clok-live" || d.Note != "recovered" {
		t.Fatalf("done = %+v", d)
	}
	out.Reset()
	List([]string{"--all"}, &out, getenv)
	if strings.Contains(out.String(), "clok-live killed") {
		t.Fatalf("a closed item is still listed: %q", out.String())
	}
}

func TestMoreFilingChecks(t *testing.T) {
	getenv := env(t)
	// The lead's project would place a project-less filing, so only the
	// --new-project check can refuse the first case.
	writeContext(t, agentctx.Context{AsOf: time.Now().Unix(), Projects: []agentctx.Project{{Name: "woodside"}}, Leads: map[string]string{"website": "woodside"}})
	bad := [][]string{
		{"Start robots", "--new-project", "Robot arm work"},
		{"x", "--project", "woodside", "--expires", "213504d"},
		{"x", "--project", "woodside", "--expires", "307445735m"},
		{"x", "--project", "woodside", "--key", strings.Repeat("键", 100)},
		{"x", "--project", "woodside", "--key", "   "},
	}
	for _, args := range bad {
		if err := File("ask", args, &bytes.Buffer{}, getenv); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
	if err := File("ask", []string{"-Werror breaks the build: approve dropping it?", "--project", "woodside"}, &bytes.Buffer{}, getenv); err != nil {
		t.Errorf("a quoted title starting with a dash was refused: %v", err)
	}
	if err := Done([]string{"dk-12345678", "--key", "x"}, &bytes.Buffer{}, getenv); err == nil {
		t.Error("done with both an id and --key was accepted")
	}
}

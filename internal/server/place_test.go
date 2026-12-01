package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blobspire/docket/internal/store"
)

// placeEnv is a server with a laptop that's awake and holds the code of
// "site", and the (empty) repository that code came from, on the server's
// disk.
func placeEnv(t *testing.T) (e *env, got *[]started, cloneDir, repo string) {
	t.Helper()
	cloneDir = t.TempDir()
	e = newEnv(t, `person = "Cole"
[ideas]
clone_dir = "`+cloneDir+`"
[[machine]]
name = "box"
mode = "local"
[[machine]]
name = "mac"
mode = "push"
`)
	repo = filepath.Join(t.TempDir(), "site")
	gitRun(t, "init", "-q", repo)
	e.s.st.EnsureProject("site", "")
	e.s.st.LearnDir("mac", "/Users/c/site", "site", true)
	e.s.st.SetDirRemote("mac", "/Users/c/site", repo)
	e.s.st.MachineSeen("mac")
	return e, e.captureStarts(), cloneDir, repo
}

func gitRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func wantIdea(t *testing.T, e *env, id, project, want string) {
	t.Helper()
	if err := e.s.st.AddIdea(store.Idea{ID: id, Project: project, Title: "x", Body: "x", Route: "research", Status: store.IdeaQueued, Want: want}); err != nil {
		t.Fatal(err)
	}
}

func laptopStarts(t *testing.T, e *env) []string {
	t.Helper()
	pend, err := e.s.st.Starts("mac", "pending")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range pend {
		if p.Op != "stop" {
			out = append(out, p.IdeaID+" "+p.Cwd)
		}
	}
	return out
}

func TestAnIdeaThatAsksForTheLaptopOnlyRunsThere(t *testing.T) {
	e, got, cloneDir, _ := placeEnv(t)
	st := e.s.st
	wantIdea(t, e, "idea-want0001", "site", "mac")
	e.s.placeIdeas(e.ctx)
	if s := laptopStarts(t, e); len(s) != 1 || s[0] != "idea-want0001 /Users/c/site" || len(*got) != 0 {
		t.Fatalf("laptop starts %v, server starts %+v", s, *got)
	}

	// It couldn't start there: say so, rather than run it somewhere else.
	starts, _ := st.Starts("mac", "pending")
	st.StartResult(starts[0].ID, false, "tmux: not found")
	st.EditIdea("idea-want0001", func(x *store.Idea) error { x.Status = store.IdeaQueued; return nil })
	e.s.placeIdeas(e.ctx)
	i, _, _ := st.GetIdea("idea-want0001")
	if i.Status != store.IdeaFailed || !strings.Contains(i.Error, "tmux: not found") || len(*got) != 0 {
		t.Fatalf("after a failed start: %+v, server starts %+v", i, *got)
	}
	// Try again still means the laptop.
	if err := e.s.doIdeaAct(e.ctx, i, "retry"); err != nil {
		t.Fatal(err)
	}
	e.s.placeIdeas(e.ctx)
	if s := laptopStarts(t, e); len(s) != 1 || len(*got) != 0 {
		t.Fatalf("after Try again: laptop starts %v, server starts %+v", s, *got)
	}

	// Asleep: wait for it, though the server could clone the code.
	st.DB.Exec(`UPDATE machines SET last_seen_at=? WHERE name='mac'`, time.Now().Add(-time.Hour).Unix())
	wantIdea(t, e, "idea-want0002", "site", "mac")
	e.s.placeIdeas(e.ctx)
	if i, _, _ := st.GetIdea("idea-want0002"); i.Status != store.IdeaWaiting || len(*got) != 0 {
		t.Fatalf("asleep: %+v, server starts %+v", i, *got)
	}
	if made, _ := os.ReadDir(cloneDir); len(made) != 0 {
		t.Fatalf("cloned for an idea that runs on the laptop: %v", made)
	}
}

func TestAnIdeaFailsWhereItsMachineHasNoCode(t *testing.T) {
	e, got, _, _ := placeEnv(t)
	st := e.s.st
	st.EnsureProject("garden", "")
	wantIdea(t, e, "idea-none0001", "garden", "mac") // no folder anywhere
	st.EnsureProject("windward", "")
	st.LearnDir("mac", "/Users/c/windward", "windward", true) // no remote
	wantIdea(t, e, "idea-none0002", "windward", "box")
	e.s.placeIdeas(e.ctx)
	for id, machine := range map[string]string{"idea-none0001": "mac", "idea-none0002": "box"} {
		if i, _, _ := st.GetIdea(id); i.Status != store.IdeaFailed || !strings.Contains(i.Error, "has to run on "+machine) {
			t.Fatalf("%s: %+v", id, i)
		}
	}
	if s := laptopStarts(t, e); len(s) != 0 || len(*got) != 0 {
		t.Fatalf("laptop starts %v, server starts %+v", s, *got)
	}

	// A new project can start on the server, and a machine that's no longer
	// in the config doesn't hold an idea up.
	wantIdea(t, e, "idea-none0003", "garden", "box")
	wantIdea(t, e, "idea-none0004", "garden", "gone")
	e.s.placeIdeas(e.ctx)
	if len(*got) != 2 || !strings.Contains((*got)[0].prompt, "scratch folder") || !strings.Contains((*got)[1].prompt, "scratch folder") {
		t.Fatalf("server starts %+v", *got)
	}
}

func TestDocketsCloneLeavesOtherCheckoutsAlone(t *testing.T) {
	e, got, cloneDir, repo := placeEnv(t)
	// Someone's checkout of the same repository, on a branch of their own.
	theirs := filepath.Join(cloneDir, "site")
	gitRun(t, "clone", "-q", repo, theirs)
	gitRun(t, "-C", theirs, "checkout", "-q", "-b", "unfinished")
	addIdea(t, e, "idea-clone001", "site", "research")
	addIdea(t, e, "idea-clone002", "site", "research")
	e.s.placeIdeas(e.ctx)
	if len(*got) != 2 {
		t.Fatalf("starts = %+v", *got)
	}
	ours := filepath.Join(cloneDir, "site-docket")
	for _, g := range *got { // the second idea uses the same clone
		if !strings.Contains(strings.Join(g.args, " "), "--cwd "+ours+" ") {
			t.Fatalf("started in %v, not %s", g.args, ours)
		}
	}
	if b := gitRun(t, "-C", ours, "branch", "--show-current"); b == "unfinished" {
		t.Fatal("docket's clone is on someone's unfinished branch")
	}
	if b := gitRun(t, "-C", theirs, "branch", "--show-current"); b != "unfinished" {
		t.Fatalf("docket moved someone's checkout to %q", b)
	}
	if e.s.st.IsClone("box", theirs) || !e.s.st.IsClone("box", ours) {
		t.Fatal("docket took someone's checkout for its own clone")
	}
	// Still docket's clone once the other checkout is gone.
	os.RemoveAll(theirs)
	*got = nil
	addIdea(t, e, "idea-clone003", "site", "research")
	e.s.placeIdeas(e.ctx)
	if len(*got) != 1 || !strings.Contains(strings.Join((*got)[0].args, " "), "--cwd "+ours+" ") {
		t.Fatalf("starts = %+v", *got)
	}
}

func TestAFailedCloneFailsVisiblyInsteadOfUsingTheLaptop(t *testing.T) {
	e, got, cloneDir, repo := placeEnv(t)
	os.RemoveAll(filepath.Join(repo, ".git")) // there, but no longer a repository
	addIdea(t, e, "idea-cfail001", "site", "research")
	e.s.placeIdeas(e.ctx)
	if i, _, _ := e.s.st.GetIdea("idea-cfail001"); i.Status != store.IdeaFailed || !strings.Contains(i.Error, "git clone") {
		t.Fatalf("idea = %+v", i)
	}
	if s := laptopStarts(t, e); len(s) != 0 || len(*got) != 0 {
		t.Fatalf("laptop starts %v, server starts %+v", s, *got)
	}
	if left, _ := os.ReadDir(cloneDir); len(left) != 0 {
		t.Fatalf("a failed clone left %v", left)
	}
}

func TestAKilledCloneLeavesNothingBehind(t *testing.T) {
	e, _, cloneDir, _ := placeEnv(t)
	// git tidies up after a clone that fails, but not when it's killed (the
	// time limit): this one leaves half a clone.
	bin := t.TempDir()
	script := "#!/bin/sh\nfor last; do :; done\nmkdir -p \"$last/.git\"\nkill -9 $$\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	addIdea(t, e, "idea-killed01", "site", "research")
	e.s.placeIdeas(e.ctx)
	if i, _, _ := e.s.st.GetIdea("idea-killed01"); i.Status != store.IdeaFailed || !strings.Contains(i.Error, "git clone") {
		t.Fatalf("idea = %+v", i)
	}
	if left, _ := os.ReadDir(cloneDir); len(left) != 0 {
		t.Fatalf("a killed clone left %v", left)
	}
}

func TestALaptopThatCouldntStartItIsntTriedInAnotherFolder(t *testing.T) {
	e, _, _, _ := placeEnv(t)
	st := e.s.st
	st.EnsureProject("windward", "")
	st.LearnDir("mac", "/Users/c/windward", "windward", true) // no remote
	st.LearnDir("mac", "/Users/c/windward-old", "windward", true)
	addIdea(t, e, "idea-twodirs1", "windward", "research")
	e.s.placeIdeas(e.ctx)
	starts, _ := st.Starts("mac", "pending")
	if len(starts) != 1 {
		t.Fatalf("starts = %+v", starts)
	}
	st.StartResult(starts[0].ID, false, "tmux: not found")
	st.EditIdea("idea-twodirs1", func(x *store.Idea) error { x.Status = store.IdeaQueued; return nil })
	e.s.placeIdeas(e.ctx)
	if i, _, _ := st.GetIdea("idea-twodirs1"); i.Status != store.IdeaFailed || !strings.Contains(i.Error, "tmux: not found") {
		t.Fatalf("idea = %+v", i)
	}
}

func TestARemoteOnTheLaptopsDiskIsNothingToClone(t *testing.T) {
	e, got, _, _ := placeEnv(t)
	e.s.st.SetDirRemote("mac", "/Users/c/site", "/Users/c/no-such-folder-here/site.git")
	addIdea(t, e, "idea-local001", "site", "research")
	e.s.placeIdeas(e.ctx)
	if s := laptopStarts(t, e); len(s) != 1 || len(*got) != 0 {
		t.Fatalf("laptop starts %v, server starts %+v", s, *got)
	}
}

func TestTheRouterCanNameAMachine(t *testing.T) {
	e, _, _, _ := placeEnv(t)
	p := e.s.routerPrompt(store.Dictation{Text: "x"})
	for _, w := range []string{"- box: always on\n", "- mac: a laptop", "- machine: normally leave it out"} {
		if !strings.Contains(p, w) {
			t.Fatalf("the router isn't told %q", w)
		}
	}
	if !strings.Contains(routeSchema, `"machine":{"type":"string"}`) {
		t.Fatal("the router can't answer with a machine")
	}
	for said, want := range map[string]string{" Mac ": "mac", "box": "box", "": "", "toaster": ""} {
		title := "Said:" + strings.TrimSpace(said)
		e.s.addRoutedIdea(store.Dictation{}, "site", "", title, "b", "research", "", "r", said)
		found := false
		all, _ := e.s.st.Ideas(store.IdeaQueued)
		for _, i := range all {
			if i.Title == title {
				found = true
				if i.Want != want {
					t.Fatalf("the router said %q: want %q, got %q", said, want, i.Want)
				}
			}
		}
		if !found {
			t.Fatalf("no idea for %q", said)
		}
	}
}

package server

import (
	"context"
	"net/http/httptest"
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
	ours := filepath.Join(realDir(t, cloneDir), "site-docket")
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
	if isDocketsClone(e.ctx, theirs, repo) || !isDocketsClone(e.ctx, ours, repo) {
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

// startDir is the folder a server start runs in.
func startDir(t *testing.T, g started) string {
	t.Helper()
	for n, a := range g.args {
		if a == "--cwd" {
			return g.args[n+1]
		}
	}
	t.Fatalf("no --cwd in %v", g.args)
	return ""
}

// realDir is a test folder as docket reports it.
func realDir(t *testing.T, dir string) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// wrapGit puts a script in front of git that runs sh first, then the real
// git. It returns a file that lists every git command run.
func wrapGit(t *testing.T, sh string) (log string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	bin := t.TempDir()
	log = filepath.Join(bin, "log")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\n" + sh + "\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func TestACheckoutInTheDatabaseAsACloneIsStillLeftAlone(t *testing.T) {
	e, got, cloneDir, repo := placeEnv(t)
	root := realDir(t, cloneDir)
	// docket 0.8 could take someone's checkout as its clone, and record that.
	theirs := filepath.Join(root, "site")
	gitRun(t, "clone", "-q", repo, theirs)
	gitRun(t, "-C", theirs, "checkout", "-q", "-b", "unfinished")
	if err := e.s.st.AddClone("box", theirs, "site", repo, true); err != nil {
		t.Fatal(err)
	}
	addIdea(t, e, "idea-adopt001", "site", "research")
	e.s.placeIdeas(e.ctx)
	ours := filepath.Join(root, "site-docket")
	if len(*got) != 1 || startDir(t, (*got)[0]) != ours {
		t.Fatalf("starts = %+v", *got)
	}
	// docket's clone is deleted, and someone clones to the same path.
	os.RemoveAll(ours)
	gitRun(t, "clone", "-q", repo, ours)
	addIdea(t, e, "idea-adopt002", "site", "research")
	e.s.placeIdeas(e.ctx)
	if len(*got) != 2 || startDir(t, (*got)[1]) != filepath.Join(root, "site-docket-2") {
		t.Fatalf("starts = %+v", *got)
	}
}

func TestACloneNeverTouchesAFolderThatAppearsMeanwhile(t *testing.T) {
	e, got, cloneDir, _ := placeEnv(t)
	dir := filepath.Join(cloneDir, "site")
	file := filepath.Join(dir, "unsaved.txt")
	// Someone else makes the folder after docket found its name free.
	wrapGit(t, `if [ "$1" = clone ]; then mkdir -p '`+dir+`'; echo precious > '`+file+`'; fi`)
	addIdea(t, e, "idea-race0001", "site", "research")
	e.s.placeIdeas(e.ctx)
	if b, err := os.ReadFile(file); err != nil || string(b) != "precious\n" {
		t.Fatalf("someone else's file: %q %v", b, err)
	}
	i, _, _ := e.s.st.GetIdea("idea-race0001")
	if i.Status != store.IdeaFailed || len(*got) != 0 {
		t.Fatalf("idea = %+v, starts %+v", i, *got)
	}
	if left, _ := os.ReadDir(cloneDir); len(left) != 1 {
		t.Fatalf("left behind: %v", left)
	}
	if err := e.s.doIdeaAct(e.ctx, i, "retry"); err != nil {
		t.Fatal(err)
	}
	e.s.placeIdeas(e.ctx)
	if len(*got) != 1 || filepath.Base(startDir(t, (*got)[0])) != "site-docket" {
		t.Fatalf("after Try again: %+v", *got)
	}
}

func TestRepositoriesWithTheSameNameGetTheirOwnClones(t *testing.T) {
	e, got, cloneDir, _ := placeEnv(t)
	for n, want := range []string{"paper", "paper-docket", "paper-docket-2"} {
		p := string(rune('a'+n)) + "-paper"
		repo := filepath.Join(t.TempDir(), "paper")
		gitRun(t, "init", "-q", repo)
		e.s.st.EnsureProject(p, "")
		e.s.st.LearnDir("mac", "/Users/c/"+p, p, true)
		e.s.st.SetDirRemote("mac", "/Users/c/"+p, repo)
		for _, try := range []string{"1", "2"} { // the second idea goes back to the same clone
			*got = nil
			addIdea(t, e, "idea-same00"+string(rune('a'+n))+try, p, "research")
			e.s.cfg.Ideas.MaxRunning = 100
			e.s.placeIdeas(e.ctx)
			if len(*got) != 1 || startDir(t, (*got)[0]) != filepath.Join(realDir(t, cloneDir), want) {
				t.Fatalf("%s, idea %s: %+v", p, try, *got)
			}
		}
	}
}

func TestAReusedCloneIsUpdated(t *testing.T) {
	e, _, _, _ := placeEnv(t)
	log := wrapGit(t, "")
	for _, id := range []string{"idea-pull0001", "idea-pull0002"} {
		addIdea(t, e, id, "site", "research")
		e.s.placeIdeas(e.ctx)
	}
	b, _ := os.ReadFile(log)
	if strings.Count(string(b), "clone -q") != 1 || strings.Count(string(b), " fetch -q") != 1 || strings.Count(string(b), " merge --ff-only") != 1 {
		t.Fatalf("want one clone, then one fetch and one merge:\n%s", b)
	}
}

func TestAFreshCloneReplacesAnOldMapping(t *testing.T) {
	e, got, cloneDir, _ := placeEnv(t)
	dir := filepath.Join(realDir(t, cloneDir), "site")
	e.s.st.EnsureProject("other", "")
	e.s.st.LearnDir("box", dir, "other", true) // someone's checkout, since deleted
	addIdea(t, e, "idea-stale001", "site", "research")
	e.s.placeIdeas(e.ctx)
	if len(*got) != 1 || startDir(t, (*got)[0]) != dir {
		t.Fatalf("starts = %+v", *got)
	}
	if homes, _ := e.s.st.ProjectHomes("other"); len(homes) != 0 {
		t.Fatalf("docket's clone of site still counts as the other project's folder: %+v", homes)
	}
}

func TestACloneReachedThroughALinkIsStillDocketsClone(t *testing.T) {
	e, got, cloneDir, _ := placeEnv(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(cloneDir, link); err != nil {
		t.Fatal(err)
	}
	e.s.cfg.Ideas.CloneDir = link
	addIdea(t, e, "idea-link0001", "site", "research")
	e.s.placeIdeas(e.ctx)
	e.s.st.LearnDir("box", filepath.Join(realDir(t, cloneDir), "site"), "site", true) // its session files something
	addIdea(t, e, "idea-link0002", "site", "research")
	e.s.placeIdeas(e.ctx)
	if len(*got) != 2 || !strings.Contains((*got)[1].prompt, "docket's clone") {
		t.Fatalf("starts = %+v", *got)
	}
}

func TestACloneFolderThatCantBeUsedSaysWhy(t *testing.T) {
	e, _, cloneDir, _ := placeEnv(t)
	os.RemoveAll(cloneDir)
	os.WriteFile(cloneDir, []byte("x"), 0o600)
	addIdea(t, e, "idea-root0001", "site", "research")
	e.s.placeIdeas(e.ctx)
	if i, _, _ := e.s.st.GetIdea("idea-root0001"); i.Status != store.IdeaFailed || !strings.Contains(i.Error, "not a directory") {
		t.Fatalf("idea = %+v", i)
	}
}

func TestAStalledCloneStopsAtItsLimit(t *testing.T) {
	e, _, cloneDir, _ := placeEnv(t)
	// git waits on ssh, which holds git's output open. Nothing is contacted.
	ssh := filepath.Join(t.TempDir(), "ssh")
	os.WriteFile(ssh, []byte("#!/bin/sh\nexec sleep 60\n"), 0o755)
	t.Setenv("GIT_SSH_COMMAND", ssh)
	ctx, cancel := context.WithTimeout(e.ctx, time.Second) // in place of cloneLimit
	defer cancel()
	t0 := time.Now()
	_, err := e.s.ensureClone(ctx, e.m, "site", "git@example.invalid:acme/site.git")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(t0); d > 30*time.Second {
		t.Fatalf("took %s to stop", d)
	}
	if left, _ := os.ReadDir(cloneDir); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestShuttingDownMidCloneKeepsTheIdeaQueued(t *testing.T) {
	e, got, _, _ := placeEnv(t)
	started := filepath.Join(t.TempDir(), "started")
	wrapGit(t, `if [ "$1" = clone ]; then touch '`+started+`'; exec sleep 60; fi`)
	addIdea(t, e, "idea-shut0001", "site", "research")
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(started); err == nil {
				cancel()
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	e.s.placeIdeas(ctx)
	if i, _, _ := e.s.st.GetIdea("idea-shut0001"); i.Status != store.IdeaQueued || i.Error != "" || len(*got) != 0 {
		t.Fatalf("idea = %+v, starts %+v", i, *got)
	}
}

func TestAskingForTheLaptopBeatsAnAlwaysOnFolder(t *testing.T) {
	e, got, _, _ := placeEnv(t)
	e.s.st.LearnDir("box", "/srv/site", "site", true)
	wantIdea(t, e, "idea-beats001", "site", "mac")
	addIdea(t, e, "idea-beats002", "site", "research")
	e.s.placeIdeas(e.ctx)
	if s := laptopStarts(t, e); len(s) != 1 || s[0] != "idea-beats001 /Users/c/site" {
		t.Fatalf("laptop starts %v", s)
	}
	if len(*got) != 1 || startDir(t, (*got)[0]) != "/srv/site" {
		t.Fatalf("server starts %+v", *got)
	}
}

func TestADisabledLeadDoesntPlaceIdeas(t *testing.T) {
	e, got, cloneDir, _ := placeEnv(t)
	off := false
	e.s.cfg.Leads = append(e.s.cfg.Leads, Lead{Name: "site", Project: "site", Machine: "box", Dir: "/srv/lead", Enabled: &off})
	addIdea(t, e, "idea-off00001", "site", "research")
	e.s.placeIdeas(e.ctx)
	if len(*got) != 1 || startDir(t, (*got)[0]) != filepath.Join(realDir(t, cloneDir), "site") {
		t.Fatalf("starts = %+v", *got)
	}
}

func TestRunAnywhereFreesAnIdeaTiedToOneMachine(t *testing.T) {
	e, got, _, _ := placeEnv(t)
	st := e.s.st
	st.DB.Exec(`UPDATE machines SET last_seen_at=? WHERE name='mac'`, time.Now().Add(-time.Hour).Unix())
	wantIdea(t, e, "idea-any00001", "site", "mac")         // waits for the laptop
	wantIdea(t, e, "idea-any00002", store.Unsorted, "mac") // no folder there, and none can be learned
	e.s.placeIdeas(e.ctx)
	if i, _, _ := st.GetIdea("idea-any00002"); i.Status != store.IdeaFailed || !strings.Contains(i.Error, "Run anywhere") || strings.Contains(i.Error, "--project") {
		t.Fatalf("unsorted = %+v", i)
	}
	page := func() string {
		w := httptest.NewRecorder()
		e.s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/ideas", nil))
		return w.Body.String()
	}
	body := page()
	for _, w := range []string{"Waiting for mac to wake", "Runs only on mac", `/idea/idea-any00001/anywhere`, `/idea/idea-any00002/anywhere`} {
		if !strings.Contains(body, w) {
			t.Fatalf("the Ideas page doesn't show %q", w)
		}
	}
	for _, id := range []string{"idea-any00001", "idea-any00002"} {
		i, _, _ := st.GetIdea(id)
		if err := e.s.doIdeaAct(e.ctx, i, "anywhere"); err != nil {
			t.Fatal(err)
		}
	}
	e.s.placeIdeas(e.ctx)
	if len(*got) != 2 {
		t.Fatalf("starts = %+v", *got)
	}
	if strings.Contains(page(), "/anywhere") {
		t.Fatal("Run anywhere is still offered")
	}

	// Never once a session has worked on it: that would lose its work.
	st.AddIdea(store.Idea{ID: "idea-any00003", Project: "site", Title: "x", Status: store.IdeaFailed, Want: "mac", SessionID: "s1"})
	i, _, _ := st.GetIdea("idea-any00003")
	if err := e.s.doIdeaAct(e.ctx, i, "anywhere"); err == nil || strings.Contains(page(), "/idea/idea-any00003/anywhere") {
		t.Fatal("an idea a session has worked on can be moved")
	}
}

func TestTheRoutersMachineReachesTheIdea(t *testing.T) {
	fake := fakeClaude(t, `{"is_error":false,"structured_output":{"ideas":[
	 {"project":"site","title":"On the laptop","body":"b","route":"research","machine":"mac","reason":"they said so"},
	 {"project":"site","title":"For the live session","body":"b","route":"send","session_id":"live-1","machine":"mac","reason":"r"},
	 {"project":"site","title":"Anywhere","body":"b","route":"save","reason":"r"}]}}`)
	e := newEnv(t, "person = \"Cole\"\n[chief]\nclaude = \""+fake+"\"\n[[machine]]\nname = \"box\"\nmode = \"local\"\n[[machine]]\nname = \"mac\"\nmode = \"push\"\n")
	e.captureStarts()
	e.s.st.EnsureProject("site", "")
	e.s.st.PatchSession("live-1", store.SessionPatch{Machine: store.Str("mac"), State: store.Str("busy"), HasPlugin: store.Bool(true), LastEventAt: store.Int(time.Now().Unix())})
	form(e, "/dictation", "id", "dict-machine1", "text", "do it on my laptop", "project", "site")
	e.s.routeDictations(e.ctx)
	ideas, _ := e.s.st.IdeasOf("dict-machine1")
	want := map[string]string{"On the laptop": "mac", "For the live session": "", "Anywhere": ""}
	if len(ideas) != len(want) {
		t.Fatalf("ideas = %+v", ideas)
	}
	for _, i := range ideas {
		if i.Want != want[i.Title] {
			t.Fatalf("%s: want %q, got %q", i.Title, want[i.Title], i.Want)
		}
	}
}

func TestStoppingMidUpdateLetsGitFinishAndStartsNothing(t *testing.T) {
	for _, step := range []string{"fetch -q", "merge --ff-only"} {
		t.Run(step, func(t *testing.T) {
			e, got, _, _ := placeEnv(t)
			addIdea(t, e, "idea-upd00001", "site", "research")
			e.s.placeIdeas(e.ctx)
			dir := t.TempDir()
			began, ended := filepath.Join(dir, "began"), filepath.Join(dir, "ended")
			wrapGit(t, `case "$*" in *"`+step+`"*) touch '`+began+`'; sleep 5; touch '`+ended+`';; esac`)
			ctx, cancel := context.WithCancel(e.ctx)
			defer cancel()
			go func() {
				for ctx.Err() == nil {
					if _, err := os.Stat(began); err == nil {
						cancel()
					}
					time.Sleep(20 * time.Millisecond)
				}
			}()
			*got = nil
			addIdea(t, e, "idea-upd00002", "site", "research")
			e.s.placeIdeas(ctx)
			_, err := os.Stat(ended)
			if finished := err == nil; finished != (step == "merge --ff-only") {
				t.Fatalf("%s finished: %v (only the merge may, because it writes files)", step, finished)
			}
			if i, _, _ := e.s.st.GetIdea("idea-upd00002"); i.Status != store.IdeaQueued || len(*got) != 0 {
				t.Fatalf("docket was shutting down: idea = %+v, starts %+v", i, *got)
			}
		})
	}
}

func TestACloneWorksThoughSomethingHoldsGitsOutput(t *testing.T) {
	e, got, _, _ := placeEnv(t)
	wrapGit(t, `if [ "$1" = clone ]; then sleep 20 </dev/null >/dev/null & fi`) // keeps stderr
	addIdea(t, e, "idea-held0001", "site", "research")
	e.s.placeIdeas(e.ctx)
	if i, _, _ := e.s.st.GetIdea("idea-held0001"); i.Status != store.IdeaStarting || len(*got) != 1 {
		t.Fatalf("idea = %+v, starts %+v", i, *got)
	}
}

func TestDocketKnowsItsCloneWhateverGitCallsRemotes(t *testing.T) {
	e, got, _, _ := placeEnv(t)
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(cfg, []byte("[clone]\n\tdefaultRemoteName = upstream\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	for _, id := range []string{"idea-name0001", "idea-name0002"} {
		addIdea(t, e, id, "site", "research")
		e.s.placeIdeas(e.ctx)
	}
	if len(*got) != 2 || startDir(t, (*got)[0]) != startDir(t, (*got)[1]) {
		t.Fatalf("starts = %+v", *got)
	}
}

func TestRunAnywhereWinsOverAPassThatsAlreadyRunning(t *testing.T) {
	for _, tc := range []string{"while an earlier idea clones", "while it's being placed", "while its clone fails"} {
		t.Run(tc, func(t *testing.T) {
			e, got, _, _ := placeEnv(t)
			st := e.s.st
			dir := t.TempDir()
			began, goOn := filepath.Join(dir, "began"), filepath.Join(dir, "go")
			alone := tc != "while an earlier idea clones"
			failOnce := ""
			if tc == "while its clone fails" {
				failOnce = `[ -e '` + dir + `/failed' ] || { touch '` + dir + `/failed'; exit 1; };`
			}
			wrapGit(t, `if [ "$1" = clone ]; then touch '`+began+`'; while [ ! -e '`+goOn+`' ]; do sleep 0.05; done; `+failOnce+` fi`)
			id := "idea-pass0002"
			if alone {
				wantIdea(t, e, id, "site", "box") // its own clone is what takes the time
			} else {
				st.EnsureProject("garden", "")
				st.LearnDir("mac", "/Users/c/garden", "garden", true)
				st.LearnDir("box", "/srv/garden", "garden", true)
				addIdea(t, e, "idea-pass0001", "site", "research")
				wantIdea(t, e, id, "garden", "mac")
			}
			pressed := make(chan error, 1)
			go func() {
				for n := 0; n < 500; n++ {
					if _, err := os.Stat(began); err == nil {
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				i, _, _ := st.GetIdea(id)
				err := e.s.doIdeaAct(e.ctx, i, "anywhere")
				os.WriteFile(goOn, nil, 0o600)
				pressed <- err
			}()
			e.s.placeIdeas(e.ctx)
			if err := <-pressed; err != nil {
				t.Fatal(err)
			}
			if alone {
				// What that pass worked out is dropped; the next one places it.
				if i, _, _ := st.GetIdea(id); i.Status != store.IdeaQueued || i.Want != "" || len(*got) != 0 {
					t.Fatalf("idea = %+v, starts %+v", i, *got)
				}
				e.s.placeIdeas(e.ctx)
			}
			if i, _, _ := st.GetIdea(id); i.Status != store.IdeaStarting || i.Machine != "box" {
				t.Fatalf("idea = %+v", i)
			}
			if s := laptopStarts(t, e); len(s) != 0 {
				t.Fatalf("laptop starts %v", s)
			}
		})
	}
}

func TestTheIdeasPageNamesTheMachineAnIdeaIsTiedTo(t *testing.T) {
	e, _, _, _ := placeEnv(t)
	st := e.s.st
	st.AddIdea(store.Idea{ID: "idea-gone0001", Project: "site", Title: "x", Status: store.IdeaWaiting, Want: "oldbox"})
	st.AddIdea(store.Idea{ID: "idea-done0001", Project: "site", Title: "x", Status: store.IdeaBuilt, Want: "mac"})
	w := httptest.NewRecorder()
	e.s.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/ideas", nil))
	body := w.Body.String()
	if !strings.Contains(body, "idea-gone0001") || !strings.Contains(body, "idea-done0001") {
		t.Fatal("the ideas aren't on the page")
	}
	if strings.Count(body, "Runs only on mac") != 1 {
		t.Fatal("a finished idea can be run again, and only on mac: its card has to say so")
	}
	for _, not := range []string{"oldbox", "/anywhere"} { // it's not in the config, so it doesn't count
		if strings.Contains(body, not) {
			t.Fatalf("the page says %q", not)
		}
	}
}

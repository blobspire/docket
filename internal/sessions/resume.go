package sessions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var nameOK = regexp.MustCompile(`^[A-Za-z0-9_-]{1,60}$`)
var idOK = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{7,63}$`) // never an option
var argOK = regexp.MustCompile(`^[A-Za-z0-9_./:=@,+-]{1,200}$`)
var ideaOK = regexp.MustCompile(`^(idea|help)-[a-z0-9]{8}$`)

// runOK is a tmux name docket gives a session it starts for an idea, or to
// answer a question about an item: its id and the attempt, so a fresh try
// never collides with an earlier session.
var runOK = regexp.MustCompile(`^(idea|help)-[a-z0-9]{8}(-[0-9]{1,6})?$`)

// TmuxPath, when set, is the tmux docket runs (tests point it at one that
// doesn't exist, so they never reach the machine's real tmux).
var TmuxPath string

// Tmux finds tmux even when PATH lacks it (launchd runs docket sync with
// /usr/bin:/bin:/usr/sbin:/sbin; Homebrew puts tmux elsewhere).
func Tmux() string {
	if TmuxPath != "" {
		return TmuxPath
	}
	if p, err := exec.LookPath("tmux"); err == nil {
		return p
	}
	for _, p := range []string{"/opt/homebrew/bin/tmux", "/usr/local/bin/tmux", "/usr/bin/tmux", "/home/linuxbrew/.linuxbrew/bin/tmux"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "tmux"
}

// StartOpts describes a session docket starts in tmux: Claude Code's, or a
// Codex session it resumes.
type StartOpts struct {
	Agent    string   // "" or "claude"; "codex" only to resume
	Name     string   // tmux session name (rc-compatible, so `rc <computer>` lists it)
	Cwd      string   // folder to start in
	ResumeID string   // optional: resume this conversation
	Lead     string   // optional: exported as DOCKET_LEAD so its items are attributed
	Idea     string   // optional: what it was started for, exported as DOCKET_IDEA (an idea) or DOCKET_HELP (questions about an item)
	Args     []string // extra claude flags
	Prompt   string   // first message
	Home     string
}

// Start launches a detached tmux session running Claude Code with Remote
// Control on, so the human can watch or take over from claude.ai.
func Start(o StartOpts) error {
	o.Name = cleanName(o.Name)
	if !nameOK.MatchString(o.Name) {
		return fmt.Errorf("bad session name %q", o.Name)
	}
	if o.ResumeID != "" && !idOK.MatchString(o.ResumeID) {
		return fmt.Errorf("bad session id %q", o.ResumeID)
	}
	if o.Lead != "" && !nameOK.MatchString(o.Lead) {
		return fmt.Errorf("bad lead name %q", o.Lead)
	}
	if o.Idea != "" && !ideaOK.MatchString(o.Idea) {
		return fmt.Errorf("bad idea id %q", o.Idea)
	}
	if o.Agent == "claude" {
		o.Agent = ""
	}
	if o.Agent != "" && (o.Agent != "codex" || o.ResumeID == "") {
		return fmt.Errorf("docket starts only Claude Code sessions, and resumes Codex ones (not %q)", o.Agent)
	}
	for _, a := range o.Args {
		if !argOK.MatchString(a) {
			return fmt.Errorf("unsupported claude argument %q", a)
		}
	}
	if strings.HasPrefix(o.Cwd, "~/") {
		o.Cwd = filepath.Join(o.Home, o.Cwd[2:])
	}
	if info, err := os.Stat(o.Cwd); err != nil || !info.IsDir() {
		return fmt.Errorf("folder %s doesn't exist", o.Cwd)
	}
	if strings.TrimSpace(o.Prompt) == "" {
		return errors.New("empty prompt")
	}
	if exec.Command(Tmux(), "has-session", "-t", "="+o.Name).Run() == nil {
		return fmt.Errorf("a tmux session named %s is already running", o.Name)
	}
	bin := "claude"
	if o.Agent != "" {
		bin = o.Agent
	}
	claude, err := exec.LookPath(bin)
	if err != nil {
		claude = filepath.Join(o.Home, ".local", "bin", bin)
		if _, err := os.Stat(claude); err != nil {
			return errors.New(bin + " isn't installed on this machine")
		}
	}
	// Someone is waiting for this one's answer, and a signed-out claude
	// would just sit at its sign-in screen: say so now, so docket can start
	// it somewhere else.
	if strings.HasPrefix(o.Idea, "help-") {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if l, err := CheckLogin(ctx, claude); err == nil && l.Out(time.Now()) {
			return errors.New(SignedOut)
		}
	}
	dir := filepath.Join(o.Home, ".docket", "run")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	promptFile := filepath.Join(dir, o.Name+".prompt")
	if err := os.WriteFile(promptFile, []byte(o.Prompt), 0o600); err != nil {
		return err
	}
	script := filepath.Join(dir, o.Name+".sh")
	if err := os.WriteFile(script, []byte(Script(o, claude, promptFile, filepath.Join(dir, o.Name+".exited"))), 0o700); err != nil {
		return err
	}

	out, err := exec.Command(Tmux(), "new-session", "-d", "-s", o.Name, "-x", "200", "-y", "50", "sh", script).CombinedOutput()
	if err != nil {
		return fmt.Errorf("tmux: %v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// Script is the shell script that runs a started session.
func Script(o StartOpts, claude, promptFile, exitedFile string) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n# Started by docket.\n")
	// docket may run from launchd or a bare ssh command, with a minimal
	// PATH: give the session the usual tool folders.
	b.WriteString("export PATH=\"$HOME/.local/bin:/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin:$PATH\"\n")
	fmt.Fprintf(&b, "cd %s || exit 1\n", shq(o.Cwd))
	if o.Lead != "" {
		fmt.Fprintf(&b, "export DOCKET_LEAD=%s\n", shq(o.Lead))
	}
	if o.Idea != "" {
		env := "DOCKET_IDEA"
		if strings.HasPrefix(o.Idea, "help-") {
			env = "DOCKET_HELP"
		}
		fmt.Fprintf(&b, "export %s=%s DOCKET_RUN=%s\n", env, shq(o.Idea), shq(o.Name))
	}
	fmt.Fprintf(&b, "%s", shq(claude))
	if o.Agent == "codex" {
		// No update prompt: it would stand between the session and its
		// first message.
		fmt.Fprintf(&b, " -c check_for_update_on_startup=false resume %s", shq(o.ResumeID))
		for _, a := range o.Args {
			fmt.Fprintf(&b, " %s", shq(a))
		}
		fmt.Fprintf(&b, " \"$(cat %s)\"\necho $? > %s\n", shq(promptFile), shq(exitedFile))
		return b.String()
	}
	if o.ResumeID != "" {
		fmt.Fprintf(&b, " --resume %s", shq(o.ResumeID))
	}
	fmt.Fprintf(&b, " --remote-control %s", shq(o.Name))
	for _, a := range o.Args {
		fmt.Fprintf(&b, " %s", shq(a))
	}
	fmt.Fprintf(&b, " \"$(cat %s)\"\necho $? > %s\n", shq(promptFile), shq(exitedFile))
	return b.String()
}

// Stop ends a session docket started for an idea or a question. Only
// those: a lead or the human's own session is never stopped this way.
func Stop(name string) error {
	if !runOK.MatchString(name) {
		return fmt.Errorf("docket only stops the sessions it started for ideas and questions, not %q", name)
	}
	out, err := exec.Command(Tmux(), "kill-session", "-t", "="+name).CombinedOutput()
	if err != nil && !goneRE.Match(out) {
		return fmt.Errorf("tmux: %v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// goneRE matches tmux saying a session, or all of them, isn't there. Any
// other error doesn't say that (a newer tmux can't talk to an older server,
// for one).
var goneRE = regexp.MustCompile(`can't find session|no server running on |error connecting to .*\((No such file or directory|Connection refused)\)`)

// Busy is what stopping a session only if it's idle says when it isn't.
const Busy = "busy"

// StopIdle is Stop, but it leaves a session that's in use and reports that:
// one that's working, waiting for someone or being watched, or whose
// conversation changed in the last 10 minutes. id is its Claude Code session,
// as docket knows it: it can be running another by now.
func StopIdle(name, id string) (busy bool, err error) {
	if !runOK.MatchString(name) || !idOK.MatchString(id) {
		return false, fmt.Errorf("bad session name or id: %q %q", name, id)
	}
	live, err := List()
	if err != nil {
		return false, err
	}
	dir := filepath.Dir(registryDir())
	logs, _ := filepath.Glob(filepath.Join(dir, "projects", "*", id+".jsonl"))
	for _, l := range live {
		if l.ID != id && l.Name != name && !strings.HasPrefix(l.Tmux, name+":") {
			continue
		}
		if l.Status != "" && l.Status != "idle" {
			return true, nil
		}
		if l.ID != id && idOK.MatchString(l.ID) {
			more, _ := filepath.Glob(filepath.Join(dir, "projects", "*", l.ID+".jsonl"))
			logs = append(logs, more...)
		}
	}
	for _, p := range logs {
		if info, err := os.Stat(p); err == nil && time.Since(info.ModTime()) < 10*time.Minute {
			return true, nil
		}
	}
	if out, err := exec.Command(Tmux(), "list-clients", "-t", "="+name).Output(); err == nil && len(strings.TrimSpace(string(out))) > 0 {
		return true, nil // someone's looking at it
	}
	return false, Stop(name)
}

// PermissionModes are the Claude Code permission modes docket starts a
// resumed session with. bypassPermissions isn't one: docket never turns the
// checks off.
const PermissionModes = "auto, default, acceptEdits or plan"

// PermissionModeOK reports whether m is one of PermissionModes.
func PermissionModeOK(m string) bool {
	return m == "auto" || m == "default" || m == "acceptEdits" || m == "plan"
}

// Resume restarts a finished session of agent ("" or "claude", or "codex")
// with prompt as its first message. idea is what docket started it for (its
// DOCKET_IDEA or DOCKET_HELP), and args are the claude flags it was started
// with; both are empty for a session docket didn't start. mode is the
// permission mode it must run in, whatever args says; "" leaves that to args,
// or is auto without any. A Codex session keeps its own settings.
func Resume(agent, id, cwd, name, idea, mode, prompt, home string, args []string) error {
	if !idOK.MatchString(id) {
		return fmt.Errorf("bad session id %q", id)
	}
	if agent == "codex" {
		return Start(StartOpts{Agent: agent, Name: name, Cwd: cwd, ResumeID: id, Idea: idea, Prompt: prompt, Home: home})
	}
	if mode == "" && len(args) == 0 {
		mode = "auto"
	}
	if mode != "" {
		if !PermissionModeOK(mode) {
			return fmt.Errorf("permission mode %q: use %s", mode, PermissionModes)
		}
		args = inMode(args, mode)
	}
	return Start(StartOpts{Name: name, Cwd: cwd, ResumeID: id, Idea: idea, Prompt: prompt, Home: home, Args: args})
}

// inMode is claude's flags with their permission mode replaced by mode.
func inMode(args []string, mode string) []string {
	out := []string{"--permission-mode", mode}
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--permission-mode":
			i++ // and its value
		case strings.HasPrefix(a, "--permission-mode="), strings.HasSuffix(strings.SplitN(a, "=", 2)[0], "dangerously-skip-permissions"):
		default:
			out = append(out, a)
		}
	}
	return out
}

func cleanName(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return '-'
	}, name)
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

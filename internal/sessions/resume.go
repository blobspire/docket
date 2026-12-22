package sessions

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var nameOK = regexp.MustCompile(`^[A-Za-z0-9_-]{1,60}$`)
var idOK = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{7,63}$`) // never an option
var argOK = regexp.MustCompile(`^[A-Za-z0-9_./:=@,+-]{1,200}$`)
var ideaOK = regexp.MustCompile(`^idea-[a-z0-9]{8}$`)

// runOK is a tmux name docket gives an idea's session: the idea id and the
// attempt, so a fresh try never collides with an earlier session.
var runOK = regexp.MustCompile(`^idea-[a-z0-9]{8}(-[0-9]{1,4})?$`)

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
	Idea     string   // optional: exported as DOCKET_IDEA, the idea it was started for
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
		fmt.Fprintf(&b, "export DOCKET_IDEA=%s DOCKET_RUN=%s\n", shq(o.Idea), shq(o.Name))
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

// Stop ends a session docket started for an idea. Only idea sessions: a
// lead or the human's own session is never stopped this way.
func Stop(name string) error {
	if !runOK.MatchString(name) {
		return fmt.Errorf("docket only stops the sessions it started for ideas, not %q", name)
	}
	if exec.Command(Tmux(), "has-session", "-t", "="+name).Run() != nil {
		return nil // already gone
	}
	out, err := exec.Command(Tmux(), "kill-session", "-t", "="+name).CombinedOutput()
	if err != nil {
		return fmt.Errorf("tmux: %v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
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
// with prompt as its first message, in permission mode mode ("": auto; a
// Codex session keeps its own settings). A session started for an idea keeps
// its DOCKET_IDEA.
func Resume(agent, id, cwd, name, idea, mode, prompt, home string) error {
	if !idOK.MatchString(id) {
		return fmt.Errorf("bad session id %q", id)
	}
	if agent == "codex" {
		return Start(StartOpts{Agent: agent, Name: name, Cwd: cwd, ResumeID: id, Idea: idea, Prompt: prompt, Home: home})
	}
	if mode == "" {
		mode = "auto"
	}
	if !PermissionModeOK(mode) {
		return fmt.Errorf("permission mode %q: use %s", mode, PermissionModes)
	}
	return Start(StartOpts{Name: name, Cwd: cwd, ResumeID: id, Idea: idea, Prompt: prompt, Home: home, Args: []string{"--permission-mode", mode}})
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

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// modelCall is one headless Claude Code run for email triage or drafting.
//
// Every run starts in safe mode (no CLAUDE.md, skills, plugins, hooks or
// MCP servers) with --strict-mcp-config and an explicit tool list, and
// takes its prompt on stdin. A drafting run adds --restricted with
// Read,Grep,Glob only: it can read the project's code in its working
// directory and nothing else. No run ever has a shell, the web, or mail.
type modelCall struct {
	Model      string
	Prompt     string
	Schema     string
	Tools      string // "" for none, or "Read,Grep,Glob"
	Dir        string // working directory ("" = an empty temp dir)
	Restricted bool
	Budget     float64
	Timeout    time.Duration
}

type modelResult struct {
	Out     json.RawMessage
	Session string
	Cost    float64
}

// loginError is a call that failed because Claude is signed out on this
// server. claude reports that itself, before any model runs.
type loginError struct{ msg string }

func (e *loginError) Error() string { return "claude: " + e.msg }

// freeError is any other failure that certainly cost nothing: claude says so
// (an outage, a usage limit), or it never started. Trying again soon is free.
type freeError struct{ msg string }

func (e *freeError) Error() string { return "claude: " + e.msg }

func signedOut(err error) bool {
	var l *loginError
	return errors.As(err, &l)
}

// isFree reports a failure that certainly cost nothing. When claude didn't
// say (it was killed, or timed out), it may have cost something.
func isFree(err error) bool {
	var f *freeError
	return signedOut(err) || errors.As(err, &f)
}

var (
	loginRE   = regexp.MustCompile(`(?i)^(failed to authenticate\b|not logged in\b|please run /login\b|invalid api key\b|oauth token (has |was )?(been )?(expired|revoked)\b|api error: 401\b)`)
	subtypeRE = regexp.MustCompile(`^error_[a-z_]{1,40}$`)
)

// callError is the error for a call claude says failed. Once a model has
// run (or may have: claude didn't say it cost nothing), the result can be
// its words, about an email. They never get into an error, which reaches
// alerts and the log.
func callError(result, apiStatus, subtype string, cost *float64) error {
	result = strings.TrimSpace(result)
	switch {
	case cost == nil || *cost != 0:
		if subtypeRE.MatchString(subtype) {
			return errors.New("claude: it stopped partway (" + subtype + ")")
		}
		return errors.New("claude: it stopped partway")
	case apiStatus == "401" || loginRE.MatchString(result):
		return &loginError{clipErr(result)}
	}
	return &freeError{clipErr(result)}
}

// usageRE is claude refusing one of its arguments, before anything runs.
var usageRE = regexp.MustCompile(`(?m)^error: (unknown option|option) '(--[a-z-]+)[ ']`)

// usageError says which of docket's own arguments claude refused: the one
// thing on stderr worth showing. It's put in docket's words, because the
// rest of stderr could hold a model's.
func usageError(stderr string, args []string) string {
	for _, m := range usageRE.FindAllStringSubmatch(stderr, -1) {
		if slices.Contains(args, m[2]) {
			return " (claude didn't accept " + m[2] + ")"
		}
	}
	return ""
}

// allowedTools is every tool list a model call may get. Anything else is a
// programming error, refused before claude runs.
var allowedTools = map[string]bool{"": true, "Read,Grep,Glob": true}

func (c modelCall) args() ([]string, error) {
	if !allowedTools[c.Tools] {
		return nil, fmt.Errorf("model call: tools %q not allowed", c.Tools)
	}
	if c.Tools != "" && !c.Restricted {
		return nil, errors.New("model call: a run with tools must be restricted")
	}
	args := []string{"-p", "--model", c.Model, "--safe-mode", "--strict-mcp-config", "--tools", c.Tools,
		"--output-format", "json", "--json-schema", c.Schema, "--max-budget-usd", strconv.FormatFloat(c.Budget, 'f', 2, 64)}
	if c.Restricted {
		args = append(args, "--restricted")
	}
	// No run keeps a session (a transcript would hold the mail it read):
	// every draft is written from a full prompt.
	args = append(args, "--no-session-persistence")
	return args, nil
}

func (s *Server) runModel(ctx context.Context, c modelCall) (modelResult, error) {
	args, err := c.args()
	if err != nil {
		return modelResult{}, err
	}
	if c.Timeout <= 0 {
		c.Timeout = 10 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	dir := c.Dir
	if dir == "" {
		d, err := os.MkdirTemp("", "docket-email-")
		if err != nil {
			return modelResult{}, err
		}
		defer os.RemoveAll(d)
		dir = d
	}
	cmd := exec.CommandContext(ctx, s.chiefDefaults().Claude, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "DOCKET_INTERNAL=1")
	cmd.Stdin = strings.NewReader(c.Prompt)
	cmd.WaitDelay = 10 * time.Second // don't wait on a child that keeps its output open
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	runErr := cmd.Run()
	if runErr != nil && cmd.Process == nil {
		return modelResult{}, &freeError{"it couldn't be started: " + clipErr(runErr.Error())}
	}
	if errors.Is(runErr, exec.ErrWaitDelay) {
		runErr = nil // claude itself finished fine; only a child it left was still holding its output
	}
	var res struct {
		IsError    bool            `json:"is_error"`
		Result     string          `json:"result"`
		Structured json.RawMessage `json:"structured_output"`
		Cost       *float64        `json:"total_cost_usd"`
		Subtype    string          `json:"subtype"` // error_max_budget_usd, …
		Session    string          `json:"session_id"`
		APIStatus  json.RawMessage `json:"api_error_status"` // a number, or null
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		if runErr != nil {
			return modelResult{}, fmt.Errorf("claude: %v%s", runErr, usageError(errb.String(), args))
		}
		return modelResult{}, errors.New("claude: its output wasn't the JSON it was asked for")
	}
	r := modelResult{Session: res.Session}
	if res.Cost != nil {
		r.Cost = *res.Cost
	}
	if res.IsError {
		return r, callError(res.Result, string(res.APIStatus), res.Subtype, res.Cost)
	}
	if runErr != nil {
		return r, fmt.Errorf("claude: %v", runErr)
	}
	if len(res.Structured) > 0 && string(res.Structured) != "null" {
		r.Out = res.Structured
	} else {
		r.Out = json.RawMessage(res.Result)
	}
	return r, nil
}

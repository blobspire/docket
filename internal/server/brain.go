package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/blobspire/docket/internal/ingest"
	"github.com/blobspire/docket/internal/store"
	"github.com/blobspire/docket/internal/ulid"
)

// The brain's one small model job, optional and capped: weekly, distil the
// human's corrections, decisions and "not worth my time" feedback into
// preference rules they approve; approved rules reach every agent. It never
// answers an item for the human.

// Chief is the [chief] section of the config.
type Chief struct {
	RulesModel string  `toml:"rules_model"`
	DailyCap   int     `toml:"daily_cap"`   // model calls per day
	BudgetUSD  float64 `toml:"budget_usd"`  // per call
	Claude     string  `toml:"claude"`      // path to the claude CLI on the server
	RulesEvery string  `toml:"rules_every"` // "7d"
}

func (s *Server) chiefDefaults() Chief {
	c := s.cfg.Chief
	if c.RulesModel == "" {
		c.RulesModel = "sonnet"
	}
	if c.DailyCap == 0 {
		c.DailyCap = 25
	}
	if c.BudgetUSD == 0 {
		c.BudgetUSD = 0.25
	}
	if c.Claude == "" {
		c.Claude = expand("~/.local/bin/claude")
		if _, err := os.Stat(c.Claude); err != nil {
			c.Claude = "claude"
		}
	}
	if c.RulesEvery == "" {
		c.RulesEvery = "7d"
	}
	return c
}

// ask runs one headless, tool-less model call that must return JSON matching
// schema. It never runs docket's hooks and keeps no session.
func (s *Server) ask(ctx context.Context, model, prompt, schema string) (json.RawMessage, error) {
	c := s.chiefDefaults()
	day := time.Now().Format("2006-01-02")
	callsKey := "chief:calls:" + day
	n, _ := strconv.Atoi(s.st.Get(callsKey))
	if n >= c.DailyCap {
		return nil, errors.New("daily model-call cap reached")
	}
	s.st.Set(callsKey, strconv.Itoa(n+1))
	out, cost, err := s.runClaude(ctx, c.Claude, model, prompt, schema, c.BudgetUSD, 3*time.Minute)
	costKey := "chief:cost:" + day
	prev, _ := strconv.ParseFloat(s.st.Get(costKey), 64)
	s.st.Set(costKey, strconv.FormatFloat(prev+cost, 'f', 4, 64))
	return out, err
}

// runClaude runs one headless, tool-less `claude -p` call that must return
// JSON matching schema, and reports its cost. It never runs docket's hooks
// and keeps no session.
func (s *Server) runClaude(ctx context.Context, claude, model, prompt, schema string, budget float64, timeout time.Duration) (json.RawMessage, float64, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, claude, "-p", "--model", model, "--safe-mode", "--no-session-persistence", "--tools", "",
		"--output-format", "json", "--max-budget-usd", strconv.FormatFloat(budget, 'f', 2, 64), "--json-schema", schema, prompt)
	cmd.Dir = os.TempDir()
	cmd.Env = append(os.Environ(), "DOCKET_INTERNAL=1")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, 0, fmt.Errorf("claude: %v %s", err, clipErr(errb.String()))
	}
	var res struct {
		IsError    bool            `json:"is_error"`
		Result     string          `json:"result"`
		Structured json.RawMessage `json:"structured_output"`
		Cost       float64         `json:"total_cost_usd"`
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		return nil, 0, fmt.Errorf("claude output: %w", err)
	}
	if res.IsError {
		return nil, res.Cost, errors.New("claude: " + clipErr(res.Result))
	}
	if len(res.Structured) > 0 && string(res.Structured) != "null" {
		return res.Structured, res.Cost, nil
	}
	return json.RawMessage(res.Result), res.Cost, nil
}

func clipStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ---- rules ----------------------------------------------------------------

const rulesSchema = `{"type":"object","properties":{"rules":{"type":"array","items":{"type":"object","properties":{"text":{"type":"string"},"scope":{"type":"string"},"evidence":{"type":"array","items":{"type":"string"}}},"required":["text","scope","evidence"]}}},"required":["rules"]}`

// ProposeRules distils recent corrections and decisions into proposed
// preference rules, filed as queue items for the human to approve.
func (s *Server) ProposeRules(ctx context.Context) (int, error) {
	since := time.Now().AddDate(0, 0, -14).Unix()
	ds, err := s.st.DecisionsSince(since, 200)
	if err != nil {
		return 0, err
	}
	if len(ds) < 3 {
		return 0, nil // not enough to learn from; spend nothing
	}
	var ev strings.Builder
	for _, d := range ds {
		switch d.Action {
		case "correction":
			fmt.Fprintf(&ev, "- [correction in %s] %s\n", firstNonEmptyStr(d.Context, "?"), clipStr(d.Answer, 300))
		default:
			fmt.Fprintf(&ev, "- [%s on %q] %s\n", d.Action, clipStr(d.Title, 120), clipStr(d.Answer, 200))
		}
	}
	approved, _ := s.st.Rules("approved")
	rejected, _ := s.st.Rules("rejected")
	list := func(rs []store.Rule) string {
		var b strings.Builder
		for _, r := range rs {
			fmt.Fprintf(&b, "- %s\n", r.Text)
		}
		return firstNonEmptyStr(b.String(), "(none)\n")
	}
	prompt := fmt.Sprintf(`You maintain the short list of working preferences that %[1]s's AI coding agents follow. Below are %[1]s's recent corrections of agents and decisions in their queue.

Propose at most 5 new rules, or refinements of existing ones, that would have prevented these corrections or that capture how %[1]s decides. Each rule must be supported by at least two items below; quote them as evidence. Rules are short, concrete and useful to an agent mid-task ("Prefer X over Y when Z"). Scope is "all" or a project name. Propose nothing that duplicates or contradicts the lists below; an empty list is fine.

Approved rules:
%[2]s
Rejected before (don't propose again):
%[3]s
Recent corrections and decisions:
%[4]s`, s.cfg.Person, list(approved), list(rejected), ev.String())
	raw, err := s.ask(ctx, s.chiefDefaults().RulesModel, prompt, rulesSchema)
	if err != nil {
		return 0, err
	}
	var res struct {
		Rules []struct {
			Text     string   `json:"text"`
			Scope    string   `json:"scope"`
			Evidence []string `json:"evidence"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return 0, err
	}
	n := 0
	for _, r := range res.Rules {
		text := strings.TrimSpace(r.Text)
		if text == "" || len(r.Evidence) < 2 {
			continue
		}
		key := "rule:" + strings.ToLower(text)
		if s.st.EverFiled(key) {
			continue // proposed before: approved (maybe reworded), declined or open
		}
		body := "Proposed preference rule (scope: " + firstNonEmptyStr(r.Scope, "all") + "). Approve it, edit it by answering with your wording, or decline.\n\nEvidence:\n- " + strings.Join(r.Evidence, "\n- ")
		if _, isNew, err := s.st.UpsertItem(store.Item{ID: ulid.ItemID(), Kind: "rule", Source: ingest.SrcWatchdog, Title: clipStr(text, 300), Body: body,
			Blocks: firstNonEmptyStr(r.Scope, "all"), DedupeKey: key}); err == nil && isNew {
			n++
		}
	}
	s.st.Bump()
	return n, nil
}

func (s *Server) rulesTick(ctx context.Context) {
	every, err := parseEvery(s.chiefDefaults().RulesEvery)
	if err != nil || every <= 0 {
		return
	}
	last, _ := strconv.ParseInt(s.st.Get("brain:last"), 10, 64)
	now := s.cfg.Now()
	if time.Since(time.Unix(last, 0)) < every || now.Hour() < 10 {
		return
	}
	s.st.Set("brain:last", strconv.FormatInt(now.Unix(), 10))
	if n, err := s.ProposeRules(ctx); err != nil {
		s.log.Printf("rules: %v", err)
	} else if n > 0 {
		s.log.Printf("rules: proposed %d", n)
	}
}

func parseEvery(s string) (time.Duration, error) {
	if strings.HasSuffix(s, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		return time.Duration(n) * 24 * time.Hour, err
	}
	return time.ParseDuration(s)
}

// decideRule applies the human's decision on a proposed rule.
func (s *Server) decideRule(st *store.Store, it store.Item, a Action) error {
	scope := firstNonEmptyStr(it.Blocks, "all")
	switch a.Kind {
	case "approve", "answer":
		text := it.Title
		if a.Kind == "answer" {
			text = strings.TrimSpace(a.Text)
			if text == "" {
				return errors.New("the rule text is empty")
			}
		}
		if err := s.st.SetRule(store.Rule{ID: it.ID, Text: text, Scope: scope, Status: "approved", Evidence: it.Body}); err != nil {
			return err
		}
		if err := st.SetStatus(it.ID, "done", "rule approved", "approve"); err != nil {
			return err
		}
	case "decline":
		if err := s.st.SetRule(store.Rule{ID: it.ID, Text: it.Title, Scope: scope, Status: "rejected", Evidence: it.Body}); err != nil {
			return err
		}
		if err := st.SetStatus(it.ID, "dismissed", "rule rejected", "decline"); err != nil {
			return err
		}
	default:
		return fmt.Errorf("a rule can be approved, edited (answer with your wording) or declined")
	}
	s.rulesChanged()
	return nil
}

// RetireRule stops an approved rule from being sent to agents.
func (s *Server) RetireRule(id string) error {
	rs, err := s.st.Rules("")
	if err != nil {
		return err
	}
	for _, r := range rs {
		if r.ID == id {
			r.Status = "retired"
			if err := s.st.SetRule(r); err != nil {
				return err
			}
			s.rulesChanged()
			return nil
		}
	}
	return errors.New("no such rule")
}

func (s *Server) rulesChanged() {
	v, _ := strconv.Atoi(s.st.Get("rules:version"))
	s.st.Set("rules:version", strconv.Itoa(v+1))
	s.st.Bump()
}

// rulesText is the approved rules as a bullet list: for a shared machine
// (other people use it), only those for every project or its own.
func (s *Server) rulesText(machine string) string {
	rs, _ := s.st.Rules("approved")
	var b strings.Builder
	for _, r := range rs {
		if r.Scope != "" && r.Scope != "all" && !s.mayWork(machine, r.Scope) {
			continue
		}
		if r.Scope != "" && r.Scope != "all" {
			fmt.Fprintf(&b, "- (%s) %s\n", r.Scope, r.Text)
		} else {
			fmt.Fprintf(&b, "- %s\n", r.Text)
		}
	}
	return b.String()
}

// noiseShown is how many "not worth my time" examples every agent sees.
const noiseShown = 12

// RulesMarkdown is ~/.docket/rules.md, imported by docket's CLAUDE.md block:
// the approved preferences, then the latest items the human marked "not
// worth my time" (with their notes), so every agent calibrates what to file.
func (s *Server) RulesMarkdown() string { return s.RulesMarkdownFor("") }

// RulesMarkdownFor is rules.md for one machine. A shared machine gets only
// what concerns its own projects; your other machines get its items' titles
// as plain text, never anything that could pass for docket's.
func (s *Server) RulesMarkdownFor(machine string) string {
	body := s.rulesText(machine)
	if body == "" {
		body = "(none yet)\n"
	}
	md := "# Preferences " + s.cfg.Person + " has approved\n\n" +
		"Managed by docket; " + s.cfg.Person + " approves these in the docket queue. Follow them unless a task says otherwise. A rule in parentheses applies only to that project.\n\n" + body
	ns, _ := s.st.RecentNoise(4*noiseShown, true)
	var keep []store.Noise
	for _, n := range ns {
		if len(keep) < noiseShown && s.mayWork(machine, n.Project) {
			if s.isShared(n.Machine) {
				n.Title = cleanLine(n.Title, 300)
			}
			keep = append(keep, n)
		}
	}
	ns = keep
	if len(ns) > 0 {
		md += "\n## Recently marked not worth " + s.cfg.Person + "'s time\n\n" +
			"Items agents filed in docket that " + s.cfg.Person + " said didn't need them, newest first. Don't file things like these; mention them in chat instead.\n\n"
		for _, n := range ns {
			line := "- " + n.Title
			if n.Project != "" {
				line += " (" + n.Project + ")"
			}
			if n.Kind == store.KindProgress {
				line += " [a progress entry: post progress only for major stages]"
			}
			if n.Note != "" {
				line += ": " + n.Note
			}
			md += line + "\n"
		}
	}
	return md
}

// syncRules sends changed rules to every machine the server can reach.
// Laptops get them with their next `docket sync`.
func (s *Server) syncRules(ctx context.Context) {
	v := s.st.Get("rules:version")
	if v == "" {
		return
	}
	for _, m := range s.cfg.Machines {
		if m.Mode == "push" || s.st.Get("rules:sent:"+m.Name) == v {
			continue
		}
		md := s.RulesMarkdownFor(m.Name)
		if _, err := s.remote(ctx, m, strings.NewReader(md), "rules", "put"); err != nil {
			s.log.Printf("%s: rules: %v", m.Name, err)
			continue
		}
		s.st.Set("rules:sent:"+m.Name, v)
	}
}

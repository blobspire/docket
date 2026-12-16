package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/blobspire/docket/internal/cli"
	"github.com/blobspire/docket/internal/config"
	"github.com/blobspire/docket/internal/hook"
	"github.com/blobspire/docket/internal/mailbox"
	"github.com/blobspire/docket/internal/server"
	"github.com/blobspire/docket/internal/store"
	"github.com/blobspire/docket/internal/ulid"
)

//go:embed demo/*.svg
var demoCharts embed.FS

// demoPace is how long the pretend agents take over things.
type demoPace struct{ work, research, arrival time.Duration }

// demoCmd runs a throwaway docket filled with made-up items, with pretend
// agents that take the answers. It reads and changes nothing else on this
// machine, and never starts Claude Code.
func demoCmd(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:7799", "address to serve on")
	if err := fs.Parse(args); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "docket-demo-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	// With its own home and a bare PATH, docket can't find this machine's
	// Claude Code, its sessions, or a real docket.
	for k, v := range map[string]string{"HOME": dir, "DOCKET_HOME": filepath.Join(dir, "agent"), "CLAUDE_CONFIG_DIR": filepath.Join(dir, "claude"), "PATH": "/usr/bin:/bin"} {
		os.Setenv(k, v)
	}
	post, err := openDemoPost(dir, time.Now())
	if err != nil {
		return err
	}
	defer post.Close()
	s, err := openDemo(dir, *listen, exe, post)
	if err != nil {
		return err
	}
	defer s.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go demoAgents(ctx, s, post, demoPace{work: 3 * time.Second, research: 9 * time.Second, arrival: 45 * time.Second})
	fmt.Fprintf(stdout, `A demo docket, with made-up projects, items and numbers:

  http://%s

Answer something, and a pretend agent takes it, does it and closes the item.
Press n and type an idea, and one researches it and brings you a plan.
Send a reply from Email, and it stays in the demo's own pretend mailbox.
File something yourself from another terminal:

  DOCKET_HOME=%s docket ask "Ship it?" --project storefront --options "Yes|No"

Ctrl-C ends the demo and deletes it.
`, *listen, config.Home())
	return s.Run(ctx)
}

// openDemo makes the demo's server and fills it. exe is the docket binary
// that stands in for the claude CLI (see demoModel).
func openDemo(dir, listen, exe string, post *demoPost) (*server.Server, error) {
	model := filepath.Join(dir, "model")
	script := "#!/bin/sh\nexec '" + strings.ReplaceAll(exe, "'", `'\''`) + "' demo-model \"$@\"\n"
	if err := os.WriteFile(model, []byte(script), 0o700); err != nil {
		return nil, err
	}
	cfg := fmt.Sprintf(`person = "Sam"
listen = %q
data_dir = %q
[resume]
ended = false
[chief]
claude = %q
rules_every = "0"
[[machine]]
name = "server"
mode = "local"
interval = "2s"
[[machine]]
name = "macbook"
mode = "push"
[[machine]]
name = "workstation"
mode = "push"
[[machine]]
name = "homelab"
mode = "push"
[[lead]]
name = "pathfinder"
machine = "workstation"
dir = "/home/sam/code/pathfinder"
[[lead]]
name = "greenhouse"
machine = "homelab"
dir = "/home/sam/code/greenhouse"
`, listen, filepath.Join(dir, "data"), model) + post.config()
	path := filepath.Join(dir, "docket.toml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		return nil, err
	}
	if err := config.SetMachine("server"); err != nil {
		return nil, err
	}
	c, err := server.LoadConfig(path)
	if err != nil {
		return nil, err
	}
	s, err := server.Open(c)
	if err != nil {
		return nil, err
	}
	if err := fillDemo(s, time.Now()); err != nil {
		s.Close()
		return nil, err
	}
	s.CheckEmailNow() // read and sorted as soon as it runs
	return s, nil
}

// fillDemo stores the sample data as if it had been filed over the last week.
func fillDemo(s *server.Server, now time.Time) error {
	st := s.Store()
	var errs []error
	check := func(err error) { errs = append(errs, err) }
	// Storing something stamps the time it ran; at puts it where it belongs.
	at := func(ago time.Duration) int64 { return now.Add(-ago).Unix() }
	backdate := func(id string, ago time.Duration) {
		t := at(ago)
		_, err := st.DB.Exec(`UPDATE items SET updated_at=?, last_seen_at=?, stashed_at=CASE WHEN stashed_at>0 THEN ? ELSE 0 END,
			resolved_at=CASE WHEN resolved_at>0 THEN ? ELSE resolved_at END, answered_at=CASE WHEN answered_at>0 THEN ? ELSE answered_at END WHERE id=?`, t, t, t, t, t, id)
		check(err)
		_, err = st.DB.Exec(`UPDATE decisions SET ts=? WHERE item_id=?`, t, id)
		check(err)
	}

	for _, p := range demoProjects {
		check(st.EnsureProject(p.name, p.desc))
		check(st.SetDir(p.machine, p.dir, p.name))
	}
	demoAlive(st, now)
	for _, m := range demoSessions {
		p := demoProjectNamed(m.project)
		check(st.PatchSession(m.id, store.SessionPatch{LastEventAt: store.Int(at(m.quiet)), StartedAt: store.Int(at(30 * demoHour))}))
		for day := 0; day < 7; day++ {
			n := m.share * int64(9+(day*5+len(m.name))%7) * 1000 // uneven days
			check(st.SetUsage(store.Usage{Machine: p.machine, SessionID: m.id, Day: now.AddDate(0, 0, -day).UTC().Format("2006-01-02"), Cwd: p.dir,
				Input: 3 * n, Output: 2 * n, CacheWrite: 14 * n, CacheRead: 290 * n}))
		}
	}
	for _, q := range []store.Quota{
		{Machine: "macbook", Account: "personal (Max)", Window: "five_hour", UsedPct: 62, ResetsAt: now.Add(97 * time.Minute).Unix()},
		{Machine: "macbook", Account: "personal (Max)", Window: "seven_day", UsedPct: 41, ResetsAt: now.Add(4 * demoDay).Unix()},
		{Machine: "workstation", Account: "shop (Team)", Window: "five_hour", UsedPct: 28, ResetsAt: now.Add(3 * demoHour).Unix()},
		{Machine: "workstation", Account: "shop (Team)", Window: "seven_day", UsedPct: 73, ResetsAt: now.Add(2 * demoDay).Unix()},
	} {
		q.CapturedAt = now.Unix()
		check(st.SetQuota(q))
	}

	for _, d := range demoItems {
		check(fileDemoItem(s, d, d.ago, now))
		switch {
		case d.answer != "":
			check(st.SetAnswer(d.ID, d.answer, "choose"))
			check(st.SetStatus(d.ID, "done", "", ""))
		case d.stash:
			_, err := st.Stash(d.ID)
			check(err)
		}
		if d.answer != "" || d.stash {
			backdate(d.ID, d.ago-d.ago/20) // decided soon after it was filed
		} else {
			backdate(d.ID, d.ago)
		}
	}
	for _, n := range demoNoise {
		check(fileDemoItem(s, demoItem{Item: n.item}, n.ago, now))
		check(st.SetStatusWith(n.item.ID, "dismissed", "Not worth my time", "noise", n.note))
		backdate(n.item.ID, n.ago)
	}

	for _, r := range demoRules {
		r.Status = "approved"
		check(st.SetRule(r))
	}
	first := demoProposals[0]
	_, _, err := st.UpsertItem(store.Item{ID: "dk-rule0061", Kind: "rule", Source: "watchdog", Title: first.Text, Blocks: first.Scope, DedupeKey: "rule:" + strings.ToLower(first.Text),
		Body: "Proposed preference rule (scope: " + first.Scope + "). Approve it, edit it by answering with your wording, or decline.\n\nEvidence:\n- " + strings.Join(first.Evidence, "\n- "), CreatedAt: at(5 * demoHour)})
	check(err)
	for _, c := range demoCorrections {
		check(st.AddCorrection(at(c.ago), c.text, c.context))
	}

	for i, d := range demoIdeas {
		dict := fmt.Sprintf("dict-demo%04d", i)
		check(st.AddDictation(store.Dictation{ID: dict, Source: "text", Status: store.DictRouted, Text: d.said, CreatedAt: at(d.ago), SentAt: at(d.ago)}))
		idea := d.Idea
		idea.DictationID, idea.CreatedAt, idea.StartedAt = dict, at(d.ago), at(d.ago)
		idea.Machine = demoProjectNamed(d.Project).machine
		check(st.AddIdea(idea))
		if d.proposal != "" {
			check(proposeDemo(s, idea, d.proposal, d.ago/2, now))
			backdate(idea.ItemID, d.ago/2)
		}
		_, err := st.DB.Exec(`UPDATE ideas SET updated_at=? WHERE id=?`, at(d.ago/2), d.ID)
		check(err)
	}

	check(st.JobRegister(store.Job{Scope: "workstation", Name: "pathfinder-v2-eval", Machine: "workstation", SessionID: "demo-evals", Lead: "pathfinder", Every: 600}, at(5*demoHour)))
	check(st.JobRegister(store.Job{Scope: "homelab", Name: "camera-timelapse", Machine: "homelab", SessionID: "demo-greenhouse", Lead: "greenhouse", Every: 3600}, at(9*demoDay)))
	check(st.JobRegister(store.Job{Scope: "workstation", Name: "label-searches", Machine: "workstation", SessionID: "demo-pathfinder", Lead: "pathfinder", Every: 600}, at(44*demoHour)))
	check(st.JobDone("workstation", "label-searches", "12,000 of 12,000", false, at(30*demoHour)))
	demoAlive(st, now) // the running jobs' heartbeats
	return errors.Join(errs...)
}

// fileDemoItem files an item the way a session on its project's machine would have.
func fileDemoItem(s *server.Server, d demoItem, ago time.Duration, now time.Time) error {
	it, p := d.Item, demoProjectNamed(d.Project)
	it.Source, it.Machine, it.Cwd, it.CreatedAt = "cli", p.machine, p.dir, now.Add(-ago).Unix()
	if it.SessionID == "" {
		it.SessionID = "demo-" + p.name
	}
	if it.Kind == "progress" {
		it.Status = store.StatusLogged
	}
	if _, _, err := s.Store().UpsertItem(it); err != nil {
		return err
	}
	for _, name := range d.charts {
		svg, err := demoCharts.ReadFile("demo/" + name + ".svg")
		if err != nil {
			return err
		}
		sum := sha256.Sum256(svg)
		sha := hex.EncodeToString(sum[:])
		if err := s.PutBlob(sha, bytes.NewReader(svg)); err != nil {
			return err
		}
		if err := s.Store().AddEvidence(store.Evidence{SHA256: sha, ItemID: it.ID, Name: name + ".svg", Mime: "image/svg+xml", Size: int64(len(svg))}); err != nil {
			return err
		}
		if err := s.Store().BlobFetched(sha); err != nil {
			return err
		}
	}
	return nil
}

// proposeDemo files the plan for an idea, the way `docket propose` does.
func proposeDemo(s *server.Server, i store.Idea, plan string, ago time.Duration, now time.Time) error {
	if i.ItemID == "" {
		i.ItemID = ulid.ItemID()
	}
	err := fileDemoItem(s, demoItem{Item: store.Item{ID: i.ItemID, Kind: "ask", Project: i.Project, SessionID: i.SessionID, Title: i.Title, Body: plan,
		Options: []string{server.ProposeBuild, server.ProposeSave}, Recommend: server.ProposeBuild}}, ago, now)
	if err != nil {
		return err
	}
	_, err = s.Store().EditIdea(i.ID, func(x *store.Idea) error {
		if x.Status == store.IdeaResearching {
			x.Status = store.IdeaProposed
		}
		x.ItemID = i.ItemID
		return nil
	})
	return err
}

// demoAlive keeps the pretend machines and their sessions up in docket's eyes.
func demoAlive(st *store.Store, now time.Time) {
	for _, m := range demoSessions {
		p := demoProjectNamed(m.project)
		patch := store.SessionPatch{Machine: store.Str(p.machine), Name: store.Str(m.name), State: store.Str(m.state), HasPlugin: store.Bool(true), Cwd: store.Str(p.dir), Lead: store.Str(m.lead)}
		if m.state == "busy" {
			patch.LastEventAt = store.Int(now.Unix())
		}
		st.PatchSession(m.id, patch)
	}
	for _, p := range demoProjects {
		st.MachineSeen(p.machine)
	}
	st.JobBeat("workstation", "pathfinder-v2-eval", fmt.Sprintf("3,%03d of 5,000 searches replayed", now.Unix()%1000), now.Unix())
	st.JobBeat("homelab", "camera-timelapse", "one photo an hour", now.Unix())
}

// demoAgents stands in for the agents and their machines. Answers and ideas
// reach it the way they reach a real laptop, through the sync reply, and each
// session takes its own through the same hook a real one runs.
func demoAgents(ctx context.Context, s *server.Server, post *demoPost, pace demoPace) {
	st, began, arrived := s.Store(), time.Now(), false
	ids := map[string]bool{} // sessions that can be given something
	for _, m := range demoSessions {
		ids[m.id] = true
	}
	later := func(d time.Duration, fn func()) {
		time.AfterFunc(d, func() {
			if ctx.Err() == nil {
				fn()
			}
		})
	}
	if pace.arrival > 0 {
		later(pace.arrival/3, func() { post.deliver(demoLateMail, time.Now()) })
	}
	for tick := 0; ; tick++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
		if tick%10 == 0 {
			demoAlive(st, time.Now())
		}
		if !arrived && pace.arrival > 0 && time.Since(began) > pace.arrival {
			arrived = true
			fileDemoItem(s, demoArrival, 0, time.Now())
		}
		box := mailbox.Box{Dir: config.MailboxDir()}
		for _, m := range []string{"macbook", "workstation", "homelab"} {
			reply, err := s.Receive(m, strings.NewReader(`{"_cursor":"demo"}`), nil, server.Hashes{Rules: "-", Context: "-"})
			if err != nil {
				continue
			}
			for _, d := range reply.Deliveries {
				box.Put(d)
			}
			for _, c := range reply.Starts {
				st.StartResult(c.ID, true, "")
				if c.Op != "start" {
					continue
				}
				i, ok, _ := st.GetIdea(c.Idea)
				if !ok {
					continue
				}
				sid := "demo-" + c.Name
				ids[sid] = true
				st.PatchSession(sid, store.SessionPatch{Machine: store.Str(m), Name: store.Str(i.Title), State: store.Str("busy"), HasPlugin: store.Bool(true),
					Cwd: store.Str(c.Cwd), Idea: store.Str(i.ID), StartedAt: store.Int(time.Now().Unix()), LastEventAt: store.Int(time.Now().Unix())})
				st.IdeaSessionSeen(i.ID, sid, m, c.Name)
				later(pace.research, func() {
					// Read again: it may have been dismissed or saved meanwhile.
					i, _, _ := st.GetIdea(i.ID)
					switch {
					case i.SessionID != sid:
					case i.Status == store.IdeaResearching:
						proposeDemo(s, i, demoPlan(i), 0, time.Now())
					case i.Status == store.IdeaBuilding: // from an email: its plan was already approved
						cli.Idea([]string{"done", i.ID, "--why", "Built, tested and live."}, io.Discard, func(k string) string {
							if k == "DOCKET_SESSION" {
								return sid
							}
							return ""
						})
					}
				})
			}
		}
		for sid := range ids {
			env := func(k string) string {
				if k == "DOCKET_SESSION" {
					return sid
				}
				return ""
			}
			var out bytes.Buffer
			hook.Run("PostToolUse", "claude", strings.NewReader(`{"session_id":"`+sid+`"}`), &out, io.Discard, env)
			for _, m := range demoTag.FindAllStringSubmatch(out.String(), -1) {
				text := out.String()
				later(pace.work, func() { finishDemoItem(s, m[1], text, env) })
			}
		}
	}
}

var demoTag = regexp.MustCompile(`\[docket (dk-[a-z0-9]+)`)

// finishDemoItem is a pretend agent acting on an answer: it closes the item,
// and says on the timeline what came of it.
func finishDemoItem(s *server.Server, id, answer string, env func(string) string) {
	if i, ok := s.Store().IdeaByItem(id); ok {
		op, why := "done", "Built and tested. It's behind a switch, off until you turn it on."
		if strings.Contains(answer, "Chose: "+server.ProposeSave) {
			op, why = "save", "The plan is ready whenever you are."
		} else if !strings.Contains(answer, "Chose: "+server.ProposeBuild) {
			return
		}
		cli.Idea([]string{op, i.ID, "--why", why}, io.Discard, env)
		return
	}
	after, then := "Done as you said.", ""
	project := ""
	for _, d := range append([]demoItem{demoArrival}, demoItems...) {
		if d.ID == id {
			after, then, project = d.after, d.then, d.Project
		}
	}
	cli.Done([]string{id, "--why", after}, io.Discard, env)
	if then != "" {
		fileDemoItem(s, demoItem{Item: store.Item{ID: ulid.ItemID(), Kind: "progress", Project: project, Title: then}}, 0, time.Now())
	}
}

// demoPlan is the proposal for an idea typed into the demo.
func demoPlan(i store.Idea) string {
	p := demoProjectNamed(i.Project)
	return fmt.Sprintf("> %s\n\n**It fits in well, and it's a small change.**\n\n- **Where:** %s, on %s\n- **Time:** about 2 hours, with tests\n- **Safe to try:** it goes behind a switch, off by default\n- **Left out:** anything that changes data you already have\n\n*The demo writes the same plan for every idea. A real agent reads your code first.*",
		strings.Join(strings.Fields(i.Body), " "), p.name, p.machine)
}

// demoModel answers docket's model calls during a demo, in place of the
// claude CLI: it files a dictated idea under the project whose words it uses,
// and proposes the rule in demoProposals. Email calls take their prompt
// on stdin.
func demoModel(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("no prompt")
	}
	prompt := args[len(args)-1]
	if strings.HasPrefix(prompt, "--") {
		return demoMailModel(stdin, stdout)
	}
	var answer any
	if _, rest, ok := strings.Cut(prompt, "<dictation>\n"); ok {
		said, _, _ := strings.Cut(rest, "\n</dictation>")
		project, why := demoRoute(said)
		if _, hint, ok := strings.Cut(rest, "recorded it on the \""); ok && why == "" {
			project, _, _ = strings.Cut(hint, "\"")
			why = "you were on its page"
		}
		answer = map[string]any{"ideas": []map[string]string{{"project": project, "title": demoTitle(said), "body": said, "route": "research",
			"reason": cmp.Or(why, "it didn't name a project")}}}
	} else {
		answer = map[string]any{"rules": demoProposals[1:]}
	}
	return json.NewEncoder(stdout).Encode(map[string]any{"structured_output": answer})
}

// demoRoute picks the project whose words the text uses most.
func demoRoute(said string) (project, why string) {
	project, best := "storefront", 0
	words := strings.FieldsFunc(strings.ToLower(said), func(r rune) bool { return !unicode.IsLetter(r) && r != '-' })
	for _, p := range demoProjects {
		n, hit := 0, ""
		for _, w := range words {
			for _, k := range append([]string{p.name}, p.words...) {
				if w == k || w == k+"s" || w == k+"es" {
					n, hit = n+1, w
				}
			}
		}
		if n > best {
			project, best, why = p.name, n, fmt.Sprintf("it mentions %q", hit)
		}
	}
	return project, why
}

// demoTitle is the first sentence of what was said, kept short.
func demoTitle(said string) string {
	t := strings.Join(strings.Fields(said), " ")
	if i := strings.IndexAny(t, ".!?"); i > 0 {
		t = t[:i]
	}
	if utf8.RuneCountInString(t) > 70 {
		t = string([]rune(t)[:70])
		if i := strings.LastIndex(t, " "); i > 0 {
			t = t[:i]
		}
		t += "…"
	}
	r, n := utf8.DecodeRuneInString(t)
	return string(unicode.ToUpper(r)) + t[n:]
}

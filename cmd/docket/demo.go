package main

import (
	"bytes"
	"context"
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

	"github.com/blobspire/docket/internal/cli"
	"github.com/blobspire/docket/internal/config"
	"github.com/blobspire/docket/internal/hook"
	"github.com/blobspire/docket/internal/server"
	"github.com/blobspire/docket/internal/store"
)

// demoItem is one made-up item, and what the pretend agent says when it
// closes it after an answer.
type demoItem struct {
	store.Item
	ago   time.Duration
	after string
}

const demoMin, demoHour = time.Minute, time.Hour

var demoProjects = [][2]string{
	{"storefront", "The online shop"},
	{"mobile-app", "The iOS and Android app"},
	{"search", "Product search and its ranking model"},
	{"infra", "Servers, CI and backups"},
}

// Every name, number and company here is invented.
var demoItems = []demoItem{
	{Item: store.Item{Kind: "issue", Project: "storefront", Component: "checkout", Urgency: "now", Title: "Card payments are failing: the payment key expired",
		Body: "Every card payment has failed since **14:05**. The live key expired, and only the account owner can roll it.\n\n- Roll the key in the payment provider's dashboard\n- Put it in the `PAYMENT_KEY` secret; I redeploy as soon as you say so"},
		ago: 9 * demoMin, after: "Redeployed with the new key. Payments have gone through since 14:31."},
	{Item: store.Item{Kind: "ask", Project: "storefront", Component: "checkout", Urgency: "soon", Title: "Ship the new checkout today, or wait for Monday?",
		Options: []string{"Ship to 10%", "Ship today", "Wait for Monday"}, Recommend: "Ship to 10%",
		Body: "The new checkout is ready and all 214 tests pass. One risk is left: **wallet payments** were only tested in the sandbox.\n\n| Option | Upside | Risk |\n|---|---|---|\n| **Ship to 10%** | real wallet data by tonight | two checkouts to watch for a day |\n| **Ship today** | live for the weekend sale | wallets untested on live cards |\n| **Wait for Monday** | someone on call if it breaks | misses the sale |\n\nI'd ship to 10%, then go to 100% tomorrow if errors stay under 0.5%."},
		ago: 42 * demoMin, after: "Done as you chose. I'm watching the error rate and will file the result tomorrow."},
	{Item: store.Item{Kind: "human_task", Project: "mobile-app", Component: "release", Title: "Accept the app store's new developer agreement",
		Body: "Uploads are blocked until the account holder accepts it. It takes about a minute.\n\nThe 4.2 build is signed and waiting, and I upload it once this is done."},
		ago: 3 * demoHour, after: "The 4.2 build is uploaded and in review."},
	{Item: store.Item{Kind: "review", Project: "mobile-app", Component: "performance", Title: "Cold start is down from 2.9 s to 1.1 s", Record: "bench/cold-start/results.md @ 3f2a1c9",
		Body: "Median of 50 runs on a mid-range phone.\n\n- **Biggest win:** the feed loads after the first paint (1.2 s)\n- **Also:** fonts are bundled, and two SDKs start later\n- **Caveat:** older phones improve less (4.0 s to 2.6 s)"},
		ago: 5 * demoHour, after: "Thanks. Merged."},
	{Item: store.Item{Kind: "review", Project: "search", Component: "ranking", Title: "New ranking model: 71.4% vs 64.8% top-3 accuracy", Options: []string{"Roll it out", "Run an A/B test first"}, Recommend: "Run an A/B test first", Record: "experiments/ranker-v2/report.md",
		Body: "On 5,000 held-out queries. Latency rises from 38 to 52 ms at p95, still inside the 80 ms budget.\n\nIt's weaker on one-word queries (58% vs 61%), so I'd A/B test it before a full rollout."},
		ago: 7 * demoHour, after: "Set up as you chose. Results in three days."},
	{Item: store.Item{Kind: "ask", Project: "search", Component: "training", Title: "Spend about $140 on GPUs for the full training run?", Options: []string{"Approve", "Not yet"}, Recommend: "Approve",
		Body: "The 10% run matched the plan. The full run takes 9 hours on 4 GPUs, with a hard cap at $160."},
		ago: 20 * demoHour, after: "Noted, and done as you said."},
	{Item: store.Item{Kind: "human_task", Project: "infra", Component: "backups", Place: "office", Title: "Swap the failing disk in the backup server",
		Body: "Disk 3 is close to failing. The spare is on the shelf above the server; the bay light blinks amber.\n\nThe rebuild starts on its own."},
		ago: 26 * demoHour, after: "The rebuild finished with no errors."},
	{Item: store.Item{Kind: "progress", Status: store.StatusLogged, Project: "infra", Title: "Moved CI to the new runners: builds dropped from 11 to 4 minutes", Next: "Caching the test database"}, ago: 2 * demoHour},
	{Item: store.Item{Kind: "progress", Status: store.StatusLogged, Project: "search", Title: "Finished labelling 12,000 search queries", Next: "Training the new ranking model"}, ago: 30 * demoHour},
}

var demoTag = regexp.MustCompile(`\[docket (dk-[a-z0-9]+)`)

// demoCmd runs a throwaway docket filled with made-up items, with a pretend
// agent that takes the answers. Nothing on this machine is read or changed,
// and it never starts Claude Code.
func demoCmd(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	listen := fs.String("listen", "127.0.0.1:7799", "address to serve on")
	if err := fs.Parse(args); err != nil {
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
	s, err := openDemo(dir, *listen)
	if err != nil {
		return err
	}
	defer s.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go demoAgent(ctx, s.Store())
	fmt.Fprintf(stdout, "A demo docket, with made-up items:\n\n  http://%s\n\nAnswer something, and a pretend agent takes it and closes the item.\nFile one of your own from another terminal:\n\n  DOCKET_HOME=%s docket ask \"Ship it?\" --project storefront --options \"Yes|No\"\n\nCtrl-C ends the demo and deletes it.\n", *listen, config.Home())
	return s.Run(ctx)
}

func openDemo(dir, listen string) (*server.Server, error) {
	path := filepath.Join(dir, "docket.toml")
	cfg := fmt.Sprintf("person = \"Sam\"\nlisten = %q\ndata_dir = %q\nbackup_days = 0\n[resume]\nended = false\n[chief]\nrules_every = \"0\"\n[[machine]]\nname = \"laptop\"\nmode = \"local\"\ninterval = \"2s\"\n", listen, filepath.Join(dir, "data"))
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		return nil, err
	}
	if err := config.SetMachine("laptop"); err != nil {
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
	st, now := s.Store(), time.Now()
	for _, p := range demoProjects {
		st.EnsureProject(p[0], p[1])
	}
	demoAlive(st)
	for i, d := range demoItems {
		it := d.Item
		it.ID = demoID(i)
		it.Source, it.Machine, it.SessionID = "cli", "laptop", "demo-"+it.Project
		it.CreatedAt = now.Add(-d.ago).Unix()
		if _, _, err := st.UpsertItem(it); err != nil {
			s.Close()
			return nil, err
		}
	}
	// An upsert stamps the time it ran; these were "filed" earlier.
	if _, err := st.DB.Exec(`UPDATE items SET updated_at=created_at, last_seen_at=created_at`); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func demoID(i int) string { return fmt.Sprintf("dk-demo%04d", i+1) }

// demoAlive keeps the pretend sessions running in docket's eyes.
func demoAlive(st *store.Store) {
	for _, p := range demoProjects {
		st.PatchSession("demo-"+p[0], store.SessionPatch{Machine: store.Str("laptop"), Name: store.Str(p[0]), State: store.Str("busy"),
			HasPlugin: store.Bool(true), Cwd: store.Str("/code/" + p[0]), LastEventAt: store.Int(time.Now().Unix())})
	}
}

// demoAgent stands in for the agents: it takes each answer through the same
// hook a real session does, works for a few seconds, and closes the item.
func demoAgent(ctx context.Context, st *store.Store) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
		demoAlive(st)
		for _, p := range demoProjects {
			sid := "demo-" + p[0]
			env := func(k string) string {
				if k == "DOCKET_SESSION" {
					return sid
				}
				return ""
			}
			var out bytes.Buffer
			hook.Run("PostToolUse", strings.NewReader(`{"session_id":"`+sid+`"}`), &out, io.Discard, env)
			for _, m := range demoTag.FindAllStringSubmatch(out.String(), -1) {
				after := "Done as you said."
				for i, d := range demoItems {
					if demoID(i) == m[1] {
						after = d.after
					}
				}
				time.AfterFunc(5*time.Second, func() { cli.Done([]string{m[1], "--why", after}, io.Discard, env) })
			}
		}
	}
}

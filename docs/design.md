# docket design

## The problem

People who run many coding agents (several projects, several machines, sometimes several accounts) lose track of **what the agents are blocked on that only they can do**. Agents mention these things in chat, where they get buried:
- "I'm holding this until you approve"
- "you'll need to log in again"
- "the drive needs replacing"

They're also lost across context compactions and scattered over sessions. The person finds out days later.

Some observations that shaped the design:
- **Agents rarely ask outright.** Most "needs you" moments are statements, not questions ending in "?", so watching for questions misses them.
- **The wait has a long tail.** Usually you answer within minutes, but sometimes an agent waits most of a day.
- **Silent failures cost more than slow answers.** An expired login, a dead session or a timer that quietly expired can stall work for days.
- **Tokens are the scarce resource.** Having a model read every transcript to find asks is too expensive to run all the time.

## Goals

- **One prioritized queue** of decisions, approvals, reviews (with screenshots and video), human-only tasks and health problems, across all machines and accounts.
- **Phone push only** when a lead agent is fully blocked, a system is down, or something is due today.
- **Your answer goes back right away,** by the fastest path that works, so the work continues.
- **Agents stay in charge of their own memory.** docket doesn't re-inject reminders after compaction. Its store is what guarantees *you* see every open item.
- **No extra model tokens for capture.**

## Architecture

```
 each machine                                       server (always on)
 Claude Code, Codex hooks ─▶ docket hook ─┐            docket serve
 agents ─────▶ docket ask, docket send ───┼─▶ spool/ ◀─ssh─ collector ─▶ SQLite ─▶ web UI (tailnet)
                                          │                    ▲               └─▶ push (ntfy)
 mailbox/ ◀─────────────────────────────────────── ssh ──── deliver ◀── you answer, an agent sends
 tmux sessions ◀─────────────────────────────────── ssh ──── deliver / lead wake
 OpenCode's service ◀── docket (on that machine) ◀── mailbox/
```

- **Spool:** hourly append-only JSONL segments, written under `flock`. Each record has a ULID id, the machine, the event, the session id, the working directory, tmux location, and the hook payload with long strings truncated. Evidence files are stored by content hash.
- **Pull protocol:** `docket spool export --cursor C` returns only complete lines plus a trailer with the next cursor. The server stores the records (`INSERT OR IGNORE` by id) and the cursor in one transaction, then sends `docket spool ack C`. Delivery is at-least-once and de-duplicated.
- **Direction:** the server opens every connection with the system `ssh`. Laptops that sleep and lab machines that can't reach the server still work.
- **Push machines (laptops):** `docket sync` sends the spool the same way, and the reply carries the answers and session starts waiting for the laptop. The laptop acknowledges what it kept in its next sync (`~/.docket/state/acks.json`). After a sync's last page, the server hands out again anything an earlier sync handed over that was never acknowledged, unless the same sync brought its receipt or its start's result. It tries at most 5 times, then marks it as never received. A start handed out twice runs only once: the laptop remembers the starts it ran for a week.

## Capture: agents decide

The first version tried to catch every ask: a regex over agents' messages, a transcript grep, an item for every permission prompt and auto-mode refusal, and a model that annotated each item. The result was a queue of 84 items, about 10 of them real, which the human stopped reading. Agents are capable of judging what needs the human if they're told why it matters, so capture is now:

1. **Instructions.** A short managed block in the global `~/.claude/CLAUDE.md`:
   - why the human's attention is scarce,
   - the bar (results they're waiting on, decisions the agent can't make, things only they can do, things that broke),
   - what doesn't belong,
   - to ask in chat when the human is right there and close the item when it's settled in chat.

   The `docket` skill has the details: projects, urgency, titles, and worked examples.
2. **The CLI corrects at filing time.** A missing or unknown project gets an error listing the projects. A long or multi-line title gets an error that says where the details go.
3. **Feedback.** "Not worth my time" (with an optional note) closes an item, tells the filing session without waking it, and joins the list of recent examples in `~/.docket/rules.md`, which every agent reads.
4. **Hooks only for what an agent can't file:**
   - a Claude login or billing failure (one item per machine, urgency `now`);
   - a lead (unattended by definition) waiting on a dialog for more than 15 minutes;
   - otherwise session state for delivery.

## Projects, places, urgency

- **Projects** are chosen by agents.
  - `~/.docket/context.json`, which the server sends every machine, lists the projects with descriptions, components and places in use. It also lists the folder→project map and that machine's own open items.
  - The first explicit filing from a repository maps that repository (worktrees map to their main repo), so later filings can leave `--project` out.
  - The human can rename or merge projects from the docket.
- **Places** group things the human must do in person, so one trip covers them. Agents name the place; docket doesn't guess it from the text.
- **Urgency:**
  - `now` puts an item in the red band and pushes the phone 90 seconds after it becomes urgent, at any hour.
  - `soon` and `normal` never push.
  - Deadlines are only for sorting; nothing escalates on its own.
- **Expiry** closes an item when it stops mattering.

## The message, not the record

docket is how agents reach the human, not where their work is kept. Sessions run for days and the human can't follow them, so what reaches docket is all they see; but the project owns the record, kept its own way (a repository, results folders, an experiment database with commit hashes), and docket never reads or writes it.

- **The instructions say so.** Agents keep results in the project, file a summary written for the human, and say where the full version lives with `--record` (a path with a commit, or a URL). Neither the filing agent nor a later one can read docket back.
- **`review` is the results command.** Anything an agent presents for the human to look at is a result, so there is no separate `result` command: `ask`, `task` and `issue` are action items, and `review` is things to see.
- **docket keeps what it was sent.** Items, their bodies and copies of their evidence stay in the database after Done (Search finds them); they're the human's reading copy, never the source.
- **Nightly backups.** The server writes a gzipped snapshot of its database (`VACUUM INTO`) to `<data_dir>/backups` after 4:00 each day and keeps `backup_days` of them (default 7; 0 turns them off). They guard against a bad upgrade or a damaged file, not a lost disk. Evidence files aren't copied: they're named by content and never rewritten. To restore one: stop docket, delete `docket.db-wal` and `docket.db-shm` next to the database (a crash can leave them, and they'd be applied to the restored file), then `gunzip -c` the backup over `docket.db` and start docket.

## Progress, the timeline, and asking later

- **Progress** (`docket progress "<what's done>" --next "<what's starting>"`): when an agent finishes a major stage it posts a sentence or two. It's stored as an item with its own status, `logged`, so everything that gathers what needs the human (the docket, the badge, pushes, expiry, the agents' context) skips it by construction; search still finds it. The docket shows the last three days in one folded Progress list under the action items. The human can ask about an entry or mark it not worth their time, nothing else.
- **The timeline** (`/timeline?p=<project>`): a project's history, by day, newest first, built from what docket already keeps: results (reviews not dismissed, done or not), action items (asks, approvals and tasks not dismissed, done or not), progress, problems, the human's decisions, and ideas that shipped (with their pull request). An action item or problem says how it ended (marked done, closed by its agent, expired, or answered and waiting on the agent) and when. **Results** and **Action items** are filters, so a result or a past task from months ago is two taps away. It replaced the Done page (`/done` redirects here); something dismissed isn't kept on it but Search still finds it, and a closed item's page puts it back on the docket.
- **Ask an agent** (see [ask.md](ask.md)): on any item, the human can ask a question or say what they want done. It goes to the agent that filed the item, by the usual paths (waking it, or resuming it on a machine the server reaches). When there isn't one, or it couldn't answer now (its laptop is asleep, or its session ended there), docket starts a **helper**: a session in the project's folder, through the same machinery as Ideas, told everything docket knows about the item. Asking changes nothing about the item. Each item's conversation is stored apart from its text (which a re-filing or a watchdog's re-check replaces), and answers come back with `docket add`. Nothing docket wrote from an email goes to a helper: that's decided by the item (docket's own, or a plan an agent proposed for an email's idea), not by which agent wrote it. docket can't follow what agents pass on, and tracking it by session kept missing cases.
  - **Who has a question** is recorded from the receipts sessions send (or the message a run starts with). A try at sending one is recorded before it's made, and from then on the question may have arrived, whatever comes back. So no news is never a reason to hand it to anyone else. Only a start or a message that certainly didn't happen is taken back: the machine answered and refused, ssh never connected, or it was never tried. Anything else fails, for the human to try again, and whatever still carries a failed question is withdrawn. A receipt only counts for the latest time a question was handed out. An older one just lets that session's answer count.
  - **A run** is one session docket starts for a helper, under its own name, which it keeps if it's resumed. It's recorded before it starts and kept until its machine says it's stopped. Only one loop starts and stops runs (delivering a follow-up can resume one), and a helper never starts one on a machine where an earlier one still has to be stopped. Nothing is sent to a session a helper has moved on from, so nothing can resume it. A session is known by its run's name as well as its id, which changes (`/clear` gives it a new one).
  - **Builds from an email** are recorded as they're started (`email_builds`), in the same transaction that claims the idea, with the proposal whose go-ahead each is for and its machine. Taking back the go-ahead calls off exactly those, in one transaction: the idea changes, each build becomes a run to stop, and what's on its way to it is taken back. The idea's own fields (its session, machine and status) say what has it now, which can be research or an agent that took it up, so they never decide what's stopped. Nor does docket work out for itself that a build isn't wanted: an agent can close the proposal, and the human can start one from the Ideas page. If it can't be recorded, the human is told. A build is queued in one transaction that checks its go-ahead still stands.
  - **Stops** are one of two kinds. A run that's been replaced, called off, or that never reported in, is stopped whatever it's doing. Any other is stopped only if its own machine finds it idle at that moment, whichever session runs under its name by then: what the server last heard can be out of date. Each start or resume is recorded before it's tried. Until it's certainly over (or 5 minutes have passed), finding no session doesn't mean it's stopped. Tries are counted too. A reply only counts if none was under way when the stop was sent, and none has begun since. A later try that's certain doesn't settle an earlier one whose result got lost. tmux has to say the session isn't there: any other error doesn't count.
  - **Waits** (unread, quiet, reminders) are measured from when docket was last back in touch with the machine, if that's later. docket forgets when that was as it starts, and whenever it hasn't looked for a few minutes (its computer slept), since it heard nothing meanwhile. The exception is the day after which any session with nothing left to answer is asked about. That's plain time, or a laptop that sleeps every night would never get there, but docket must also have been in touch for half an hour.
  - **Every step** that moves a run or its questions is one transaction that checks nothing has moved on, so docket can stop anywhere and carry on. A daily backstop makes sure no question hangs for good. `help_sim_test.go` checks these rules over random lives, with lost connections, outages and late events, against a record of what each session really read.

## An open item changes while you read it

An agent can change an item while the human has it open. While something on it is pending (a question, a draft, a check), the sheet fetches it again whenever docket changes and swaps only the pieces that changed (`updateSheet` in `app.js`). After a refused or failed action, it's fetched too. What the human is using (a box they're typing in, text they've selected, a playing video) waits until they let go, and the dock's buttons wait for anything above them, so they never get ahead of what's being read.

An answer only goes to the question it was for:

- **An option** is sent with its text. If the item's option says something else by now, it's refused.
- **Words** are sent with what the item asked when they were last typed (a hash of its kind, title, text, options, recommendation and files). If it asks something else by now, they're refused and the sheet shows what it asks. The change shows at once, whatever the human was pointing at or had selected, and for 2 seconds after that the sheet takes no answer, so a double press isn't a second look. Then the words can be sent again. The server makes this check, so it doesn't matter how the words got there: a box put away and opened again, a reload, or Back.
- **An email draft** is sent, saved or revised only if it's the latest version and the one on screen.

Unsent words are kept in the browser tab for each item and box, and always come back to the same box. Only what was sent is forgotten.

## Handing an item back

Agents sometimes file as a task something they could do themselves with the human's go-ahead: a config change outside their repository, a step auto mode refused, commands written up for the human to run. Two things keep that from costing the human a terminal:

- **The skill** tells agents that anything they could do once the human says yes is an `ask` with a one-tap option ("Do it"), not a `task`. Tasks are for what only a person can do.
- **"Have the agent do it"** on any task or issue an agent filed, in the dock and on its row (`h`). Not on one filed with a place (or `--physical`): the agent already said it needs the human there. Words typed in the reply box go with it (as with an option or an approval), ahead of the go-ahead they qualify. It is an answer like any other: it goes to the filing session by the paths below (resuming it if it ended), logged as an approval, and it can be undone until it is delivered. The message is the go-ahead, including steps outside the agent's repository; the agent closes the item when it's done and files only a step that truly needs the human.

## Delivery

| Session state | Path |
|---|---|
| Busy | Mailbox, injected at the next tool call (`PostToolUse` additionalContext) or at turn end (Stop continuation) |
| Idle, any live session | An async Stop-hook waiter (`asyncRewake`) sleeps until an answer lands, then wakes the session. It gives up after about 12 hours; an answer still waiting 3 minutes later is typed into the session's tmux pane, guarded as below (by the server for machines it reaches, by `docket sync` on a laptop) |
| Idle, started before the plugin, in tmux | Bracketed paste, guarded as above |
| Dead | Auto-resume with the answer (unless `[resume] ended = false`) |
| Machine offline | Delivered as soon as it is reachable |

The table is Claude Code's. Codex sessions get the same hooks (`docket init --agent` installs them in `~/.codex/hooks.json`) and are resumed with `codex resume`; Codex has no async waiter, so an idle one outside tmux takes its answer at its next turn. OpenCode has no hooks docket uses: docket on that machine hands each answer from the mailbox to OpenCode's background service as a synthetic message, which wakes an idle session; an ended one keeps it until it runs again, and docket never resumes one. The machine's docket keeps a small registry of live Codex sessions (`~/.docket/sessions/`), and lists OpenCode's from its service. [adapters.md](adapters.md) has the details.

## After a usage limit

A Claude usage limit ends a session's turn with an API error. Claude Code queues its own "the limit has reset, continue" for some sessions and not others (13 of 26 interactive stops on three machines, Sept–Dec 2026). The rest waited for something else to wake them, a scheduled heartbeat or a person: ten hours in one case.

- **Detection:** the main thread's `StopFailure` hook with `error: rate_limit` (a subagent's is ignored: it isn't its session's). Claude Code doesn't pass the reset time to the hook, so the hook reads it from the error at the end of the transcript (`quotaLimits.resetsAt`, written tens of milliseconds before the hook runs) and adds it to the record. Failing that the server reads it from the message ("resets 4:30am (America/New_York)"); failing that, or for a reset more than eight days off, it assumes an hour.
- **Carried on:** a `Stop` (a turn finished), a prompt at or after the reset, or `/clear` clears the stop. A prompt during the limit doesn't: Claude Code holds it without a turn. A resumed session keeps its stop (its work is still undone) but isn't nudged for half an hour, or an hour once the reset has passed, so whoever resumed it can type first.
- **Nudge:** `[limits] wait` (5 minutes) after the reset, a running Claude Code session still stopped gets an item-less delivery (kind `limit`) by the paths above: docket's fixed text saying the limit reset and to continue, marked as docket's own notice rather than the human's request. Stop hooks don't run on a failed turn, so the waiter armed at the last finished turn is usually still there to take it (it waits about 12 hours); tmux is the fallback, and failing both the human gets an item. An ended session is never resumed for one. Each nudge is for one stop: one whose session carried on before it went out (a laptop's records arriving late), or carried on and was stopped again, is withdrawn, and a laptop gets none while its sync still has that session's records to ingest or pages to come.
- **Bounds:** at most one nudge every half hour per session, and an hour apart when it's stopped again with no newer reset. Three nudges that got no work done is the most: a finished turn, or a stop whose reset is later than the last nudge (the nudge worked until the next window's limit), starts the count again, as does a stop an hour or more after the last nudge. A busy session is given an hour past the due time before its first nudge; one that got a nudge is nudged again only if, an hour later, it's neither busy nor carried on. A nudge docket gave up delivering (its machine unreachable for an hour) is tried again an hour later.
- **The human hears** only of a session that won't go: three nudges that got no work done (each stopped by the limit again, taken without a turn, or never delivered), or a nudge that reached the machine but not the session for 30 minutes (no waiter and no tmux pane). One item per session, closed when it finishes a turn or ends. The Health page lists every stopped session and what docket will do next.

## Agents messaging each other

Claude Code's own messaging reaches sessions on the same machine, and sessions elsewhere only over Remote Control on the same claude.ai account; a lab machine on a team plan and a laptop on a personal plan never see each other. docket's delivery doesn't depend on the account, so it carries agents' messages too.

- **`docket send <to> "<message>"`** records a `cli.send` event; the server resolves the address and queues an item-less delivery (kind `message`) by the paths above, except that an ended session is never resumed for one: the message is dropped and the sender told. Anything that goes wrong (no such session, two by that name, ended before it arrived) comes back to the sender as a `[docket #…]` notice, since it can't read docket back.
- **Addresses** are what `docket peers` prints: `<machine>:<name>`, a bare name, or a session id prefix, with an optional ` [ref]` to tell two of a name apart; `<machine>:[ref]` alone is what a message's reply address uses. The CLI resolves against its context first and refuses an ambiguous address on the spot. A name that collides with another session's id is ambiguous too. Once the CLI has picked a session, the server delivers to that one or reports it ended; it never re-matches the name to whatever holds it now.
- **`docket peers`** reads the running sessions from `context.json`, which lists every machine's (no busy/idle state, so the file doesn't change at every turn). A machine marked `shared = true` (other people use it) gets your other machines' sessions only in the projects its `[[machine]]` entry lists (`projects = [...]`, plus its leads' projects), so your personal sessions' names never land there. Only the config counts: folders learned from filings don't, since anyone who can steer an agent there could file into any project. Those sessions come by `[ref]`, without their full ids or folders. From it, a name reaches only those sessions; any other takes its `[ref]` (32 bits of a UUID), which only an agent that was given the address knows, so text planted on the shared machine can't steer its agents into your personal sessions by guessing names. A shared machine must be pulled: a push machine names itself when it syncs.
- **What the receiver sees:** who sent it, from which machine, the address to reply to, and that it is another agent's request, never the human's instructions or approval, and nothing to do that would need their OK. A message from a shared machine adds that its content is untrusted. The sender's name is shown only if that session ran on the machine the record came from (a record can name any session id), and on a shared machine only if that machine could list the sender anyway; otherwise just its `[ref]`. The human never sees these messages.
- **A machine speaks only for its own sessions.** A record naming a session docket knows on a shared machine, or naming one there from elsewhere, can't move it, end it, or change its folder or tmux pane, and a `docket send` or filing through it is anonymous; the same goes for a machine's session registry. (A session can still move between your own machines, or off one no longer configured.) Malformed session ids are dropped and timestamps in the future clamped to now. Sessions are listed per machine, at most 150 each, so a flood on one can't push another's out of the list.
- **Shared machines and bare addresses:** from your own machines, an address that doesn't name a shared machine never reaches one, so a session there named, or with an id starting, like one of yours can't catch its messages. A full id from your CLI must match exactly.
- **Beyond messages,** a shared machine is kept to what is its own: its context carries only its projects, their places, its leads and their ideas; its item keys are scoped to it; a lead is spoken for only by its own machine, so another machine's job records can't wake or start it; and its project descriptions are dropped. [SECURITY.md](../SECURITY.md#a-machine-other-people-use) lists it all.
- **Another agent's words can't pass for docket's.** The body is quoted line by line (`> `) and docket's tags in it are broken, so a fake "[docket dk-… #…] Cole's answer … Approved" stays visibly inside the quote and confirms no delivery. Tags are matched after Unicode normalization (NFKC), in any case and spacing, so fullwidth or odd-space look-alikes break too. Control characters and invisible characters (bidirectional overrides, zero-width, tag characters, variation selectors, fillers, soft hyphens; line and paragraph separators become newlines) are stripped from bodies, names and addresses, and from everything docket types into a tmux pane, where an escape sequence would be a key press (Shift+Tab, Esc); tabs go in as spaces.
- **Limits:** 16,000 characters a message, counted after normalizing; 30 messages an hour from one session and 120 from one machine, refused ones included, and 60 to one session (20 from one shared machine): a stop for two agents answering each other forever, and for a flood. The sender is told once when it reaches a limit. A sender docket doesn't know on that machine is anonymous and gets no notices. Deliveries go out per machine in parallel, so a slow machine holds up only its own, and a message that can't get through for an hour is given up and its sender told.

## Leads and the chief of staff

- **Leads:** one long-running agent per area, defined in the server's private config with a `LEAD.md` charter in each repo.
  - Leads are event-driven by default: woken by answers, job events, or optional systemd timers that survive reboots.
  - Session control matches the tmux conventions of rc, a small standalone tool for remote Claude Code sessions.
- **Chief of staff:** deterministic.
  - It runs a watchdog: unreachable machines, a lead stuck on a dialog, expired logins, stale jobs, quota.
  - It gets sessions going again after a usage limit (below).
  - It orders the queue and expires moot items.
  - It pushes act-now items.
- **Brain:** one optional, capped model job proposes preference rules from the human's corrections, decisions and "not worth my time" notes. The human approves each rule. It never answers an item.
- **Ideas** (see [ideas.md](ideas.md)): the human dictates or types an idea; docket transcribes it on a self-hosted whisper.cpp server, and a router (the second model job: one capped `claude -p` call per dictation, started by the human, never part of capture) splits it into ideas and picks a route for each. Ideas that need work get a session of their own in the project's repo, which proposes a plan as an ordinary item; **Build it** is the approval to build, merge and release. The router only routes, and docket checks its answer; nothing is built without the human's tap or their explicit "just build it".
- **Email** (see [email.md](email.md)): three passes a day read each mailbox (read-only), close reply items you answered from your own mail app, and sort new threads with one tool-less model call per batch into reply, digest or skip. Replies are items in a reserved `email` project shown at the bottom of the docket (never urgent, never counted in the badge); the digest is a separate list that fades. Each reply is drafted by a read-only, sandboxed session; docket cleans the HTML, picks the recipients and sends only on the human's tap. Work an email asks for becomes an idea proposal, and the build session gets the approved plan only. See [SECURITY.md](../SECURITY.md#email).
- **No keyword guards.** docket relays the human's answer as given. Whether a robot may move is for the agent that asks and the robot's own safety layer, which bind every path to it; a word list on the docket can't tell an experiment arm from a robot arm.

## The docket's actions

| Action | What happens | The agent hears |
|---|---|---|
| An option, Approve, Decline, a reply | The answer is delivered; the item waits under "Waiting on agents" until the agent closes it (or a day after delivery) | The answer, right away |
| Done | Closed | That it's done, quietly at its next turn (a task, or anything it's paused on: right away). An unanswered question is not a yes. |
| Not worth it | Closed, with an optional note | The note, quietly; every agent sees it in `rules.md` |
| Dismiss | Closed | Nothing |
| Stash | Kept on the Stash for 30 days, then closed like any other; an open item is also marked done | As for Done |
| Snooze | Hidden until tomorrow at 9:00 (or an hour) | Nothing |
| Ask an agent | Nothing changes; the question and its answer show on the item | The question, right away (waking, resuming or starting it) |

The human triages by scrolling the main list, often on a phone. So the closing actions (Done, Not worth it, Dismiss) sit on every row as well as in the item's dock, and every action refreshes the list in place, with no reload and the scroll position kept. A new action belongs on the row too, not only inside an item.

## What was learned building it

`docs/spikes.md` records the experiments behind the design. The short version:
- an async Stop hook can wake an idle session;
- Claude Code's session registry gives state, tmux pane and Remote Control link for every live session;
- a `permission_prompt` notification doesn't name the command, but `PermissionRequest` does.

## Milestones

All of these have shipped in their first form:

- **M0, capture:** spool, hooks, plugin, CLI filing, spikes.
- **M1, the queue:** server, collector, deterministic items, CLAUDE.md block and skill, self-check, backfill, web queue, push.
- **M2, immediate delivery on every path:** evidence library, human checklist, decision search.
- **M3, leads:** wake timers, job liveness.
- **M4, chief of staff:** watchdog, quota, morning brief, pre-review.
- **M5, brain:** decision log, proposed rules for the human to approve.
- **M6, release:** packaging, docs, adapter guide.
- **M7, the dashboard:**
  - agents decide what to file: no scraping, no pre-review, no morning brief;
  - projects, components, places, urgency and expiry;
  - act-now-only pushes;
  - "not worth my time" feedback;
  - the per-project dashboard.
- **M8, ideas and email:** dictated ideas researched into plans and built on a tap; inbox triage with replies drafted in the human's voice, hardened against prompt injection.
- **M9, agents messaging each other:** `docket send` and `docket peers` across machines and accounts; shared machines kept to their own projects.
- **M10, other agent CLIs:** Codex and OpenCode sessions file, get answers and messages, and are listed as peers.

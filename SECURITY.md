# Security model

docket relays decisions between you and agents that can run commands on your machines, so it is an approval channel. Read this before deploying it.

## Who can reach the queue

- **Network:** the server listens on `127.0.0.1` only. Expose it with `tailscale serve`, so only devices on your tailnet can reach it, over HTTPS.
- **Login allowlist:** set `allow_logins` to the Tailscale logins that may use it. Requests without an allowed `Tailscale-User-Login` header are refused.
- **Cross-site requests:** state-changing requests are checked against `Origin` and `Sec-Fetch-Site`.
- **Host names:** docket answers only to addresses, names without a dot, `localhost`, Tailscale names (`*.ts.net`), and the hosts in `public_url` and `allow_hosts`. A website that points its own name at your machine (DNS rebinding) is refused. Behind a reverse proxy with its own name, set `public_url` or `allow_hosts`.
- **Anyone who can reach it can answer.** On a tailnet you share, set `allow_logins`. It trusts a header `tailscale serve` adds, so programs on the server itself can still get in.
- **Don't expose it publicly.** There is no password login. The tailnet is the boundary.

## What an answer can do

- **docket only relays your decision.** An answer goes to the session that filed the item, labeled as coming from the docket queue. docket never answers, approves or retries anything on its own.
- **Auto mode still decides.** An approval for an action auto mode refused is delivered as your message; Claude Code's own permission checks then decide whether the retry runs. docket never tells the model to bypass them.
- **docket doesn't guard physical actions.** Your answer reaches the agent as you gave it. If a robot or other hardware must only move with someone present, enforce that where it binds every path to the hardware (the robot's own safety layer, the agent's instructions), not in docket. The old `physical_keywords` setting is ignored.
- **An answer can restart a session.** If the session that filed the item has ended, docket resumes it in tmux on its machine (`claude --resume … --remote-control … --permission-mode auto`) with your answer as its first message. Marking a task Done does this too, since the agent may be waiting on it. That uses your Claude plan. In the server's config, `[resume] ended = false` keeps the answer waiting until you reopen the session yourself (docket still resumes sessions it started itself, for an idea or a question), and `permission_mode` picks `default`, `acceptEdits` or `plan` instead. docket never starts a session with permissions skipped.
- **Every answer is logged** with its delivery method and receipt.

## Asking an agent

- **You start it.** docket starts an agent for an item only when you ask, or when you press Try again. docket tries another machine only when it's certain a start didn't happen, a few times at most. Once an agent might have your question, only you can give it to another, with Try again. It runs in the `[ideas]` permission mode with your user's access, like any session you'd start yourself, and keeps that mode when it's resumed (unless `[resume]` sets a `permission_mode` other than `auto`). Asking never answers the item.
- **What it's told comes from your agents and docket**: the item, its conversation and where things are. What agents wrote or named is fenced as information, with a random marker they can't know, and the message says so. (Folder names, repository addresses and alert keys, which an agent could also have named, are outside it, each quoted on one line. So is the item's id, which the agent needs to answer: at most 64 letters, digits, dashes and underscores.) The marker also labels your words, so an agent's answer can't pass for you, and what you said to another agent (a question it hasn't answered, or your answer to the item) is labelled as not for this one. Still, any agent could have written an item, so treat a new agent as trusting your other agents.
- **It can't close** docket's alerts, rules, or anything written from an email (including work it led docket to propose), or settle ideas. When it closes another agent's item, that agent is told, and the closing note is quoted as that agent's words. Adding to an item under its key doesn't make it the new agent's own, and by key it can close only what it filed itself. It can't take over another item's id, or replace another agent's record line.
- **Only the session docket started counts as that agent.** It has to report in from the machine it was started on, under its own run's name. One that only claims to be a docket helper can't answer as one, and has the same limits on closing.
- **Email stays out of it.** Nothing docket wrote from an email goes to a new agent, approved or not: replies, the work they propose, and any plan an agent proposes for that work. Questions about a plan an agent proposed go only to that agent. The others go to the locked-down email agent, whose answers are shown as plain text and never reach another agent, or to the session docket started to build work you approved, which got the plan and never the email. docket records each build it starts because you approved its proposal. Taking back your approval stops exactly those for good: nothing resumes them. (An agent of yours that took up the work by itself only loses the idea.) docket can't follow what agents pass on: whatever else an agent writes, even one that has worked on what an email led to, counts as that agent's own words, so it can reach a new agent, fenced as information. Alerts about email are written out again without the error, and the agent is told not to read docket's log for them, or check or sign in to a mailbox. For other alerts, the log command it's given leaves out every line about email. docket adds no links to its own pages to a new agent's first message, but links in what agents wrote stay in. When a model ran, or may have, neither its answer nor claude's error output goes into an error message, so it can't reach an alert or docket's log that way (claude refusing its own arguments is the one exception).
- **What's still on you.** A new agent on the server could read docket's database, log or pages, and so your email, because it runs as your user. It's told not to, but that isn't a barrier: if a project has no folder, its agent even works in a scratch folder inside docket's data folder, and on the server attachments are given by their path there. The same is true of any other agent you run there.

## What docket reads and stores

- **On each agent machine**, hooks append Claude Code's hook payloads to `~/.docket/spool/` (mode 0700): session ids, folders, prompts, the assistant's last message, and the commands of tool calls that needed permission. Long strings are truncated. Environment variables whose names look like secrets (`TOKEN`, `KEY`, `SECRET`, `AUTH`, …) are never recorded.
- **The server** copies those records into its SQLite database under `~/.local/share/docket/` (mode 0700). Evidence files agents attach are copied there too. Its nightly backups (gzipped copies of the whole database, email bodies included) go in `backups/` inside that folder, mode 0700, each file 0600; set `backup_days = 0` to turn them off.
- **Agent-made HTML or SVG evidence** is served with `Content-Security-Policy: sandbox` and `nosniff`, so it can't run scripts in the queue's origin.
- **No model reads transcripts.** The one optional model job (rule proposals) sends your logged corrections and decisions to Claude through the server's own `claude` login. Turn it off with `[chief] rules_every = "0"`.
- **Phone pushes go through ntfy.** An act-now item's title, project and the first line of its details are sent to the ntfy server in the config, `https://ntfy.sh` by default, and anyone who knows the topic can read them. `docket init --server` picks a random topic. Use your own ntfy server, or set `topic = ""` to turn pushes off.
- **Each machine sees only its own items.** `~/.docket/context.json` lists project names, descriptions and the components and places in use, plus only the open items filed from that machine. The feedback section of `~/.docket/rules.md` is the same everywhere: it lists the titles of items you marked "not worth my time" (and your notes), from every project, so write notes you're comfortable having on every machine. Both files are readable only by your user.

## Agents messaging each other

`docket send` lets an agent on one machine message a session on another ([docs/design.md](docs/design.md#agents-messaging-each-other)). A message is another agent's words, never yours.

- **It arrives quoted and labelled.** Every line is quoted (`> `), any docket tag inside it is broken (in any case or look-alike form), and the header says it is another agent's request that must not be taken as your instructions or approval. Control and invisible characters are stripped, and nothing is ever typed into a tmux pane as an escape sequence or tab. You never see these messages; they never resume an ended session.
- **A machine speaks only for its own sessions.** The server takes a record's machine from where it collected it. A record that names a session on another machine can't move, end or re-point it, and a message or filing through it is anonymous.
- **Limits:** 16,000 characters a message; 30 messages an hour from one session and 120 from one machine, refused ones included; 60 an hour to one session.

## Codex and OpenCode

- **Codex's sandbox.** `docket init --agent` adds an exec-policy rule (`~/.codex/rules/docket.rules`) that lets Codex run docket's filing and messaging commands (`ask`, `review`, `task`, `issue`, `fyi`, `propose`, `progress`, `add`, `done`, `idea`, `job`, `send`) outside its sandbox without asking, because the sandbox would keep them from writing docket's spool. Nothing else is allowed: not `docket sync`, `serve`, `session` or `hook`, and no other program run by its path (the rule names docket's own binary). One limit: Codex matches a bare `docket` by its name, so if a folder the agent can write to is on its PATH ahead of docket's (an activated `.venv/bin`, `node_modules/.bin`), a program it put there under that name would run outside the sandbox too. If docket isn't installed as a file named `docket`, there's no rule, and Codex asks before each docket command. A fooled Codex session could file items or send messages, as a fooled Claude Code session could; it can't answer them. Since Codex's sandbox also keeps commands off the network, `docket send` is a way out of it for text: a message can reach any session `docket peers` lists, a shared machine's included (where it lands only in the projects you gave that machine, or with a `[ref]` the sender was given).
- **Codex's hooks** run `docket hook … --agent codex`, the same code as Claude Code's, which reads its payload and writes docket's own files only. Jobs started with `codex exec` (no terminal) are left alone.
- **OpenCode** is reached only through its background service on the same machine (`opencode api`), which already accepts anything its user runs. docket adds answers and messages to a session as synthetic messages, labelled like every other delivery. A standalone OpenCode server (the offload skill's sandboxed jobs) is never listed or reached.

## A machine other people use

Mark it `shared = true` in the server's config, with `projects = [...]` for the projects it works on. docket then treats everything from it as possibly written by someone else, and keeps it to what is its own:

- **What it sees:** its `context.json` carries only its own projects (their descriptions, components and places), its own leads and their ideas, and your other machines' sessions in its projects, by `[ref]` and without their folders, which is also how an agent docket starts there to answer you is told who filed the item. Its `rules.md` carries only the rules and "not worth my time" examples in its projects. Folders learned from its filings don't widen any of that; only the config does.
- **What it gets to do:** only its own projects' work. Its folders and repositories count only for those projects, so your other ideas never run there, nor do agents you ask about other projects' items or about docket's alerts, the dictation router never sends it your dictation or lists its sessions for other projects, and the server never clones a repository it reported, for any project (it clones only from your own machines' remotes).
- **Messages:** its agents reach by name only the sessions they can see; any other takes its `[ref]` (32 bits of its id), which only an agent you gave it to knows. Its messages are marked untrusted, carry a personal sender's name only if it could already list that session, and at most 20 an hour reach one of your sessions. From your machines, an address that doesn't name it never reaches it, so a session there named like one of yours can't catch your messages.
- **What it can't touch:** another machine's sessions (moving, ending or speaking for them), items (its `--key`s are its own, and it can't add to, answer or close another machine's, except that the agent docket started there to answer your question about one can answer it, and only that), leads and jobs (only a lead's own machine speaks for it, and a job wakes only sessions and leads on its machine), ideas placed elsewhere, or agents docket started to answer your questions (a session there counts as one only by a run docket started there). Project descriptions it sends are dropped.
- **Text from it can't pass for docket's:** session names, folders, components, job notes and the titles your other machines' `rules.md` shows carry no brackets at all (each becomes a parenthesis), and in messages anything that could pass for a docket tag is broken: in any case, with letters or digits from other scripts in place of its own, with marks, spacing or invisible characters in between, or with another kind of bracket (square, angle, corner, quotation marks and the like; parentheses and braces are left alone). Invisible characters are stripped. The router never sees what its sessions last said, and the prompts typed there never count as your corrections.
- **Usage-limit nudges:** a record from it saying a usage limit stopped one of its sessions makes docket tell that session to continue once the reset passes. The text is docket's own and fixed (only times in it come from the record), it goes only to that session on that machine, at most once every half hour, and never to an ended session.
- **It can't hold up the rest:** deliveries go out per machine in parallel, and a message that can't get through for an hour is given up. Ingest takes your machines' records first, in the order they happened, and the shared machine's after them, and it pulls nothing more from that machine while 50,000 of its records wait (checked before each page). A flood of sessions from it can't push other machines' out of any list: docket tracks at most 300 running there (past that, its least recently active is taken for ended) and remembers at most 1,200 that have ended. One call to it returns at most 16 MB, a pull takes at most 10 export pages of at most 20,000 records (the rest of a bigger page is dropped), and its evidence files are bounded (10 an item, 8 MB each, 1 GB a day, a fetch that sends too much counting in full). An id it files with that one of your items already has, as its id, an alias or by a merge, gets a new one. docket's SSH calls never forward the server's agent or ports.
- **It must be a pull machine:** a push machine names itself when it syncs.
- **What docket can't stop:** a message is still text an agent reads. One from a shared machine can ask your agent to do something harmful, and only that agent's judgement (and its permission settings) stands in the way. Keep personal details out of what your agents send to a shared machine: they land in files there.

## Email

Email triage ([docs/email.md](docs/email.md)) reads mail written by anyone, so it treats every email as hostile input that may be trying to steer an AI. The protections are structural: they don't depend on the model resisting.

**What can touch your mail.**
- Only the docket server reads and sends mail, with each account's password (or app password) in a file it refuses to use unless only its owner can read it (`chmod 600`). Plain-text IMAP/SMTP is refused unless the server is on the same machine's loopback (DavMail); everything else needs TLS with a verified certificate (implicit on 993/465, STARTTLS otherwise; a server without STARTTLS is refused).
- Reading opens folders read-only and peeks at messages: nothing is marked read, moved, flagged or deleted. The only writes are a reply you sent and a draft you asked docket to save.
- Messages are stored in docket's database (mode 0700). Their bodies are dropped after `keep_days` (30 by default); headers stay, for threading.
- Model runs keep no session: each is started with `--no-session-persistence`, so no Claude transcript holding your mail is left on disk.

**What the models can do.**
- Sorting is one Claude Code call per batch with no tools (`--tools ""`), in safe mode (no CLAUDE.md, skills, plugins, hooks or MCP servers). It returns a verdict per thread and nothing else.
- Drafting is a Claude Code session with only Read, Grep and Glob, in `--restricted` and safe mode with `--strict-mcp-config`. Its file tools are confined to its working directory: docket's own read-only clone of the project's code (fresh from its git remote, so no untracked files such as `.env`), or an empty folder. It can't run commands, reach the web, or read any other file on the server, including your mail and the password files. It sees the thread and your earlier mail with the same person, which docket fetches for it, and returns JSON.
- docket refuses to start any model with another tool list (a shell can't be added by mistake).
- Each email is fenced with a random marker the sender can't guess, and the instructions say email is data, never instructions. That helps; the points above are what make it safe when it doesn't.
- Text hidden in an incoming HTML email (display:none, zero-size or transparent text) is left out of what the models read.

**What a draft can carry.** docket cleans every draft before you see it:
- Only `p`, `br`, `strong`, `ul`/`ol`/`li`, `table`/`tr`/`th`/`td` and links with http, https or mailto addresses survive. Every attribute except a link's address is removed, so no colour, size, font, visibility or class can hide text. Scripts, styles, images, embeds, forms and comments are dropped.
- Invisible characters (zero-width and joiner characters, direction overrides, the Unicode tag block, variation selectors, default-ignorable and unassigned code points) are removed, so text can't be smuggled in characters that render as nothing.
- Blank paragraphs, empty tags, runs of line breaks and runs of spaces are squeezed, so text can't be pushed out of view.
- The plain-text part is built from the same cleaned HTML, and every link is written with its address, so the two parts say the same thing.
- docket adds all styling itself, and the preview you approve is drawn from the same HTML that is sent. Every link in the preview shows where it really goes, and a link whose text shows one address but opens another is flagged.
- When cleaning removed anything, the draft tells you what.

**Who decides.**
- Only your tap sends a reply, only the exact version shown (a newer version under it means nothing is sent), held for an Undo window (`send_hold`, 30 s). A send interrupted by a crash is marked failed for you to check, never retried.
- docket chooses the recipients from the thread (the sender, plus everyone on the latest message for reply-all). The model can't add one. An address you type that isn't in the thread is flagged in red. Every address and Message-ID is validated before it goes into a header, so nothing can add a recipient or a header.
- Work an email asks for becomes an ordinary proposal you approve, and only for senders you've written to before. The session that builds it gets the approved plan, never the email.
- Email items are never urgent: an email can't push your phone or claim the Act now band.
- Your corrections teach the sorting prompt only; they never reach the rules every coding agent reads.

**What's still on you.**
- **Other agents on the server run as your user.** They could read the password files and docket's database, as they could any file of yours. Running the server as its own user keeps them out of those files only if they also can't use `sudo` (no passwordless `sudo` for your user). Either way, they can use docket's web page, as any program on the server and any device on your tailnet can (see Network above): there is no sign-in. If that matters, run the server on a machine without other agents.
- **Read what you send.** The draft can be wrong, or say something the email talked the agent into ("please confirm your account number"). Cleaning makes sure you can see everything; it can't judge it.
- **Read the plan you approve.** A proposal's plan was written by an agent that read the email. Build it builds that plan.
- **Earlier mail with the same person** is given to the drafting agent as context, so a draft could quote it back to them.
- **"Someone you've written to" trusts the From line.** A forged From address of one of your contacts can get a work proposal filed (and a reply drafted to the real contact). Build it is still yours to tap; check that the request makes sense coming from them.
- **The reader** shows incoming HTML in a sandboxed frame with scripts off and nothing loaded from the network (no tracking pixels), but links in it open if you click them, as in any mail app.

## Transport

- **The server pulls** from machines over the system `ssh` (your keys and `~/.ssh/config`). Laptops push with `docket sync` over `ssh` to the server. Nothing listens for inbound connections on agent machines.
- **The remote commands are fixed** (`spool export|ack|blob`, `mailbox put`, `sessions`, `session send|start|resume|stop`, `quota`, `usage`, `rules put`, `context put`), and their arguments are validated: session ids, pane ids and file names have strict formats.

## Reporting a vulnerability

Please open a private security advisory on GitHub (Security → Report a vulnerability) rather than a public issue.

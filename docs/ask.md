# Ask an agent about any item

Open any item and tap **Ask an agent** (or press `a`). Type or dictate a question, or say what you want done. The answer comes back onto the item, so you never copy an item into a terminal to find out what's going on.

Asking never answers the item, approves anything, or takes it off your docket. That's what the buttons and **Reply** are for.

## Who gets it

The sheet shows who it's going to, and lets you pick someone else:

1. **The agent you're already talking to** about the item, for a follow-up.
2. **The agent that filed it**, which has the context. It's woken, or resumed if its session ended.
3. **A new agent** that docket starts for this item. It's the default when docket filed the item itself (an alert, a proposed rule), and when the filing agent would only leave your question waiting: its session ended on a laptop, or its machine is asleep or can't be reached.

Nothing written from an email ever goes to a new agent. [Email](#email) says who takes those questions.

## What a new agent gets

Its first message holds what you asked, the item (its text, options, record, attachments and who filed it), the conversation so far, where it's running, and how to reach the machine the item is about. For one of docket's own alerts, it also gets docket's code and where docket's log and settings are.

It's told to:
- only look, when you ask a question;
- do it, when you ask for something: code changes on a new branch in a new git worktree. It asks you first, on the item, before anything that costs money, needs a sign-in, goes to someone else, moves hardware or can't be undone. Claude Code's permission mode still applies;
- answer with `docket add`, the only thing that reaches you;
- never pick one of the item's options for you, and close the item only if doing what you asked settles it.

Whatever it's told, docket makes sure of two things: a new agent can't close docket's own alerts (docket does, once they clear), a rule or an email, and when it closes another agent's item, that agent is told.

What agents wrote (the item, earlier answers) is fenced off in its first message as information, with a marker those agents couldn't know. The marker also shows who wrote each turn of the conversation, so one agent can't speak for you to the next.

## Where it runs

In the project's folder, on the machine the item came from when that's up, else wherever an [idea](ideas.md) for that project would run. docket moves on to the next machine when it's certain nothing started on one: Claude is signed out there, docket there is too old, or the machine can't be reached. If that's only for now (a laptop is asleep, a machine is out of reach), the question waits and says what for. If there's nowhere left, it says why on each machine, or where to sign in.

For docket's own alerts, it runs with docket's code on the machine the alert is about, else on the server. If Claude is signed out there, it runs on another machine that can reach the one with the problem. Tell docket which machines those are:

```toml
[ask]
# max_running = 3             # agents working on an answer at once (separate from ideas)
# docket_project = "docket"   # the project with docket's own code

[[machine]]
name = "laptop"
mode = "push"
reaches = ["server"]          # `ssh server` works from here
```

New agents run with the `[ideas]` model and `claude_args`, and keep them when a follow-up resumes them. Only agents at work count toward `max_running`: not one that's waiting for you in its session, or on a laptop that's asleep.

## While you wait

- The conversation is on the item: each question says where it is (starting, working, waiting for you in its session, not delivered). The open item updates itself, part by part, without touching what you're typing or reading. **Open session** shows the whole session.
- The item's row says **Asked**, then **New answer** until you've seen it. An answer on an item that's off your docket shows at the top of the page instead. Nothing pushes your phone.
- **One agent at a time has a question.** docket keeps track of which sessions received it, and only those can answer it. Once one has it, docket never gives it to another on its own, since doing something twice could do harm. A follow-up that hasn't been read can move to a new session, which gets the conversation so far.
- **Every question ends somewhere.** A new agent that stops without adding its answer is reminded once. If its session ends first, or it stays quiet, the question says so and offers **Try again** (your filing agent's own questions don't: just ask again). So does one that an agent has had for a day, or that hasn't reached one in a week. **Try again** never interrupts an agent that's working on something else you asked. A late answer still lands.
- A new agent that has answered everything is stopped after 30 quiet minutes. A follow-up resumes it. On a laptop, where docket can't resume it, a new session picks up the conversation. When docket is done with a session, it keeps trying until it's stopped, even if the machine is away for days, and it starts no other one for that conversation on the same machine until then.
- The conversation is kept apart from the item's text, so it survives the item being filed again or an alert being re-checked.

## Email

An email can be written to steer an AI, so nothing written from one reaches an agent that can act:

- Questions about an email reply, or about work an email proposes, go to the same locked-down agent that drafts replies. It can read the thread and a read-only copy of the project's code, and has no shell, web or mail. It can answer; it can't do anything. Use **Ask for changes** to change a reply.
- Its answers are shown as plain text (no links or formatting), and never go into another agent's prompt.
- Once you approve proposed work and its build session is running, you can also ask that session, which got the approved plan and never the email. Approved or not, it's never offered to a new agent: the item names the sender and the email's subject.
- A question about an email alert gives the agent docket's own facts about recent checks, never the error, which could quote an email, and doesn't point it at docket's log. Its first message never links to docket's pages, some of which show email. For other alerts, the command it's given to read the log leaves out every line about email.
- Every new agent is told never to open email, docket's pages, or its database, which holds email. That part is an instruction, not a barrier: a new agent runs with your user's access (see [SECURITY.md](../SECURITY.md#asking-an-agent)).

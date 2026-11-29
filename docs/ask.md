# Ask an agent about any item

Open any item and tap **Ask an agent** (or press `a`). Type or dictate a question, or say what you want done. The answer comes back onto the item, so you never copy an item into a terminal to find out what's going on.

Asking never answers the item, approves anything, or takes it off your docket. That's what the buttons and **Reply** are for.

## Who gets it

The sheet shows who it's going to, and lets you pick someone else:

1. **The agent you're already talking to** about the item, for a follow-up.
2. **The agent that filed it**, which has the context. It's woken, or resumed if its session ended.
3. **A new agent** that docket starts for this item. It's the default when docket filed the item itself (an alert, a proposed rule), and when the filing agent would only leave your question waiting: its session ended on a laptop, or the laptop is asleep.

Anything written from an email (a reply, or proposed work you haven't approved) goes only to [the email agent](#email).

## What a new agent gets

Its first message holds what you asked, the item (its text, options, record, attachments and who filed it), the conversation so far, where it's running, and how to reach the machine the item is about. For one of docket's own alerts, it also gets docket's code and where docket's log and settings are.

It's told to:
- only look, when you ask a question;
- do it, when you ask for something: code changes on a new branch in a new git worktree. It asks you first, on the item, before anything that costs money, needs a sign-in, goes to someone else, moves hardware or can't be undone. Claude Code's permission mode still applies;
- answer with `docket add`, the only thing that reaches you;
- never pick one of the item's options for you. It closes the item only if doing what you asked settles it, and then docket tells the agent that filed it. It can't close docket's own alerts (docket does, once they clear) or a rule.

## Where it runs

In the project's folder, on the machine the item came from when that's up, else wherever an [idea](ideas.md) for that project would run. If Claude is signed out on a machine, docket tries the next one. If there's nowhere left, the question says where to sign in. If it's waiting for a laptop to wake up, it says that.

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

New agents run with the `[ideas]` model and `claude_args`.

## While you wait

- The conversation is on the item: each question says where it is (starting, working, waiting for you in its session, not delivered), and the open sheet updates itself. **Open session** shows the whole session.
- The item's row says **Asked**, then **New answer** until you've seen it. An answer on an item that's off your docket shows at the top of the page instead. Nothing pushes your phone.
- A new agent that stops without adding its answer is reminded once. If its session ends first, or it stays quiet, the question says so and offers **Try again**, which starts a new session with the conversation so far. A late answer still lands.
- A new agent that has answered everything is stopped after 30 idle minutes. A follow-up resumes it. On a laptop, where docket can't resume it, a new session picks up the conversation.
- The conversation is kept apart from the item's text, so it survives the item being filed again or an alert being re-checked.

## Email

An email can be written to steer an AI, so nothing written from one reaches an agent that can act:

- Questions about an email reply, or about work an email proposes, go to the same locked-down agent that drafts replies. It can read the thread and a read-only copy of the project's code, and has no shell, web or mail. It can answer; it can't do anything. Use **Ask for changes** to change a reply.
- Its answers are shown as plain text (no links or formatting), and never go into another agent's prompt.
- Once you approve proposed work and its build session is running, questions go to that session, which got the approved plan and never the email.
- A question about an email alert gives the agent docket's own facts about recent checks, never the error, which could quote an email. Every new agent is told never to open email, or docket's database, which holds it. That part is an instruction, not a barrier: a new agent runs with your user's access (see [SECURITY.md](../SECURITY.md#asking-an-agent)).

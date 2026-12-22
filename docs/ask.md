# Ask an agent about any item

Open any item and tap **Ask an agent** (or press `a`). Type or dictate a question, or say what you want done. The answer comes back onto the item, so you never copy an item into a terminal to find out what's going on.

Asking never answers the item, approves anything, or takes it off your docket. That's what the buttons and **Reply** are for.

## Who gets it

The sheet shows who it's going to, and lets you pick someone else:

1. **The agent you're already talking to** about the item, for a follow-up.
2. **The agent that filed it**, which has the context. It's woken, or resumed if its session ended.
3. **A new agent** that docket starts for this item. It's the default when docket filed the item itself (an alert, a proposed rule), and when the filing agent would only leave your question waiting: its session ended and docket doesn't resume it (it's on a laptop, it's OpenCode's, or `[resume]` in the config is off), or its machine is asleep or can't be reached.

Nothing docket wrote from an email ever goes to a new agent. [Email](#email) says what that covers, and who takes those questions.

## What a new agent gets

Its first message holds what you asked, the item (its text, options, record, attachments and who filed it), the conversation so far, where it's running, and how to reach the machine the item is about. For one of docket's own alerts, it also gets docket's code and where docket's log and settings are.

It's told to:
- only look, when you ask a question;
- do it, when you ask for something: code changes on a new branch in a new git worktree. It asks you first, on the item, before anything that costs money, needs a sign-in, goes to someone else, moves hardware or can't be undone. Claude Code's permission mode still applies;
- answer with `docket add`, the only thing that reaches you;
- never pick one of the item's options for you, and close the item only if doing what you asked settles it.

Whatever it's told, docket makes sure of this: a new agent can't close docket's own alerts (docket does, once they clear), a rule, or anything written from an email (a reply, or work it led docket to propose). It can't propose a plan for an idea or settle one either. What it files is its own: filing something with another agent's key or id changes nothing of theirs, nor can it close theirs by key or change where they say their record is. When it closes another agent's item, that agent is told, and if you reopen it, it's told that another agent had closed it.

What agents wrote or named (the item, who filed it, earlier answers) is fenced off in its first message as information, with a marker those agents couldn't know. The marker also shows which words are yours, so one agent can't speak for you to the next. If you asked another agent something and it hasn't answered, that's marked as not for this one, since the other may be doing it. So is your answer to the item ("do it yourself", say), which is for the agent that filed it. A new agent is always told to do only what you asked it.

## Where it runs

In the project's folder on the machine the item came from, if that machine is always on. Otherwise, wherever an [idea](ideas.md) for that project would run: an always-on machine, then docket's clone of its repository on the server. A laptop comes last, even if the item came from it, because closing it stops its agents. It's only used when there's nothing the server can clone. docket moves on to the next machine when it's certain nothing started on one: Claude is signed out there, docket there is too old, or the machine can't be reached. If that's only for now (a laptop is asleep, a machine is out of reach), the question waits and says what for. If there's nowhere left, it says why on each machine, or where to sign in. A machine other people use (`shared = true`) takes new agents only for the projects its config gives it.

For docket's own alerts, it runs with docket's code on the machine the alert is about (a laptop too, if it's awake, but not a shared machine unless docket's project is one of its own), else on the server. If Claude is signed out there, it runs on another machine that can reach the one with the problem. Tell docket which machines those are:

```toml
[ask]
# max_running = 3             # agents working on an answer at once (separate from ideas)
# docket_project = "docket"   # the project with docket's own code

[[machine]]
name = "laptop"
mode = "push"
reaches = ["server"]          # `ssh server` works from here
```

New agents run with the `[ideas]` model and `claude_args`, and keep them when a follow-up resumes them, unless `[resume]` sets a `permission_mode` other than `auto`: then they resume in that one. `[resume] ended = false` doesn't stop a follow-up from resuming a new agent, since docket started that session, not you. Only agents at work count toward `max_running`: not one that's waiting for you in its session, or on a machine that's asleep or out of reach. One that's still starting counts, wherever it is, until it reports in or its start is given up (half an hour on a laptop).

## While you wait

- The conversation is on the item: each question says where it is (starting, working, waiting for you in its session, not delivered). The open item updates itself, part by part, without touching what you're typing or reading. **Open session** shows the whole session.
- The item's row says **Asked**, then **New answer** until you've seen it. An answer on an item that's off your docket shows at the top of the page instead. Nothing pushes your phone.
- **Only you can give a question to a second agent.** Doing something twice could do harm. So once an agent might have your question, docket never hands it to another by itself, even when it hears nothing: a lost connection, or a machine that's out of reach, doesn't prove the agent didn't get it. docket keeps track of which sessions got it, and only those can answer it.
- **Every question ends somewhere.** A new agent that stops without adding its answer is reminded once. The question says what went wrong, and offers **Try again**, when:
  - its session ended first, or stayed quiet for two hours after the reminder;
  - it couldn't get the question, or hadn't read it after half an hour;
  - it has had the question for a day, or the question hasn't reached an agent in a week.

  These waits, apart from the day and the week, start over whenever its machine is back in touch, or docket's own computer wakes up: what happened meanwhile is only then on its way. Once a question has failed, docket stops trying to deliver it. The answer still lands if it comes after all. If a question turns out to have got there late, it goes back to waiting for its answer. Your filing agent's own questions have no Try again: just ask again.
- **A folder Claude hasn't trusted yet.** Claude Code asks once per folder whether to trust it, and a new agent's first session in one waits on that question, as an [idea's](ideas.md) does. docket looks at its screen if it hasn't reported in within a minute (a laptop reports it with each sync). If the question is showing, the question you asked fails saying which folder and machine, the phone gets one push, and **Try again** answers yes in that session, which then goes on with your questions. docket never answers it unless you tap.
- **Try again starts a new session** with the conversation so far, and stops the old one, whatever it's doing. But if the agent is working on something else you asked, it isn't interrupted: it gets the question as a follow-up.
- **Idle agents are stopped.** A usage limit that stops one with nothing left to answer isn't a reason to nudge it on; your next question carries it on. Once a new agent has answered everything and been quiet for half an hour, docket has its machine stop it, but only if the session is idle there when it looks: not working, not waiting for you, not being watched, and with nothing new in its conversation for 10 minutes. One that never answered something gets a day, since it may still be working on it. After a day in which nothing happened, docket asks about any session with nothing left to answer, whatever it last heard from it. (A laptop's nights count toward that day, but docket waits until it's been back in touch for half an hour, so it would have heard of anything since.) One that's working or waiting for you there is left alone, however long it takes. A follow-up resumes a stopped agent. On a laptop, where docket can't resume it, a new session picks up the conversation.
- **A session counts as stopped only once its machine says so.** docket keeps asking until then, for up to 90 days, and starts no other session for that conversation on the same machine. While a start or resume might still bring the session up (for up to 5 minutes, if docket lost touch partway), finding nothing there doesn't count. Nor does it if one was under way when docket asked, or has begun since, however late the reply comes.
- **If an answer to something an agent filed can't reach it any more,** the item says so. That happens when docket has moved on from the agent's session, or you called off its work. Such an agent isn't offered your questions, and one already on its way to it fails.
- **What you say is all sent.** If you check a dictation first, **Send** waits until your words are in the box. What you'd typed comes first, and anything typed while they were made out goes after them. If you changed what you'd typed, your changes stay, and your words go after them.
- **You choose who gets what you say.** If you dictate a question and the agent you picked can't take it by the time it's ready, it waits on the Ideas page instead of going to another. **Try again** there sends it to whoever the item would go to by then.
- The conversation is kept apart from the item's text, so it survives the item being filed again or an alert being re-checked.

## Email

An email can be written to steer an AI, so nothing docket writes from one reaches an agent that can act, except a plan you approved or an agent took up. (For anything else that agent writes, see the last point.)

- Questions about an email reply, or about work an email proposes, go to the same locked-down agent that drafts replies. It can read the thread and a read-only copy of the project's code, and has no shell, web or mail. It can answer; it can't do anything. Use **Ask for changes** to change a reply.
- Its answers are shown as plain text (no links or formatting), and never go into another agent's prompt.
- Once you approve proposed work and its build session is running, you can also ask that session, which got the approved plan and never the email. It has to be a build docket started after you chose to build it: an agent that takes up work you only saved for later doesn't get your questions about docket's proposal. Approved or not, docket's proposal is never offered to a new agent: it names the sender and the email's subject.
- **Calling off a build.** When docket starts a build because you approved its proposal, it records that. To take back your approval, undo the choice, choose **Save for later** instead, close, stash or reopen the proposal, or save or dismiss its idea on the Ideas page. docket then stops every build it started on that approval, whatever has the idea by then, and even one that looks as if it failed. It stops them right away, and again until their machines say they're gone. Nothing resumes them or, after a usage limit, nudges them to carry on, and their old sessions can't take the work up again. (A laptop that was handed the start and hasn't said how it went is asked to stop it once it has, or after half an hour.)
  - **Nothing else is stopped:** not research, an agent's own plan, a build you start from the Ideas page with **Just build it**, or an agent of yours that took up the work. That agent only loses the idea, and its other work goes on. Only you can take back your approval: an agent that closes the proposal doesn't.
  - **Undo** of a close or a stash brings back what it put away: a build of docket's that was under way or about to start comes back as a new build (the one it stopped stays stopped), and an idea that had failed, or was saved or dismissed, comes back as it was. If an agent of yours has the idea, or you or an agent acted on it since (on the Ideas page, or with `docket idea`), it stays as it is. Undoing anything else (an unstash, a move) doesn't touch the idea; and a proposal you hadn't answered goes back to waiting for your answer, as it did before.
  - **Work that's built stays that way,** whatever you do with its proposal. Undoing the choice, or reopening the proposal, still stops its session, since an agent can say it's done and go on working. Choosing **Build it** again builds it again.
  - If docket can't record that you took your approval back, it says so, and that a build could still be running.
- If an agent proposes its own plan for email work, only that agent takes questions about the plan, since it already has what's in it. That holds even after the idea moves on, or if docket doesn't accept the plan (its session was called off, say). If nothing can reach that agent any more, nobody takes them.
- **What this doesn't cover.** docket can't follow what an agent does with what it has read. Anything else it files, adds or answers counts as its own words, like any agent's, and can reach a new agent, fenced as information. That includes an agent that has worked on what an email led to, so it's one more reason to look at a plan before you approve it.
- A question about an email alert gives the agent docket's own facts about recent checks, never the error, which could quote an email. It's told not to read docket's log for this, or check or sign in to a mailbox. For other alerts, the command it's given to read the log leaves out every line that mentions email or IMAP.
- docket never adds a link to its own pages, some of which show email, to a new agent's first message. A link an agent wrote stays in.
- Every new agent is told never to open email, docket's pages, or its database, which holds email. That part is an instruction, not a barrier: a new agent runs with your user's access (see [SECURITY.md](../SECURITY.md#asking-an-agent)).

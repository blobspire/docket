# Agent CLIs: Claude Code, Codex, OpenCode

docket works with three agent CLIs. Their sessions file to the same queue, get your answers back, and message each other with `docket send`, whichever CLI and machine each one runs on.

| | Claude Code | Codex | OpenCode |
|---|---|---|---|
| Set up by | docket's plugin | `docket init --agent` (hooks in `~/.codex/hooks.json`, a rule in `~/.codex/rules/docket.rules`) | nothing: docket uses OpenCode's background service |
| Session and its agent known from | hooks (`DOCKET_SESSION`, `CLAUDE_CODE_SESSION_ID`) | hooks (`CODEX_THREAD_ID` in its shells) | the service (`OPENCODE_SESSION_ID` in its shells) |
| Running sessions listed from | `~/.claude/sessions/` | docket's own registry, `~/.docket/sessions/`, kept by its hooks | the service's recent sessions (12 hours, or running) |
| Answer to a busy session | at its next tool call (hook context) | at its next tool call (hook context), or as it stops (the stop is blocked with the answer, which Codex carries on with) | before its next model call (a synthetic message) |
| Answer to an idle session | a background waiter wakes it; else typed into its tmux pane | typed into its tmux pane (outside tmux, it waits for the session's next turn) | the service starts it with the answer |
| Answer to an ended session | resumed in tmux (`claude --resume`) | resumed in tmux (`codex resume`) | waits in the service until the session runs again |
| Instructions | docket's block in `~/.claude/CLAUDE.md`, and the skill | docket's block in `~/.codex/AGENTS.md` (left out when that file already tells Codex about docket); the skill if you link it into `~/.codex/skills` | reads `~/.claude/CLAUDE.md` when it has no `AGENTS.md` of its own |

What is left out on purpose:
- **`codex exec` jobs** (run by a script or another agent, without a terminal) are not tracked or reached: their hooks record nothing. They can still file with `docket ask`.
- **OpenCode on its own server** (`--standalone`, as the offload skill runs it in its sandbox) is out of docket's sight: docket reads only the background service a person's OpenCode uses.
- docket starts new sessions (for ideas and leads) only with Claude Code.

## Codex's hook trust

Codex runs only hooks you have trusted. The first time you start `codex` after `docket init --agent`, it lists docket's hooks for review: trust them, or Codex sessions won't register with docket or take answers. A session docket resumes in tmux before then would stop at that review. Codex asks again only if the hooks change (a different path to docket, say).

## Codex's sandbox

In `workspace-write`, Codex's default, commands can write only to the workspace, so `docket ask` couldn't reach docket's spool. docket's rule lets exactly the filing and messaging commands run outside the sandbox (`ask`, `review`, `task`, `issue`, `fyi`, `propose`, `progress`, `add`, `done`, `idea`, `job`, `send`); nothing else of docket's, and nothing else at all. Check it with:

```sh
codex execpolicy check --rules ~/.codex/rules/docket.rules docket send tealab:lead "hi"
```

On a machine where Codex runs only unattended jobs, `docket init --agent --no-codex` leaves Codex alone. `docket uninstall` takes docket's hooks and rule out again; your own hooks in `hooks.json` stay, and the file as it was before docket's first change is backed up next to it.

## Adding another CLI

Nothing on the server is specific to one CLI: it sees **spool records** (one JSON object per line in `~/.docket/spool/`) and a few remote commands. To add another, get its events into the spool and its answers out of the mailbox.

### Filing works already

Any agent that can run a shell command can file:

```sh
docket ask "Deploy to production?" --options "deploy|wait" --recommend deploy
docket task "Rotate the API key" --blocks "nightly sync"
docket review "New dashboard" --evidence shot.png
```

Set `DOCKET_SESSION` (a stable id for the conversation) and `DOCKET_AGENT` (the CLI's name) in the agent's environment, so items are attributed and answers routed back.

### Capturing what agents don't file

Map the CLI's lifecycle events to these record `event` names. Write them with `docket hook <Event> --agent <name>` (JSON payload on stdin), or append records directly:

| docket event | When | Payload fields the server uses |
|---|---|---|
| `SessionStart` | a conversation starts or resumes | `session_id`, `cwd`, `source` |
| `UserPromptSubmit` | the human sends a message | `session_id`, `prompt` |
| `PermissionRequest` | a tool call is waiting for permission | `session_id`, `tool_name`, `tool_input` |
| `Notification` | the agent needs the human | `session_id`, `notification_type` (`permission_prompt`, `idle_prompt`, `agent_needs_input`), `message` |
| `PermissionDenied` | a safety layer refused an action | `session_id`, `tool_name`, `tool_input`, `reason` |
| `Stop` | the agent finished a turn | `session_id`, `last_assistant_message` |
| `StopFailure` | a turn failed (auth, billing, rate limit) | `session_id`, `error` |
| `SessionEnd` | the conversation ended | `session_id`, `reason` |

The record envelope is defined in `internal/record`: `v`, `id` (a ULID), `ts`, `machine`, `agent`, `event`, `session_id`, `cwd` and `payload`.

### Delivering answers

Answers and messages land in `~/.docket/mailbox/inbox/<session_id>/<delivery>.json` as `{"id", "item_id", "session_id", "nonce", "text", "quiet"}`. An integration:
1. **Claims** a delivery by renaming it into `mailbox/claimed/<session_id>/`. A rename is atomic, so exactly one claimer wins.
2. **Injects** its `text` into the conversation: at the next tool call, at the next prompt, or by waking an idle session (never for a `quiet` one).
3. **Confirms** by appending a `docket.receipt` record with `{"nonce": ...}`.

`internal/hook` (Claude Code, Codex) and `hook.DeliverOpenCode` are the reference implementations. A CLI in tmux with no hooks at all can still be typed into (`docket session send`) when its pane is idle, nobody is attached and its input line is empty; `internal/sessions` knows Claude Code's and Codex's prompts.

### Session state

`docket sessions --json` reports this machine's running sessions to the server: `agent`, `session_id`, `cwd`, `status` (`busy`, `idle` or `waiting`), `tmux` and `name`. A CLI with no registry of its own can keep one in `~/.docket/sessions/` (`sessions.Register`).

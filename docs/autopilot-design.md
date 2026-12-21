# Autopilot: plan, digest and undo — design

Date: 2026-12-11. Status: **built** (plan, digest, checkpoints and Undo; usage pause and resume is
left for later). Mockups: [design/autopilot.html](design/autopilot.html),
[design/phone-autopilot.html](design/phone-autopilot.html). Builds on the autonomy modes
from the approval gate (`internal/orch/gate.go`).

## What the mockup asks for

1. **Plan**: a titled list of steps ("Billing revamp, 3 / 7"), each with its session and a
   state (done, in progress for 1 h 48 m, needs you, not started). You can paste or edit it.
2. **While you were away**: since autopilot started, counts (prompts answered, sessions
   finished, restarts, needs you) and an activity list ("07:38 Answered api-1: Allow · Edit
   billing.test.ts · per plan step 4 — Undo").
3. **Undo** on an automatic answer to a CLI prompt.
4. **Run window**: running for 8 h 32 m, until you stop it; **Stop autopilot** (sessions keep
   running, Brine goes back to Assist).
5. **Usage limit**: at 100 %, pause everything and resume when it resets.

Before this, Autopilot was only a mode: the gate stopped asking except for the hard limits, and
the Brine agent drove sessions by reading screens and typing (`read_output`, `send_input`).
There was no plan, no record of what counted as an "answer", and nothing to undo.

## Decisions

- **A. Undo:** yes. Undo restores the session's **files** to the checkpoint taken before an
  automatic answer, and the UI says plainly that commands that already ran (installs,
  migrations, pushes) are not undone. Only the latest answer in a session can be undone.
- **B. Plan:** in Autopilot the agent may replace the whole plan by itself (audited). In Ask me
  and Assist, replacing the plan waits for the user's approval through the usual approval
  flow. Marking steps (`update_step`) is always allowed, in every mode, and audited.
- **C. Assist:** answers in Assist (and Ask me) are recorded in the audit log and the digest
  too, but **without** a checkpoint, so they have no Undo.

## How it works

### 1. Plan (stored by Brine, written by the agent or by you)

- Store: `plans` (id, title, created, active) and `plan_steps` (plan, position, text,
  session, state `todo | doing | blocked | done`, note, updated). One active plan at a time;
  at most 50 steps, titles 120 characters, steps and notes 300. A step's `updated` is when it
  got its state ("in progress · 1 h 48 m").
- MCP tools: `get_plan`, `set_plan(title, steps[])`, `update_step(step, state?, session?,
note?)`. `send_input`, `create_session` and `publish_branch` take an optional `step`: the
  plan step the action is for.
- Gate: reading is free. `set_plan` is a `RiskChange` action: it asks in Ask me and Assist and
  is free in Autopilot (decision B); the approval card lists the new steps. `update_step` never
  asks. Both are audited with kind `plan`.
- Text from the agent (title, steps, notes) is cut to one printable line without control or
  bidi characters, and shown as text only.
- API: `GET /api/v1/plan`, `PUT /api/v1/plan` (Paste and Edit; a step that names the number it
  had keeps its state), `PATCH /api/v1/plan/steps/{n}`, `DELETE /api/v1/plan`. The user needs
  no approval; each change is audited. View-only devices are refused (403).
- UI: the Plan panel on the right of Ask Brine (above the conversation on narrower screens),
  with Paste (lines become steps, bullets and numbers dropped, a `# heading` becomes the title)
  and Edit (rename, reorder, add, remove).
- The agent's instructions (and the MCP server instructions) tell it to keep the plan current
  and to name the step in what it does.

### 2. Activity and digest (from the audit log)

- Autopilot's run window is stored (`agent.autopilot_since`, `agent.autopilot_until`). Turning
  Autopilot on opens it; **Stop autopilot** sets the mode to Assist and closes it.
- Audit entries carry an optional `kind` (`answer`, `start`, `stop`, `publish`, `plan`, `undo`),
  `step`, session, checkpoint, prompt and answer. A `send_input` to a session whose attention
  was `waiting` is recorded as an **answer** (decision C: in every mode), with the prompt's
  first line: what the CLI's hooks say it asks permission for, else the question on its screen.
- The digest (`GET /api/v1/agent/digest`) is a query over the window (while Autopilot runs: since
  it started; otherwise the last 24 hours): counts (prompts answered, sessions finished,
  published, needs you = pending approvals) and the latest 50 lines, with Undo where it applies.
  Brine has no restart action, so the mockup's "restarts" count is "published" instead.
- The prompt line comes from a container, so it is untrusted: one printable line of at most 120
  characters, shown as text. It never goes into push notifications; those keep carrying only
  the session name, the tool name and a link (a `set_plan` approval pushes "replace the plan").

### 3. Undo: what it can honestly do

An answered prompt has already run: "Allow · run migrations" cannot be taken back. What
Brine restores is the **files in the session's workspace**.

- Before Brine sends an automatic answer in Autopilot, it takes a **checkpoint** inside the
  session's container (`Backend.Exec`, never host git): like `git stash create`, but with a
  separate index so untracked files are kept and the CLI's staging is left alone; the commit is
  kept from garbage collection by `refs/brine/checkpoint`. Its id and the HEAD go on the audit
  entry. A failed checkpoint does not block the answer; it only means no Undo.
- **Undo** (`POST /api/v1/audit/{id}/undo`) presses Escape in the CLI (interrupts it), then,
  inside the container, resets HEAD and tracked files to the checkpoint, removes files created
  since, and writes back the files that were untracked then. Ignored files (dependencies, build
  output) are left alone. It records an `undo` audit entry and tells the agent: the result of
  its next tool call starts with a note about it.
- The UI asks first and says what Undo does: "Puts the session's files back as they were before
  this answer, and interrupts its CLI. Commands that already ran (installs, migrations, pushes)
  are not undone."
- Undo is offered only for the latest answer in a session (older ones would throw away later
  work), only once, and only while the session is running. View-only devices never see it, and
  the route refuses them.

### 4. Hard limits (unchanged)

Always ask, in every mode: `host_exec`, pushing to the default branch (unless the project
allows it), force pushes, permanent deletion. The mockup's "needs you: host database" step is
exactly this: the agent marks it **blocked** in the plan, with the approval card.

### 5. Usage limit pause and resume (later)

Brine's own chat does more by now: it recognizes the limit and asks which other connected
account to go on with (`internal/chat/limit.go`, `handoff.go`). What follows is about the
coding sessions.

Brine has no reliable usage number for the CLIs' subscriptions. A first version could watch
the sessions' screens for each CLI's "limit reached" message, pause, and retry at the time
the message gives. That depends on the CLIs' wording, so it is left for a separate proposal.

## Build order

1. Plan: store, MCP tools, API, Plan panel, gate rules, tests. **Done.**
2. Digest: audit kinds, the answer detection, the "While you were away" card, Stop autopilot.
   **Done.**
3. Checkpoints and Undo. **Done.**
4. Usage pause and resume (separate proposal).

Tests: Go tests for the plan store, the MCP tools and the gate rules per mode, the digest,
checkpoint and restore (the scripts run for real on a scratch repository), the API with its
audit entries and the view-only refusals; vitest for the UI's plan and digest logic.

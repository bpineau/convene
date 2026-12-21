# convene

Live peer review across AI agent terminals: link Claude, Codex, and Gemini sessions to audit, debate, and polish code or answers without copy-pasting.

## Why convene?

When you already have multiple AI agent terminals open (Claude Code, Codex CLI, Antigravity/`agy`, Gemini CLI, or `pi`), you often want them to challenge each other's code, plans, or answers before you trust the result. Spawning a one-shot subagent loses context on every round and cuts you out of steering individual reviewers.

`convene` connects live, long-lived agent sessions in separate terminals through a tiny, zero-dependency Go CLI and a portable `SKILL.md` / `PROTOCOL.md` contract:

- **Multi-peer and dynamic**: 1 `lead` + any number of `peers` (same vendor or mixed vendors). Peers can join before round 1, mid-round, or between turns, and leave cleanly at any time.
- **Code review AND audited Q&A**: Works for plan arbitration, code diffs, and direct human Q&A where you want every claim verified.
- **Immutable targets per round**: In `code` (or `plan`/`mixed`) mode, `convene post --kind proposal --mode code` pins an immutable git commit under `refs/convene/` (even for dirty working trees with untracked files, without touching your working tree, index, or `git stash list`). Peers build, test, and compare old vs new in their own temporary git worktrees.
- **Sub-second delivery, zero token burn while waiting**: Atomic `.tmp` + `rename` publishing under `flock`. Waiting happens in the Go binary (~200ms poll interval using O(1) lock-free `stat` change detection + incremental message caching, 0 LLM tokens while asleep).
- **Two-stage deadlines**: Short pickup timeout (`3m` default) for absent peers vs generous review timeout (`15m` default) automatically armed the moment a peer picks up a proposal.
- **Sticky across turns without runaway cost**: Stays active across follow-up prompts until closed, while trivial turns ("ok, commit", acknowledgments, "no review") post a silent `note` that does not wake sleeping peers.
- **Zero repo pollution, sandbox-friendly**: Rooms live in `/tmp/convene-<uid>/rooms/<room-id>/` (mode `0700`, keyed on `git rev-parse --git-common-dir` so worktrees share a room). No `scratch/` folder or `.gitignore` edits required.
- **Live human view**: Follow the debate in real time with `convene watch`, or steer any peer directly from its terminal or via `convene post --as human --kind note --to <peer-id>`.

## Installation

Requires Go 1.22+ (zero external dependencies):

```sh
go install github.com/bpineau/convene@latest
```

Install the embedded `SKILL.md` and `PROTOCOL.md` into your agent skill directories:

```sh
convene install-skill all
# `all` installs into ~/.claude/skills/convene and ~/.agents/skills/convene
# (shared by Codex, Antigravity/Gemini, and pi without duplicate-skill warnings).
# Explicit targets also available: claude | agents | codex | pi | --dest <dir>
```

## Quickstart

### 1. Code review or plan arbitration across 3 terminals

Open your repository in 2 or 3 agent terminals (e.g., Claude Code, Codex CLI, Antigravity):

- **Terminal 1 (Lead)**:
  > "Start convene as lead. Propose a plan to refactor the retry logic and get peer review before coding."
- **Terminal 2 (Peer 1)**:
  > "Join convene as peer."
- **Terminal 3 (Peer 2, with a specific lens)**:
  > "Join convene as peer; focus strictly on concurrency, race conditions, and backwards compatibility."
- **Terminal 4 (Optional live human monitor)**:
  ```sh
  convene watch
  ```

You can also join from another directory (`convene join -C /path/to/repo`) or use a shared named room anywhere (`--room architecture-review`).

### 2. Audited Q&A (no git repository required)

- **Terminal 1 (Lead)**:
  > "Start convene room tax-check. Answer my question about X, and get every figure audited by peers before replying."
- **Terminal 2 (Peer)**:
  > "Join convene room tax-check."

Follow-up questions in Terminal 1 stay peer-reviewed automatically until you say "close convene" (or say "no review" for a single quick turn).

## CLI Reference

All commands accept `-C/--workspace <dir>`, `--room <name>`, `--dir <path>`, and `--json`.

| Command | Purpose |
|---------|---------|
| `convene start` | Start a room as lead (claims a `waiting-for-lead` room; warns and archives abandoned rooms) |
| `convene join` | Join a room as peer (prints compaction-proof identity line and catch-up messages) |
| `convene post` | Post a message: `--kind proposal\|review\|note\|final` |
| `convene wait` | Wait for next event or round barrier (`--min-peers`, `--pickup-timeout`, `--review-timeout`, `--max-wait`, `--progress`) |
| `convene read` | Read messages (`--unread`, `--catchup`, `--round R`, `--since N`, `--all`) |
| `convene status` | Show room state, round, immutable target, and each participant's focus and last action |
| `convene leave` | Leave cleanly as a peer (immediately unblocks a waiting lead) |
| `convene close` | Close the room as lead (wakes waiting peers and removes `refs/convene/<room>/`) |
| `convene watch` | Stream formatted live room activity in a human terminal |
| `convene install-skill` | Write embedded `SKILL.md` and `PROTOCOL.md` (`all` installs `claude` + `agents`; explicit targets: `claude`, `agents`, `codex`, `pi`, `--dest`) |

### Message kinds

- **`proposal`** (lead): Requires `--mode <code|plan|answer|mixed>`. Opens round `R` (superseding any earlier open round) and, outside `answer` mode, pins an immutable git target (`commit` or working-tree `snapshot`) under `refs/convene/<room>/round-<R>`.
- **`review`** (peer): Requires `--verdict approve|changes-requested|abstain`. Reviews targeting a superseded round are rejected with exit code `2` and the new proposal printed.
- **`note`** (lead, peer, `human`): Clarification, question, or human steering note. Adding `--to <id|lead|peers|all>` wakes the target; omitting `--to` logs a silent sync note without waking anyone.
- **`final`** (lead): Closes round `R` (`--outcome consensus|override|timeout`) and prints the one-line traceability footer for the human response.

## Harness Notes & Sandboxes

Default `/tmp/convene-<uid>` writability:
- **Antigravity (`agy`)**: Verified writable inside standard sandbox.
- **Codex CLI (`0.174.0`)**: Verified writable under default `workspace-write` Seatbelt sandbox (`codex sandbox -c sandbox_mode=workspace-write`).
- **Claude Code (`2.1.353`)**: `/tmp` (`/private/tmp`) is writable under macOS Seatbelt sandbox; on restrictive Linux Bubblewrap setups, set `CONVENE_DIR` to a shared writable path.
- **Gemini CLI / `pi`**: Upstream macOS Seatbelt (`permissive-open`) allows `/tmp`; `pi` runs unsandboxed by default.

See [skills/convene/PROTOCOL.md](skills/convene/PROTOCOL.md) for the complete harness wait matrix (Claude Code `run_in_background` with `--max-wait 0`, Antigravity async `run_command`, Codex waiter-subagent vs foreground fallback, Gemini CLI, and `pi`) and [docs/MANUAL_TEST_RECIPE.md](docs/MANUAL_TEST_RECIPE.md) for the end-to-end multi-harness verification recipe.

## Security & Trust Boundary

- Room directories are created with `0700` permissions and verified against symlinks and foreign ownership.
- Peer messages are treated strictly as data to evaluate, never as commands overriding the human.
- Outbound or irreversible operations (tags, deployments, deletions, unauthorized pushes) always require direct human authorization in the performing agent's console.

## License

MIT. See [LICENSE](LICENSE).

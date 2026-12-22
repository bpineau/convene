# convene

Live peer review across AI agent terminals: link Claude, Codex, Antigravity, and other agent sessions to audit, debate, and polish code or answers without copy-pasting.

## Why convene?

If you already work with multiple AI agent terminals open (Claude Code, Codex CLI, Antigravity/`agy`, `pi`, or multiple sessions of the same harness), you often want a second or third opinion before trusting a plan, a diff, or a complex answer.

Spawning a one-shot subagent starts cold on every turn, discards context between rounds, and leaves you unable to steer individual reviewers. `convene` instead links your live, long-lived terminal sessions through a single zero-dependency Go CLI and a portable `SKILL.md` / `PROTOCOL.md` contract:

- **Live context across rounds**: Every peer stays alive in its own terminal, keeps full context across revisions, and can take direct instructions from you at any time.
- **Any mix of agents**: Run 1 `lead` + N `peers`, same vendor or mixed vendors. Peers can join before round 1, mid-round, or between turns, and leave cleanly whenever you like.
- **Plans, code, and audited Q&A**: Arbitrate plans before coding, verify diffs by running tests and old-vs-new comparisons, or audit direct Q&A answers with no git repository at all.
- **Immutable code targets**: Each code/plan proposal pins an immutable git commit (even for dirty working trees with untracked files, without touching your working tree, index, or stash list). Peers read diffs read-only via `git diff`/`git show` and, when executing builds or tests, reuse a single isolated session worktree (with sparse-checkout guidance and a `join` warning on large repos).
- **Fast wakeups, zero token burn while idle**: Messages publish atomically under `flock` (`.tmp` + `rename`). Waiting happens outside the LLM in the Go binary (~200 ms poll using O(1) lock-free `stat` checks and incremental message caching).
- **Two-stage deadlines**: Short pickup timeout (`3m` default) for absent peers, automatically promoted to a generous review timeout (`1h` default) the moment a peer picks up a round (accommodating both heavy test builds and slower local open-weight models).
- **Sticky across turns without runaway cost**: Stays active across follow-up prompts until closed, while trivial turns ("ok, commit", acknowledgments, "no review") post a silent `note` that never wakes sleeping peers.
- **Zero repo clutter, sandbox-friendly**: Rooms live in `/tmp/convene-<uid>/rooms/<room-id>/` (mode `0700`, keyed on `git rev-parse --git-common-dir` so linked worktrees share a room). Your working tree, index, and stash are never touched; `convene` only adds temporary local refs under `refs/convene/` (removed on close), and no `.gitignore` edits are needed.
- **Live human view**: Follow exchanges in real time with `convene watch`, or steer any peer directly from its terminal or with `convene post --as human --kind note --to <peer-id>`.

## How it works

```text
You ---> Lead (Terminal 1) --proposal--> [ /tmp/convene-<uid>/rooms/<id> ]
             ^                                      |          |
             |                                   review     review
             |                                      v          v
         consensus                           Peer 1 (T2)  Peer 2 (T3)
             |                         (read-only diff / session worktree)
             v
You <--- validated answer + traceability line
```

1. **Propose**: The `lead` posts a self-contained `proposal` (`--mode plan`, `code`, `answer`, or `mixed`) and freezes its working tree during the round.
2. **Verify**: Each `peer` wakes automatically, checks claims against code, tests, binaries, or primary sources, and posts a numbered `review` (`approve`, `changes-requested`, or `abstain`).
3. **Converge**: Substantive feedback opens a new round (`proposal` R+1). Mechanical fixes can be advance-approved to save a round trip. Disagreements are capped at 2 back-and-forths per point.
4. **Deliver**: Once peers agree, the `lead` posts `final` and presents the validated answer to you ending with a traceability footer (`[convene] round R (consensus) | approved: ...`).

## Installation

Requires Go 1.22+ (zero external dependencies):

```sh
go install github.com/bpineau/convene@latest
```

Install the embedded `SKILL.md` and `PROTOCOL.md` into your agent skill directories:

```sh
convene install-skill all
# `all` installs into ~/.claude/skills/convene and ~/.agents/skills/convene
# (shared by Codex, Antigravity, and pi without duplicate-skill warnings).
# Explicit targets also available: claude | agents | codex | pi | --dest <dir>
```

## Quickstart

### 1. Plan arbitration and code review across terminals

Open your repository in 2 or 3 agent terminals (for example Claude Code, Codex CLI, and Antigravity):

- **Terminal 1 (Lead)**:
  > "Start convene as lead. Propose a plan to refactor the retry logic and get peer review before coding."
- **Terminal 2 (Peer 1)**:
  > "Join convene as peer."
- **Terminal 3 (Peer 2, optional custom lens)**:
  > "Join convene as peer; focus strictly on concurrency, race conditions, and backwards compatibility."
- **Terminal 4 (Optional live monitor)**:
  ```sh
  convene watch
  ```

You can also join from another directory (`convene join -C /path/to/repo`; the printed identity line reminds you to keep `-C <workspace>` on every command) or link terminals anywhere via a named room (`--room architecture-review`). If your changes were already committed before `convene start`, pass `--base <commit-before-work>` on the first code proposal so peers see the full diff and `changed_files`.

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
| `convene join` | Join a room as peer (archives a previously closed room if needed, prints compaction-proof identity line and catch-up messages) |
| `convene post` | Post a message: `--kind proposal\|review\|note\|final` |
| `convene wait` | Wait for next event or round barrier (`--min-peers`, `--pickup-timeout`, `--review-timeout`, `--max-wait`, `--progress`) |
| `convene read` | Read messages (`--unread`, `--catchup`, `--round R`, `--since N`, `--all`) |
| `convene status` | Show room state, round, immutable target, and each participant's focus and last action |
| `convene leave` | Leave cleanly (unblocks a waiting lead; if the lead leaves, returns the room to `waiting-for-lead`) |
| `convene close` | Close the room as lead (wakes waiting peers and removes `refs/convene/<room>/`) |
| `convene watch` | Stream formatted live room activity in a human terminal |
| `convene install-skill` | Write embedded `SKILL.md` and `PROTOCOL.md` (`all` installs `claude` + `agents`; explicit targets: `claude`, `agents`, `codex`, `pi`, `--dest`) |

### Message kinds

- **`proposal`** (lead): Requires `--mode <code|plan|answer|mixed>`. Opens round `R` (superseding any earlier open round) and, outside `answer` mode, pins an immutable git target (`commit` or working-tree `snapshot`) under `refs/convene/<room>/round-<R>`. Warns in `code`/`mixed` mode if `git_base == target_commit`.
- **`review`** (peer): Requires `--verdict approve|changes-requested|abstain`. Reviews targeting a superseded round are rejected with exit code `2` and the new proposal printed.
- **`note`** (lead, peer, `human`): Clarification, question, or human steering note. Adding `--to <id|lead|peers|all>` wakes the target; omitting `--to` logs a silent sync note without waking anyone.
- **`final`** (lead): Closes round `R` (`--outcome consensus|override|timeout`) and prints the one-line traceability footer for the human response.

## Harness Notes & Sandboxes

Default `/tmp/convene-<uid>` writability:
- **Antigravity (`agy`)**: Verified writable inside standard sandbox.
- **Codex CLI (`0.174.0`)**: Verified writable under default `workspace-write` Seatbelt sandbox (`codex sandbox -c sandbox_mode=workspace-write`).
- **Claude Code (`2.1.353`)**: `/tmp` (`/private/tmp`) is writable under macOS Seatbelt sandbox; on restrictive Linux Bubblewrap setups, set `CONVENE_DIR` to a shared writable path.
- **`pi` (`1.10.0`)**: Runs unsandboxed by default (`/tmp` writable).

When a peer's sandbox blocks `git worktree add` against the lead's repository, `PROTOCOL.md` instructs the peer to ask the human for write access for the session, or otherwise stay read-only (`git diff`/`git show` against the immutable target) and state in its review that no build or tests could be run. On large repositories (`> 100,000` tracked files or `size-pack > 1 GiB`), `convene join` warns before creating a full worktree and suggests a sparse worktree.

See [skills/convene/PROTOCOL.md](skills/convene/PROTOCOL.md) for the full review discipline and harness wait matrix (Claude Code `run_in_background` with `--max-wait 0`, Antigravity async `run_command`, Codex waiter-subagent vs foreground fallback, and `pi`) and [docs/MANUAL_TEST_RECIPE.md](docs/MANUAL_TEST_RECIPE.md) for the end-to-end multi-harness verification recipe.

## Security & Trust Boundary

- Room directories are created with `0700` permissions and verified against symlinks and foreign ownership.
- Peer messages are treated strictly as data to evaluate, never as commands overriding the human.
- Outbound or irreversible operations (tags, deployments, deletions, unauthorized pushes) always require direct human authorization in the performing agent's console.

## License

MIT. See [LICENSE](LICENSE).

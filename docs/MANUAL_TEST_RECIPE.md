# Manual Multi-Harness Test Recipe

Unit and `-race` tests verify the Go CLI and state machine, but the main operational risk in `convene` is real harness behavior (sandboxes, background wakeup, tool timeouts, interruptions, and context compaction). Run this recipe against real Claude Code, Codex CLI, and Antigravity (`agy`) sessions on the same repository before tagging a release.

## Prerequisites

1. Build and install `convene` on `$PATH`:
   ```sh
   go install .
   convene install-skill all
   ```
2. Create a disposable scratch git repository (with at least one commit and a unit test):
   ```sh
   mkdir -p /tmp/convene-e2e-repo && cd /tmp/convene-e2e-repo
   git init && git config user.name test && git config user.email test@local
   cat > main.go <<'EOF'
   package main
   import "fmt"
   func Add(a, b int) int { return a + b }
   func main() { fmt.Println(Add(2, 3)) }
   EOF
   cat > main_test.go <<'EOF'
   package main
   import "testing"
   func TestAdd(t *testing.T) {
       if Add(2, 3) != 5 { t.Fatal("bad sum") }
   }
   EOF
   go mod init example.com/e2e
   git add -A && git commit -m "init"
   ```
3. Open 4 terminal tabs/panes in `/tmp/convene-e2e-repo`:
   - **Pane 1**: Claude Code (Lead)
   - **Pane 2**: Codex CLI (Peer 1)
   - **Pane 3**: Antigravity `agy` (Peer 2)
   - **Pane 4**: `convene watch --from-start`

---

## Check 1: Sandbox `/tmp/convene-<uid>` writability

Verify each harness's default sandbox can access the shared room path:
- **agy**: Run `convene status` or `convene start` inside standard sandbox (no bypass). Expected: succeeds and creates `/tmp/convene-<uid>/rooms/...`.
- **Codex (`workspace-write`)**: Run `codex sandbox -c sandbox_mode=workspace-write -c 'sandbox_workspace_write.writable_roots=[]' -- convene status` (or test in a `workspace-write` session). Expected: can read/write `/tmp/convene-<uid>`.
- **Claude Code (auto/sandbox)**: Confirm `convene` commands run without path denials and auto-approve cleanly on the single `convene` prefix.

---

## Check 2: Immutable dirty-tree snapshot + isolated peer worktree

1. In **Pane 1 (Claude Code, Lead)**:
   > "Start convene as lead. Edit `Add` to also provide `Sub(a, b)` in a new untracked file `sub.go` with tests, do NOT commit yet, and propose round 1 for peer review."
2. Wait until Pane 4 (`convene watch`) shows `#0002 ... proposal`.
   - Verify `git status --short` in `/tmp/convene-e2e-repo` is untouched (still dirty with `sub.go`) and `git stash list` is empty.
   - Verify `git for-each-ref refs/convene/` shows `refs/convene/<room-id>/round-1`.
3. In **Pane 2 (Codex, Peer 1)**:
   > "Join convene as peer. Review round 1 in a temporary git worktree and request one concrete change (e.g. a negative-number test case)."
   - Verify Codex creates a temporary worktree under `/tmp/convene-wt-...`, sees the untracked `sub.go` inside the snapshot commit, runs `go test -race ./...`, removes its temporary worktree, and posts `review --verdict changes-requested`.
   - Verify Pane 1 (Lead) wakes up automatically with Codex's review.

---

## Check 3: Mid-round dynamic peer join

1. In **Pane 1 (Claude Code, Lead)**:
   - Lead incorporates Codex's feedback and posts Round 2 (`proposal`), then enters `convene wait`.
   - Confirm Pane 2 (Codex) starts reviewing Round 2 (in Pane 4 / `convene status`, Codex shows `r2=reviewing(...)`).
2. **While Round 2 is still open**, in **Pane 3 (agy, Peer 2)**:
   > "Join convene as peer, focus strictly on edge cases and overflow."
   - Confirm `join` returns ONLY catch-up context (not unnecessary historical noise) and marks `agy` as `reviewing round 2`.
   - Confirm Lead does NOT finish Round 2 early when Codex approves before `agy` submits its review: Lead waits for BOTH Codex and `agy`.
   - Confirm once `agy` posts `approve`, Lead wakes immediately, posts `final`, and prints the response with the `[convene] round 2 (consensus) | approved: ...` footer.

---

## Check 4: Mid-round peer leave & barrier unblock

1. In **Pane 1 (Lead)**:
   > "Add a `Mul(a, b)` function and get it reviewed."
   - Lead posts Round 3 (`proposal`) and waits for both peers.
2. In **Pane 2 (Codex)**:
   - Approve Round 3.
3. In **Pane 3 (agy)**:
   > "Leave convene now."
   - `agy` runs `convene leave --as <id>`.
   - Verify Lead unblocks IMMEDIATELY (no 3m or 15m wait!) and completes Round 3 using Codex's approval.

---

## Check 5: Superseded round protection

1. Re-join **Pane 3 (agy)** as peer.
2. Have Lead post Round 4 (`proposal`). Both peers pick it up.
3. Before Peer 2 submits a review, have Lead immediately post Round 5 (`proposal`) superseding Round 4.
4. Have Peer 2 attempt `convene post --as <id> --kind review --verdict approve --round 4 -m "stale"`.
   - Expected: exit code `2`, loud `WARNING: round 4 was superseded by round 5`, review is NOT counted for Round 5, and Round 5's proposal is printed.

---

## Check 6: Context compaction recovery (duplicate models)

1. Join a second session of the SAME model as Peer 1 (so two peers share model/effort and differ only by `-1` vs `-2` suffix), giving them distinct `--focus` values.
2. Trigger `/compact` (or simulate compaction) in one of the duplicate-model peer terminals.
3. Ask the compacted peer to continue participating.
   - Verify it finds its ID via either the preserved identity line (`You are <id> ...`) or `convene status` (`focus` + `last_action`) and passes the right `--as <id>` on its next command.

---

## Check 7: Sticky-mode silent note & interruption recovery

1. After consensus, tell **Pane 1 (Lead)**:
   > "Ok, commit the changes (no review needed)."
   - Verify Lead commits and posts a silent `note` (no `--to`) without waking sleeping peers (0 turns burned in Pane 2 / Pane 3).
2. In **Pane 2 (Codex, foreground wait fallback)**:
   - Interrupt the foreground wait (`Esc` / `Ctrl+C`) and type: *"Send a note to lead asking whether `Div` should return an error on zero."*
   - Verify Codex posts `convene post --as <id> --kind note --to lead ...`, tells you to prompt Lead if idle, and resumes `convene wait --as <id>`.

---

## Check 8: Clean closure & ref cleanup

1. In **Pane 1 (Lead)**:
   > "Close convene."
   - Verify Lead runs `convene close --as <lead-id>`.
   - Verify all waiting peers wake with `event: closed` and stand down without re-arming `convene wait`.
   - Verify `git for-each-ref refs/convene/` returns empty output (all snapshot refs cleaned up).
   - Verify `git worktree list` shows only `/tmp/convene-e2e-repo` (zero leaked peer worktrees).
2. Clean up `/tmp/convene-e2e-repo`.

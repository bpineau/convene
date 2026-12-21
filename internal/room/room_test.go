package room

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bpineau/convene/internal/msg"
)

func TestDefaultBaseDirUsesHardcodedTmpOnUnix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix-only check")
	}
	t.Setenv("CONVENE_DIR", "")
	t.Setenv("TMPDIR", "/var/folders/fake-per-session/T")
	got := DefaultBaseDir()
	if !strings.HasPrefix(got, "/tmp/convene-") {
		t.Fatalf("DefaultBaseDir() = %q, want prefix /tmp/convene- (must ignore TMPDIR)", got)
	}
}

func TestResolveSharesRoomAcrossGitWorktrees(t *testing.T) {
	t.Setenv("CONVENE_DIR", t.TempDir())
	repo := t.TempDir()
	runCmd(t, repo, "git", "init")
	runCmd(t, repo, "git", "config", "user.name", "Test")
	runCmd(t, repo, "git", "config", "user.email", "test@local")
	if err := os.WriteFile(filepath.Join(repo, "f.txt"), []byte("hi\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runCmd(t, repo, "git", "add", "-A")
	runCmd(t, repo, "git", "commit", "-m", "init")

	wt := filepath.Join(t.TempDir(), "wt-peer")
	runCmd(t, repo, "git", "worktree", "add", "--detach", wt, "HEAD")
	defer func() {
		_ = exec.Command("git", "-C", repo, "worktree", "remove", "--force", wt).Run()
	}()

	rMain, err := Resolve(LocateOpts{Workspace: repo})
	if err != nil {
		t.Fatal(err)
	}
	rWT, err := Resolve(LocateOpts{Workspace: wt})
	if err != nil {
		t.Fatal(err)
	}
	if rMain.Loc.RoomID != rWT.Loc.RoomID || rMain.Loc.RoomDir != rWT.Loc.RoomDir {
		t.Fatalf("worktrees resolved to different rooms: main=%+v wt=%+v", rMain.Loc, rWT.Loc)
	}
}

func TestAllocateIDOptionalEffortAndDeduplication(t *testing.T) {
	var peers []Peer
	id1 := allocateID(peers, "claude", "claude-opus-4.6", "")
	if id1 != "claude-opus-4-6-1" {
		t.Fatalf("id1 = %q, want claude-opus-4-6-1", id1)
	}
	peers = append(peers, Peer{ID: id1})
	id2 := allocateID(peers, "claude", "claude-opus-4.6", "")
	if id2 != "claude-opus-4-6-2" {
		t.Fatalf("id2 = %q, want claude-opus-4-6-2", id2)
	}
	id3 := allocateID(peers, "codex", "gpt-5.4", "xhigh")
	if id3 != "codex-gpt-5-4-xhigh-1" {
		t.Fatalf("id3 = %q, want codex-gpt-5-4-xhigh-1", id3)
	}
}

func TestEarlyPeerJoinThenLeadClaimsRoom(t *testing.T) {
	r := newTestRoom(t)
	joinRes, err := r.Join(JoinOpts{Model: "gpt-5.4", Focus: "edge cases"})
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	if !joinRes.CreatedWaiting || joinRes.Meta.Status != StatusWaitingForLead {
		t.Fatalf("expected waiting-for-lead room, got %+v", joinRes.Meta)
	}

	startRes, err := r.Start(StartOpts{Model: "claude-opus-4.6", Topic: "refactor"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !startRes.ClaimedWaiting {
		t.Fatalf("expected Start to claim waiting room")
	}
	if len(startRes.ExistingPeers) != 1 || startRes.ExistingPeers[0].ID != joinRes.Peer.ID {
		t.Fatalf("expected existing peer %s, got %+v", joinRes.Peer.ID, startRes.ExistingPeers)
	}
}

func TestAbandonedRoomDetectionOnJoinAndStart(t *testing.T) {
	r := newTestRoom(t)
	t0 := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	_, err := r.Start(StartOpts{
		Model: "claude-opus-4.6",
		Now:   func() time.Time { return t0 },
	})
	if err != nil {
		t.Fatal(err)
	}

	tLate := t0.Add(5 * time.Hour)
	// Join refuses abandoned room by default.
	_, err = r.Join(JoinOpts{
		Model:        "gpt-5.4",
		AbandonAfter: 4 * time.Hour,
		Now:          func() time.Time { return tLate },
	})
	if !errors.Is(err, ErrRoomAbandoned) {
		t.Fatalf("expected ErrRoomAbandoned, got %v", err)
	}

	// Start notices and archives abandoned room, starting fresh at seq 1.
	startRes, err := r.Start(StartOpts{
		Model:        "gemini-2.5-pro",
		AbandonAfter: 4 * time.Hour,
		Now:          func() time.Time { return tLate },
	})
	if err != nil {
		t.Fatalf("Start on abandoned room: %v", err)
	}
	if !strings.Contains(startRes.ArchivedNotice, "abandoned") {
		t.Fatalf("expected archived abandoned notice, got %q", startRes.ArchivedNotice)
	}
	if startRes.Meta.NextSeq != 2 {
		t.Fatalf("expected fresh room NextSeq=2, got %d", startRes.Meta.NextSeq)
	}
}

func TestSupersededRoundReviewWarning(t *testing.T) {
	r := newTestRoom(t)
	sRes, err := r.Start(StartOpts{Model: "claude-opus-4.6"})
	if err != nil {
		t.Fatal(err)
	}
	// Lead posts round 1.
	if _, err := r.Post(PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Mode: msg.ModeAnswer, Body: "round 1"}); err != nil {
		t.Fatal(err)
	}
	// Peer joins and automatically picks up round 1 (ReviewingRound=1).
	jRes, err := r.Join(JoinOpts{Model: "gpt-5.4"})
	if err != nil {
		t.Fatal(err)
	}
	if jRes.Peer.ReviewingRound != 1 {
		t.Fatalf("expected ReviewingRound=1, got %d", jRes.Peer.ReviewingRound)
	}
	// Lead supersedes round 1 with round 2 before peer responds.
	if _, err := r.Post(PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Mode: msg.ModeAnswer, Body: "round 2"}); err != nil {
		t.Fatal(err)
	}
	// Peer attempts to submit its review (still thinking it's on round 1).
	_, err = r.Post(PostOpts{As: jRes.Peer.ID, Kind: msg.KindReview, Verdict: msg.VerdictApprove, Body: "looks good"})
	var supErr *SupersededError
	if !errors.As(err, &supErr) {
		t.Fatalf("expected SupersededError, got %v", err)
	}
	if supErr.AttemptedRound != 1 || supErr.CurrentRound != 2 {
		t.Fatalf("unexpected SupersededError: %+v", supErr)
	}
	// Now peer has been updated to ReviewingRound=2 and can post a valid review for round 2.
	if _, err := r.Post(PostOpts{As: jRes.Peer.ID, Kind: msg.KindReview, Verdict: msg.VerdictApprove, Body: "r2 ok"}); err != nil {
		t.Fatalf("second review after catching up failed: %v", err)
	}
}

func TestCatchUpSkipsAncientHistory(t *testing.T) {
	r := newTestRoom(t)
	sRes, err := r.Start(StartOpts{Model: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	p1, err := r.Join(JoinOpts{Model: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	// Round 1 + final
	if _, err := r.Post(PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Mode: msg.ModeAnswer, Body: "r1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Post(PostOpts{As: p1.Peer.ID, Kind: msg.KindReview, Verdict: msg.VerdictApprove, Round: 1, Body: "r1 ok"}); err != nil {
		t.Fatal(err)
	}
	f1, err := r.Post(PostOpts{As: sRes.Lead.ID, Kind: msg.KindFinal, Body: "r1 final"})
	if err != nil {
		t.Fatal(err)
	}
	// Round 2 open
	p2Prop, err := r.Post(PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Mode: msg.ModeAnswer, Body: "r2"})
	if err != nil {
		t.Fatal(err)
	}

	// Late peer joins on round 2: should only receive final #1 + proposal #2, NOT round 1 proposal/review.
	late, err := r.Join(JoinOpts{Model: "gemini"})
	if err != nil {
		t.Fatal(err)
	}
	if len(late.CatchUpMessages) != 2 {
		t.Fatalf("expected 2 catch-up messages (final1 + prop2), got %d: %+v", len(late.CatchUpMessages), late.CatchUpMessages)
	}
	if late.CatchUpMessages[0].Seq != f1.Message.Seq || late.CatchUpMessages[1].Seq != p2Prop.Message.Seq {
		t.Fatalf("unexpected catch-up seqs: %d, %d", late.CatchUpMessages[0].Seq, late.CatchUpMessages[1].Seq)
	}
}

func TestConcurrentJoinAndPostRaceFree(t *testing.T) {
	r := newTestRoom(t)
	sRes, err := r.Start(StartOpts{Model: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Post(PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Mode: msg.ModeAnswer, Body: "concurrent test"}); err != nil {
		t.Fatal(err)
	}

	const nPeers = 8
	var wg sync.WaitGroup
	peerIDs := make([]string, nPeers)
	errs := make([]error, nPeers)

	for i := 0; i < nPeers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			jRes, err := r.Join(JoinOpts{Model: "codex"})
			if err != nil {
				errs[idx] = err
				return
			}
			peerIDs[idx] = jRes.Peer.ID
			if _, err := r.Post(PostOpts{
				As:      jRes.Peer.ID,
				Kind:    msg.KindReview,
				Verdict: msg.VerdictApprove,
				Body:    fmt.Sprintf("approved by worker %d", idx),
			}); err != nil {
				errs[idx] = err
			}
		}(i)
	}
	wg.Wait()

	seenIDs := make(map[string]bool)
	for i, err := range errs {
		if err != nil {
			t.Fatalf("worker %d failed: %v", i, err)
		}
		if seenIDs[peerIDs[i]] {
			t.Fatalf("duplicate peer ID allocated: %s", peerIDs[i])
		}
		seenIDs[peerIDs[i]] = true
	}

	meta, peers, msgs, err := r.SnapshotState()
	if err != nil {
		t.Fatal(err)
	}
	if len(peers) != nPeers+1 {
		t.Fatalf("expected %d peers+lead, got %d", nPeers+1, len(peers))
	}
	// Expected messages: 1 start join + 1 proposal + nPeers joins + nPeers reviews.
	wantMsgs := 2 + 2*nPeers
	if len(msgs) != wantMsgs {
		t.Fatalf("expected %d messages, got %d", wantMsgs, len(msgs))
	}
	for i, m := range msgs {
		if m.Seq != i+1 {
			t.Fatalf("non-monotonic sequence at index %d: got %d", i, m.Seq)
		}
	}
	summary := ComputeRoundSummary(meta, peers, msgs)
	if len(summary.Approved) != nPeers {
		t.Fatalf("expected %d approved verdicts, got %d", nPeers, len(summary.Approved))
	}
}

func TestProposalDefaultBaseTracksCommittedChanges(t *testing.T) {
	t.Setenv("CONVENE_DIR", t.TempDir())
	repo := t.TempDir()
	runCmd(t, repo, "git", "init")
	runCmd(t, repo, "git", "config", "user.name", "Test")
	runCmd(t, repo, "git", "config", "user.email", "test@local")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("v1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runCmd(t, repo, "git", "add", "-A")
	runCmd(t, repo, "git", "commit", "-m", "c1")
	c1 := runCmdOut(t, repo, "git", "rev-parse", "HEAD")

	r, err := Resolve(LocateOpts{Workspace: repo})
	if err != nil {
		t.Fatal(err)
	}
	sRes, err := r.Start(StartOpts{Model: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	if sRes.Meta.StartHead != c1 {
		t.Fatalf("StartHead = %q, want %q", sRes.Meta.StartHead, c1)
	}

	// Lead commits changes BEFORE posting round 1 without --base.
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("v2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "b.txt"), []byte("new\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runCmd(t, repo, "git", "add", "-A")
	runCmd(t, repo, "git", "commit", "-m", "c2")
	c2 := runCmdOut(t, repo, "git", "rev-parse", "HEAD")

	p1, err := r.Post(PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Mode: msg.ModeCode, Body: "committed changes r1"})
	if err != nil {
		t.Fatalf("Post r1: %v", err)
	}
	if p1.Message.GitBase != c1 {
		t.Fatalf("r1 GitBase = %q, want StartHead %q", p1.Message.GitBase, c1)
	}
	if p1.Message.TargetCommit != c2 {
		t.Fatalf("r1 TargetCommit = %q, want %q", p1.Message.TargetCommit, c2)
	}
	if strings.Join(p1.Message.ChangedFiles, ",") != "a.txt,b.txt" {
		t.Fatalf("r1 ChangedFiles = %v, want [a.txt b.txt]", p1.Message.ChangedFiles)
	}

	// Lead commits another change for round 2 without --base -> default base is r1's target (c2).
	if err := os.WriteFile(filepath.Join(repo, "c.txt"), []byte("r2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runCmd(t, repo, "git", "add", "-A")
	runCmd(t, repo, "git", "commit", "-m", "c3")
	c3 := runCmdOut(t, repo, "git", "rev-parse", "HEAD")

	p2, err := r.Post(PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Mode: msg.ModeCode, Body: "committed changes r2"})
	if err != nil {
		t.Fatalf("Post r2: %v", err)
	}
	if p2.Message.GitBase != c2 {
		t.Fatalf("r2 GitBase = %q, want previous target %q", p2.Message.GitBase, c2)
	}
	if p2.Message.TargetCommit != c3 {
		t.Fatalf("r2 TargetCommit = %q, want %q", p2.Message.TargetCommit, c3)
	}
	if strings.Join(p2.Message.ChangedFiles, ",") != "c.txt" {
		t.Fatalf("r2 ChangedFiles = %v, want [c.txt]", p2.Message.ChangedFiles)
	}
}

func TestRejectInvalidParticipantID(t *testing.T) {
	r := newTestRoom(t)
	if _, err := r.Start(StartOpts{Model: "claude"}); err != nil {
		t.Fatal(err)
	}
	badIDs := []string{"../room", "foo/bar", ".hidden", "UPPER", "-lead", "lead-", "a b"}
	for _, id := range badIDs {
		if _, err := r.Post(PostOpts{As: id, Kind: msg.KindNote, Body: "x"}); !errors.Is(err, ErrInvalidID) {
			t.Errorf("Post(As=%q) err = %v, want ErrInvalidID", id, err)
		}
		if _, err := r.Leave(id, "", nil); !errors.Is(err, ErrInvalidID) {
			t.Errorf("Leave(%q) err = %v, want ErrInvalidID", id, err)
		}
		if _, err := r.Close(id, "", false, nil); !errors.Is(err, ErrInvalidID) {
			t.Errorf("Close(%q) err = %v, want ErrInvalidID", id, err)
		}
	}
}

func TestReviewAfterFinalSuggestsNoteToLead(t *testing.T) {
	r := newTestRoom(t)
	sRes, err := r.Start(StartOpts{Model: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	p1, err := r.Join(JoinOpts{Model: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Post(PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Mode: msg.ModeAnswer, Body: "r1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Post(PostOpts{As: p1.Peer.ID, Kind: msg.KindReview, Verdict: msg.VerdictApprove, Round: 1, Body: "ok"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Post(PostOpts{As: sRes.Lead.ID, Kind: msg.KindFinal, Body: "done"}); err != nil {
		t.Fatal(err)
	}
	_, err = r.Post(PostOpts{As: p1.Peer.ID, Kind: msg.KindReview, Verdict: msg.VerdictChangesRequested, Body: "late thought"})
	if err == nil || !strings.Contains(err.Error(), "note --to lead") {
		t.Fatalf("expected error suggesting note --to lead, got %v", err)
	}
}

func TestLeadLeaveAllowsNewLeadWithoutForce(t *testing.T) {
	r := newTestRoom(t)
	s1, err := r.Start(StartOpts{Model: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	p1, err := r.Join(JoinOpts{Model: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Leave(s1.Lead.ID, "handing off", nil); err != nil {
		t.Fatalf("lead Leave: %v", err)
	}
	meta, _, _, err := r.SnapshotState()
	if err != nil {
		t.Fatal(err)
	}
	if meta.Status != StatusWaitingForLead || meta.LeadID != "" {
		t.Fatalf("after lead leave: status=%q lead_id=%q, want waiting-for-lead and empty", meta.Status, meta.LeadID)
	}

	// A new lead can claim the room without --force and keeps existing active peers.
	s2, err := r.Start(StartOpts{Model: "gemini"})
	if err != nil {
		t.Fatalf("new lead Start without --force failed: %v", err)
	}
	if !s2.ClaimedWaiting {
		t.Fatalf("expected new lead to claim waiting room")
	}
	if len(s2.ExistingPeers) != 1 || s2.ExistingPeers[0].ID != p1.Peer.ID {
		t.Fatalf("expected existing peer %s preserved, got %+v", p1.Peer.ID, s2.ExistingPeers)
	}
}

func TestProposalRequiresMode(t *testing.T) {
	r := newTestRoom(t)
	sRes, err := r.Start(StartOpts{Model: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.Post(PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Body: "missing mode"})
	if err == nil {
		t.Fatal("expected error when posting proposal without Mode")
	}
	for _, want := range []string{"code", "plan", "answer", "mixed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing mode %q", err.Error(), want)
		}
	}
}

func TestJoinArchivesClosedRoomThenStartClaimsPeer(t *testing.T) {
	r := newTestRoom(t)

	// 1. Start and close an initial session.
	s1, err := r.Start(StartOpts{Model: "claude", Topic: "old session"})
	if err != nil {
		t.Fatalf("first Start: %v", err)
	}
	if _, err := r.Close(s1.Lead.ID, "done", false, nil); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// 2. Peer joins before the next lead starts: must archive the closed room and create waiting-for-lead.
	jRes, err := r.Join(JoinOpts{Model: "codex", Focus: "next review"})
	if err != nil {
		t.Fatalf("Join after close failed: %v", err)
	}
	if !jRes.CreatedWaiting || jRes.Meta.Status != StatusWaitingForLead {
		t.Fatalf("expected fresh waiting-for-lead room, got CreatedWaiting=%v status=%q", jRes.CreatedWaiting, jRes.Meta.Status)
	}
	if jRes.ArchivedNotice == "" {
		t.Fatalf("expected ArchivedNotice after archiving closed room")
	}
	if len(jRes.CatchUpMessages) != 0 {
		t.Fatalf("expected empty catch-up on fresh room after archive, got %d messages", len(jRes.CatchUpMessages))
	}

	// 3. New lead runs Start: must claim the waiting-for-lead room and see the peer!
	s2, err := r.Start(StartOpts{Model: "gemini", Topic: "new session"})
	if err != nil {
		t.Fatalf("second Start: %v", err)
	}
	if !s2.ClaimedWaiting {
		t.Fatalf("expected second Start to claim waiting room")
	}
	if len(s2.ExistingPeers) != 1 || s2.ExistingPeers[0].ID != jRes.Peer.ID {
		t.Fatalf("expected waiting peer %s visible to new lead, got %+v", jRes.Peer.ID, s2.ExistingPeers)
	}
}

func runCmdOut(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func newTestRoom(t *testing.T) *Room {
	t.Helper()
	r, err := Resolve(LocateOpts{
		Workspace: t.TempDir(),
		Dir:       filepath.Join(t.TempDir(), "room"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func runCmd(t *testing.T, dir, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, string(out))
	}
}

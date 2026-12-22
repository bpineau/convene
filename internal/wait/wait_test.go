package wait

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bpineau/convene/internal/msg"
	"github.com/bpineau/convene/internal/room"
)

func newWaitTestRoom(t *testing.T) *room.Room {
	t.Helper()
	r, err := room.Resolve(room.LocateOpts{
		Workspace: t.TempDir(),
		Dir:       filepath.Join(t.TempDir(), "room"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestMultiPeerBarrierWithMidRoundJoinAndLeave(t *testing.T) {
	r := newWaitTestRoom(t)
	sRes, err := r.Start(room.StartOpts{Model: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	p1, err := r.Join(room.JoinOpts{Model: "codex"})
	if err != nil {
		t.Fatal(err)
	}

	// Lead opens round 1.
	if _, err := r.Post(room.PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Mode: msg.ModeAnswer, Body: "draft 1"}); err != nil {
		t.Fatal(err)
	}

	leadDone := make(chan Result, 1)
	leadErr := make(chan error, 1)
	go func() {
		res, err := Run(context.Background(), r, Options{
			As:            sRes.Lead.ID,
			PollInterval:  10 * time.Millisecond,
			PickupTimeout: 2 * time.Second,
			ReviewTimeout: 5 * time.Second,
		})
		if err != nil {
			leadErr <- err
			return
		}
		leadDone <- res
	}()

	// Peer 1 wakes up via Run (auto-marks reviewing round 1).
	p1Wake, err := Run(context.Background(), r, Options{As: p1.Peer.ID, PollInterval: 10 * time.Millisecond})
	if err != nil || p1Wake.Event != EventProposal {
		t.Fatalf("peer1 wake = %+v, err=%v", p1Wake, err)
	}

	// Peer 2 joins mid-round before Peer 1 finishes!
	p2, err := r.Join(room.JoinOpts{Model: "gemini"})
	if err != nil {
		t.Fatal(err)
	}
	// Peer 1 approves; Lead MUST keep waiting for Peer 2.
	if _, err := r.Post(room.PostOpts{As: p1.Peer.ID, Kind: msg.KindReview, Verdict: msg.VerdictApprove, Body: "ok"}); err != nil {
		t.Fatal(err)
	}

	select {
	case res := <-leadDone:
		t.Fatalf("lead woke up before mid-round peer2 responded: %+v", res)
	case <-time.After(80 * time.Millisecond):
		// Good: still waiting on peer 2.
	}

	// Peer 2 leaves mid-round -> Lead should unblock immediately with Peer 1's approval!
	if _, err := r.Leave(p2.Peer.ID, "stepping away", nil); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-leadErr:
		t.Fatalf("lead wait error: %v", err)
	case res := <-leadDone:
		if res.Event != EventRoundReady {
			t.Fatalf("expected EventRoundReady, got %+v", res)
		}
		if len(res.Summary.Approved) != 1 || res.Summary.Approved[0] != p1.Peer.ID {
			t.Fatalf("unexpected approved list: %+v", res.Summary.Approved)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for lead to unblock after peer2 left")
	}
}

func TestTwoStageTimeoutsPickupVsReview(t *testing.T) {
	r := newWaitTestRoom(t)
	sRes, err := r.Start(room.StartOpts{
		Model:         "claude",
		PickupTimeout: 80 * time.Millisecond,
		ReviewTimeout: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Both peers join BEFORE round 1.
	absentPeer, err := r.Join(room.JoinOpts{Model: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	activePeer, err := r.Join(room.JoinOpts{Model: "gemini"})
	if err != nil {
		t.Fatal(err)
	}

	// Lead posts round 1.
	if _, err := r.Post(room.PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Mode: msg.ModeAnswer, Body: "r1"}); err != nil {
		t.Fatal(err)
	}

	// Only activePeer picks up round 1; absentPeer never calls wait/read!
	wake, err := Run(context.Background(), r, Options{As: activePeer.Peer.ID, PollInterval: 10 * time.Millisecond})
	if err != nil || wake.Event != EventProposal {
		t.Fatalf("activePeer wake = %+v, err=%v", wake, err)
	}

	leadDone := make(chan Result, 1)
	go func() {
		res, _ := Run(context.Background(), r, Options{
			As:            sRes.Lead.ID,
			PollInterval:  10 * time.Millisecond,
			PickupTimeout: 80 * time.Millisecond,
			ReviewTimeout: 500 * time.Millisecond,
		})
		leadDone <- res
	}()

	// Wait past pickupTimeout (80ms) but well before reviewTimeout (500ms).
	// absentPeer should become stale while lead keeps waiting for activePeer!
	time.Sleep(150 * time.Millisecond)
	select {
	case res := <-leadDone:
		t.Fatalf("lead exited too early before activePeer's reviewTimeout: %+v", res)
	default:
	}

	// activePeer approves at ~160ms -> lead finishes with absentPeer listed in TimedOutPeers.
	if _, err := r.Post(room.PostOpts{As: activePeer.Peer.ID, Kind: msg.KindReview, Verdict: msg.VerdictApprove, Body: "verified"}); err != nil {
		t.Fatal(err)
	}

	select {
	case res := <-leadDone:
		if res.Event != EventRoundReady {
			t.Fatalf("expected EventRoundReady, got %+v", res)
		}
		if len(res.TimedOutPeers) != 1 || res.TimedOutPeers[0] != absentPeer.Peer.ID {
			t.Fatalf("expected absentPeer in TimedOutPeers, got %+v", res.TimedOutPeers)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("lead did not finish after activePeer approved")
	}
}

func TestZeroPeersWaitsForPickupTimeout(t *testing.T) {
	r := newWaitTestRoom(t)
	sRes, err := r.Start(room.StartOpts{Model: "claude", PickupTimeout: 80 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Post(room.PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Mode: msg.ModeAnswer, Body: "no peers yet"}); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	res, err := Run(context.Background(), r, Options{
		As:            sRes.Lead.ID,
		MinPeers:      1,
		PickupTimeout: 80 * time.Millisecond,
		PollInterval:  10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Event != EventTimeout {
		t.Fatalf("expected EventTimeout, got %+v", res)
	}
	if time.Since(start) < 60*time.Millisecond {
		t.Fatalf("returned too quickly (%v), did not wait for pickup timeout", time.Since(start))
	}
}

func TestSilentNoteAndFinalDoNotWakeSleepingPeer(t *testing.T) {
	r := newWaitTestRoom(t)
	sRes, err := r.Start(room.StartOpts{Model: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	p1, err := r.Join(room.JoinOpts{Model: "codex"})
	if err != nil {
		t.Fatal(err)
	}

	// Complete round 1.
	if _, err := r.Post(room.PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Mode: msg.ModeAnswer, Body: "r1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), r, Options{As: p1.Peer.ID, PollInterval: 10 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Post(room.PostOpts{As: p1.Peer.ID, Kind: msg.KindReview, Verdict: msg.VerdictApprove, Body: "ok"}); err != nil {
		t.Fatal(err)
	}

	// Start peer waiting in background.
	peerWake := make(chan Result, 1)
	go func() {
		res, _ := Run(context.Background(), r, Options{
			As:           p1.Peer.ID,
			PollInterval: 10 * time.Millisecond,
		})
		peerWake <- res
	}()

	// Lead posts final AND a silent untargeted note ("ok, committed"). Neither should wake the peer!
	if _, err := r.Post(room.PostOpts{As: sRes.Lead.ID, Kind: msg.KindFinal, Body: "delivered"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Post(room.PostOpts{As: sRes.Lead.ID, Kind: msg.KindNote, Body: "ok, committed"}); err != nil {
		t.Fatal(err)
	}

	select {
	case res := <-peerWake:
		t.Fatalf("peer should NOT have woken on final or silent note: %+v", res)
	case <-time.After(80 * time.Millisecond):
		// Good: stayed asleep at zero token cost.
	}

	// Now a targeted note wakes the peer immediately!
	if _, err := r.Post(room.PostOpts{As: msg.RoleHuman, Kind: msg.KindNote, To: p1.Peer.ID, Body: "focus on security"}); err != nil {
		t.Fatal(err)
	}

	select {
	case res := <-peerWake:
		if res.Event != EventNote {
			t.Fatalf("expected EventNote, got %+v", res)
		}
		// Peer receives the final + silent note + human note in one batch!
		if len(res.Messages) != 3 {
			t.Fatalf("expected 3 unread messages, got %d", len(res.Messages))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("peer did not wake on targeted human note")
	}
}

func TestMaxWaitReturnsStillWaitingWithoutMarkingStale(t *testing.T) {
	r := newWaitTestRoom(t)
	sRes, err := r.Start(room.StartOpts{Model: "claude", PickupTimeout: 5 * time.Second, ReviewTimeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	p1, err := r.Join(room.JoinOpts{Model: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Post(room.PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Mode: msg.ModeAnswer, Body: "r1"}); err != nil {
		t.Fatal(err)
	}

	res, err := Run(context.Background(), r, Options{
		As:           sRes.Lead.ID,
		MaxWait:      60 * time.Millisecond,
		PollInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Event != EventStillWaiting {
		t.Fatalf("expected EventStillWaiting, got %+v", res)
	}

	// Peer must still be active (not stale).
	_, peers, _, err := r.SnapshotState()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range peers {
		if p.ID == p1.Peer.ID && p.Status != room.PeerActive {
			t.Fatalf("peer was marked %q on still-waiting, expected active", p.Status)
		}
	}
}

func TestPeerCanWaitForLeadReplyDuringOpenRound(t *testing.T) {
	r := newWaitTestRoom(t)
	sRes, err := r.Start(room.StartOpts{Model: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	p1, err := r.Join(room.JoinOpts{Model: "codex"})
	if err != nil {
		t.Fatal(err)
	}

	// Lead posts round 1 proposal.
	if _, err := r.Post(room.PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Mode: msg.ModeAnswer, Body: "draft 1"}); err != nil {
		t.Fatal(err)
	}

	// Peer receives proposal via wait (marks reviewing round 1, advances cursor).
	wake1, err := Run(context.Background(), r, Options{As: p1.Peer.ID, PollInterval: 10 * time.Millisecond})
	if err != nil || wake1.Event != EventProposal {
		t.Fatalf("initial peer wake = %+v, err=%v", wake1, err)
	}

	// Peer asks lead a question before submitting its review.
	if _, err := r.Post(room.PostOpts{As: p1.Peer.ID, Kind: msg.KindNote, To: "lead", Body: "why?"}); err != nil {
		t.Fatal(err)
	}

	// Peer waits for lead's reply: MUST NOT immediately return event: proposal again!
	peerReplyCh := make(chan Result, 1)
	peerErrCh := make(chan error, 1)
	go func() {
		res, err := Run(context.Background(), r, Options{
			As:           p1.Peer.ID,
			PollInterval: 10 * time.Millisecond,
		})
		if err != nil {
			peerErrCh <- err
			return
		}
		peerReplyCh <- res
	}()

	select {
	case err := <-peerErrCh:
		t.Fatalf("peer wait failed: %v", err)
	case res := <-peerReplyCh:
		t.Fatalf("peer woke immediately instead of waiting for lead reply: %+v", res)
	case <-time.After(80 * time.Millisecond):
		// Good: peer is waiting cleanly for lead's reply.
	}

	// Lead wakes on peer's question and replies to peer.
	leadNote, err := Run(context.Background(), r, Options{As: sRes.Lead.ID, PollInterval: 10 * time.Millisecond})
	if err != nil || leadNote.Event != EventNote {
		t.Fatalf("expected lead EventNote, got %+v err=%v", leadNote, err)
	}
	if _, err := r.Post(room.PostOpts{As: sRes.Lead.ID, Kind: msg.KindNote, To: p1.Peer.ID, Body: "because X"}); err != nil {
		t.Fatal(err)
	}

	// Peer wakes with EventNote containing lead's answer.
	select {
	case err := <-peerErrCh:
		t.Fatalf("peer wait failed: %v", err)
	case res := <-peerReplyCh:
		if res.Event != EventNote {
			t.Fatalf("expected peer EventNote, got %+v", res)
		}
		if len(res.Messages) == 0 || res.Messages[len(res.Messages)-1].Body != "because X" {
			t.Fatalf("expected lead reply 'because X', got %+v", res.Messages)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("peer did not wake on lead reply note")
	}

	// Peer now submits its review and lead finishes round 1 cleanly.
	if _, err := r.Post(room.PostOpts{As: p1.Peer.ID, Kind: msg.KindReview, Verdict: msg.VerdictApprove, Body: "makes sense"}); err != nil {
		t.Fatal(err)
	}
	leadFinal, err := Run(context.Background(), r, Options{As: sRes.Lead.ID, PollInterval: 10 * time.Millisecond})
	if err != nil || leadFinal.Event != EventRoundReady {
		t.Fatalf("expected EventRoundReady, got %+v err=%v", leadFinal, err)
	}
}

func TestWaitDoesNotMissNoteWrittenBetweenSnapshotAndEvalEnd(t *testing.T) {
	r := newWaitTestRoom(t)
	sRes, err := r.Start(room.StartOpts{Model: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	p1, err := r.Join(room.JoinOpts{Model: "codex"})
	if err != nil {
		t.Fatal(err)
	}

	// Simulate another process writing a targeted note right after SnapshotStateCached
	// returns on the initial check, before checkOnce records lastFP.
	injected := false
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	res, err := Run(ctx, r, Options{
		As:           p1.Peer.ID,
		PollInterval: 10 * time.Millisecond,
		afterSnapshot: func() {
			if injected {
				return
			}
			injected = true
			if _, pErr := r.Post(room.PostOpts{
				As:   sRes.Lead.ID,
				Kind: msg.KindNote,
				To:   p1.Peer.ID,
				Body: "concurrent targeted note",
			}); pErr != nil {
				t.Errorf("inject note: %v", pErr)
			}
		},
	})
	if err != nil {
		t.Fatalf("wait returned error: %v", err)
	}
	if res.Event != EventNote {
		t.Fatalf("expected EventNote for concurrent write, got %+v", res)
	}
	if len(res.Messages) == 0 || res.Messages[len(res.Messages)-1].Body != "concurrent targeted note" {
		t.Fatalf("missing injected note in result: %+v", res.Messages)
	}
}

func TestPeerWaitStatusReflectsReviewingAfterPickup(t *testing.T) {
	r := newWaitTestRoom(t)
	sRes, err := r.Start(room.StartOpts{Model: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	p1, err := r.Join(room.JoinOpts{Model: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Post(room.PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Mode: msg.ModePlan, Body: "plan r1"}); err != nil {
		t.Fatal(err)
	}

	res, err := Run(context.Background(), r, Options{
		As:           p1.Peer.ID,
		PollInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("wait failed: %v", err)
	}
	if res.Event != EventProposal {
		t.Fatalf("expected EventProposal, got %+v", res)
	}
	if !strings.Contains(res.StatusLine, "reviewing="+p1.Peer.ID) {
		t.Fatalf("expected StatusLine to show peer reviewing, got %q", res.StatusLine)
	}
	if strings.Contains(res.StatusLine, "not-picked-up="+p1.Peer.ID) {
		t.Fatalf("StatusLine should not show peer as not-picked-up after delivery: %q", res.StatusLine)
	}
}

func TestDeliverFailureDoesNotCommitPeerCursorOrReviewing(t *testing.T) {
	r := newWaitTestRoom(t)
	sRes, err := r.Start(room.StartOpts{Model: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	p1, err := r.Join(room.JoinOpts{Model: "qwen4"})
	if err != nil {
		t.Fatal(err)
	}
	initialCursor := p1.Peer.Cursor

	if _, err := r.Post(room.PostOpts{As: sRes.Lead.ID, Kind: msg.KindProposal, Mode: msg.ModePlan, Body: "plan r1"}); err != nil {
		t.Fatal(err)
	}

	// Simulate an orphaned background wait whose stdout pipe is broken.
	brokenPipe := errors.New("write stdout: broken pipe")
	_, err = Run(context.Background(), r, Options{
		As:           p1.Peer.ID,
		PollInterval: 10 * time.Millisecond,
		Deliver: func(Result) error {
			return brokenPipe
		},
	})
	if !errors.Is(err, brokenPipe) {
		t.Fatalf("expected broken pipe error, got %v", err)
	}

	// Peer state MUST remain untouched so the real foreground session can still receive round 1.
	_, peers, _, err := r.SnapshotState()
	if err != nil {
		t.Fatal(err)
	}
	gotPeer, ok := findPeer(peers, p1.Peer.ID)
	if !ok {
		t.Fatalf("peer %s disappeared", p1.Peer.ID)
	}
	if gotPeer.Cursor != initialCursor || gotPeer.ReviewingRound != 0 {
		t.Fatalf("failed delivery mutated peer state: cursor=%d (want %d), reviewing_round=%d (want 0)",
			gotPeer.Cursor, initialCursor, gotPeer.ReviewingRound)
	}

	// Subsequent healthy wait MUST receive round 1 and commit reviewing + cursor.
	res, err := Run(context.Background(), r, Options{
		As:           p1.Peer.ID,
		PollInterval: 10 * time.Millisecond,
		Deliver:      func(Result) error { return nil },
	})
	if err != nil || res.Event != EventProposal || res.Round != 1 {
		t.Fatalf("healthy wait failed: res=%+v err=%v", res, err)
	}
	_, peers, _, err = r.SnapshotState()
	if err != nil {
		t.Fatal(err)
	}
	gotPeer, _ = findPeer(peers, p1.Peer.ID)
	if gotPeer.ReviewingRound != 1 || gotPeer.Cursor <= initialCursor {
		t.Fatalf("healthy delivery did not commit peer state: %+v", gotPeer)
	}
}

func TestRevivingStalePeerGivesFreshReviewWindow(t *testing.T) {
	r := newWaitTestRoom(t)
	baseTime := time.Date(2026, 12, 22, 14, 0, 0, 0, time.UTC)
	now := baseTime
	nowFn := func() time.Time { return now }

	sRes, err := r.Start(room.StartOpts{
		Model:         "claude",
		PickupTimeout: 3 * time.Minute,
		ReviewTimeout: 10 * time.Minute,
		Now:           nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	p1, err := r.Join(room.JoinOpts{Model: "qwen4", Now: nowFn})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Post(room.PostOpts{
		As:   sRes.Lead.ID,
		Kind: msg.KindProposal,
		Mode: msg.ModePlan,
		Body: "plan r1",
		Now:  nowFn,
	}); err != nil {
		t.Fatal(err)
	}

	// Peer picks up at t=0, then misses the 10m review deadline at t=11m.
	if _, err := r.MarkReviewing(p1.Peer.ID, 1, 3, now); err != nil {
		t.Fatal(err)
	}
	now = baseTime.Add(11 * time.Minute)
	if _, err := r.MarkStale([]string{p1.Peer.ID}, 1, "review timeout 10m0s", now); err != nil {
		t.Fatal(err)
	}

	// Peer revives at t=12m by re-reading round 1.
	now = baseTime.Add(12 * time.Minute)
	revived, err := r.MarkReviewing(p1.Peer.ID, 1, 3, now)
	if err != nil {
		t.Fatal(err)
	}
	if revived.Status != room.PeerActive || !revived.LastRoundActivityAt.Equal(now) {
		t.Fatalf("expected active peer with refreshed LastRoundActivityAt=%v, got %+v", now, revived)
	}

	// At t=13m (1m after revival, 13m after original PickedUpAt), lead wait MUST NOT immediately re-stale the peer.
	now = baseTime.Add(13 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	res, err := Run(ctx, r, Options{
		As:            sRes.Lead.ID,
		PickupTimeout: 3 * time.Minute,
		ReviewTimeout: 10 * time.Minute,
		PollInterval:  10 * time.Millisecond,
		Now:           func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Event != EventInterrupted {
		t.Fatalf("expected lead to keep waiting (EventInterrupted on ctx timeout), got %+v", res)
	}
	_, peers, _, err := r.SnapshotState()
	if err != nil {
		t.Fatal(err)
	}
	gotPeer, _ := findPeer(peers, p1.Peer.ID)
	if gotPeer.Status != room.PeerActive {
		t.Fatalf("revived peer should stay active within fresh review window, got %+v", gotPeer)
	}
}

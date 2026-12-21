package wait

import (
	"context"
	"path/filepath"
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

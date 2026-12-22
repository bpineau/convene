package wait

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bpineau/convene/internal/msg"
	"github.com/bpineau/convene/internal/room"
)

const (
	EventRoundReady   = "round-ready"
	EventTimeout      = "timeout"
	EventNoPeers      = "no-peers"
	EventProposal     = "proposal"
	EventNote         = "note"
	EventClosed       = "closed"
	EventStillWaiting = "still-waiting"
	EventInterrupted  = "interrupted"

	DefaultPollInterval = 200 * time.Millisecond
)

// Options controls `convene wait`.
type Options struct {
	As               string
	After            int
	MinPeers         int
	PickupTimeout    time.Duration
	ReviewTimeout    time.Duration
	MaxWait          time.Duration
	ProgressInterval time.Duration
	PollInterval     time.Duration
	OnProgress       func(line string)
	// Deliver, when set, is called with the final Result before committing cursor/reviewing
	// state to disk. If Deliver returns an error (e.g. EPIPE on a closed stdout pipe from an
	// orphaned background wait), cursor and reviewing state are NOT mutated.
	Deliver       func(res Result) error
	Now           func() time.Time
	afterSnapshot func() // test hook invoked right after SnapshotStateCached
}

// Result describes why Wait returned and includes the relevant messages.
type Result struct {
	Event         string            `json:"event"`
	Round         int               `json:"round,omitempty"`
	Messages      []msg.Message     `json:"messages,omitempty"`
	StatusLine    string            `json:"status_line,omitempty"`
	TimedOutPeers []string          `json:"timed_out_peers,omitempty"`
	Reason        string            `json:"reason,omitempty"`
	Summary       room.RoundSummary `json:"-"`
}

// Run blocks until a qualifying event occurs for Options.As, a protocol deadline expires,
// MaxWait elapses, or ctx is canceled.
func Run(ctx context.Context, r *room.Room, opts Options) (Result, error) {
	if opts.As == "" {
		return Result{}, fmt.Errorf("--as <id> is required")
	}
	if !room.IsValidID(opts.As) {
		return Result{}, fmt.Errorf("%w: %q", room.ErrInvalidID, opts.As)
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = DefaultPollInterval
	}
	minPeers := opts.MinPeers
	if minPeers <= 0 {
		minPeers = 1
	}

	startTime := nowFn().UTC()
	lastProgress := startTime
	var timedOutInThisWait []string
	timedOutSet := make(map[string]bool)
	msgCache := make(map[string]msg.Message)
	var lastFP string
	var nextDeadline time.Time

	deliver := func(res Result, commit func()) (Result, error) {
		if opts.Deliver != nil {
			if err := opts.Deliver(res); err != nil {
				return Result{}, err
			}
		}
		if commit != nil {
			commit()
		}
		return res, nil
	}

	checkOnce := func() (Result, func(), bool, error) {
		now := nowFn().UTC()
		fpBefore := r.Fingerprint()
		meta, peers, allMsgs, err := r.SnapshotStateCached(msgCache)
		if err != nil {
			return Result{}, nil, false, err
		}
		if opts.afterSnapshot != nil {
			opts.afterSnapshot()
		}

		caller, found := findPeer(peers, opts.As)
		if !found {
			return Result{}, nil, false, fmt.Errorf("%w: %q", room.ErrPeerNotFound, opts.As)
		}
		if caller.Status == room.PeerLeft {
			return Result{}, nil, false, fmt.Errorf("participant %q has already left the room", opts.As)
		}

		cursor := caller.Cursor
		if opts.After > 0 {
			cursor = opts.After
		}

		pickupTimeout := opts.PickupTimeout
		if pickupTimeout <= 0 {
			pickupTimeout = meta.PickupTimeout
		}
		if pickupTimeout <= 0 {
			pickupTimeout = room.DefaultPickupTimeout
		}
		reviewTimeout := opts.ReviewTimeout
		if reviewTimeout <= 0 {
			reviewTimeout = meta.ReviewTimeout
		}
		if reviewTimeout <= 0 {
			reviewTimeout = room.DefaultReviewTimeout
		}

		// 1. Room closed wakes everyone.
		if meta.Status == room.StatusClosed {
			unread := messagesAfter(allMsgs, cursor)
			commit := func() {
				if maxSeq := highestSeq(unread); maxSeq > cursor {
					_ = r.AdvanceCursor(caller.ID, maxSeq, now)
				}
			}
			return Result{
				Event:      EventClosed,
				Round:      meta.CurrentRound,
				Messages:   unread,
				StatusLine: fmt.Sprintf("room %s closed at round %d", meta.RoomID, meta.CurrentRound),
			}, commit, true, nil
		}

		var res Result
		var commit func()
		var done bool
		if caller.Role == msg.RoleLead {
			res, commit, done, nextDeadline, err = evalLead(r, meta, peers, allMsgs, msgCache, caller, cursor, minPeers, pickupTimeout, reviewTimeout, now, &timedOutInThisWait, timedOutSet)
		} else {
			nextDeadline = time.Time{}
			res, commit, done, err = evalPeer(r, meta, peers, allMsgs, caller, cursor, pickupTimeout, reviewTimeout, now)
		}
		if err == nil && !done {
			// Always record fpBefore (never re-stat after evaluation): a concurrent
			// writer may have mutated the room after SnapshotStateCached returned,
			// and re-statting here would swallow that change as already seen.
			lastFP = fpBefore
		}
		return res, commit, done, err
	}

	// Evaluate immediately before sleeping to guarantee zero lost wakeups.
	if res, commit, done, err := checkOnce(); err != nil {
		return Result{}, err
	} else if done {
		return deliver(res, commit)
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return deliver(Result{
				Event:  EventInterrupted,
				Reason: "interrupted",
			}, nil)
		case <-ticker.C:
			now := nowFn().UTC()
			fp := r.Fingerprint()
			deadlineDue := !nextDeadline.IsZero() && !now.Before(nextDeadline)
			if fp != lastFP || deadlineDue {
				if res, commit, done, err := checkOnce(); err != nil {
					return Result{}, err
				} else if done {
					return deliver(res, commit)
				}
			}
			now = nowFn().UTC()
			if opts.MaxWait > 0 && now.Sub(startTime) >= opts.MaxWait {
				statusLine, round, summary := currentStatusLine(r, msgCache, opts.PickupTimeout, opts.ReviewTimeout, now)
				return deliver(Result{
					Event:      EventStillWaiting,
					Round:      round,
					StatusLine: statusLine,
					Summary:    summary,
					Reason:     fmt.Sprintf("max-wait budget (%s) elapsed", opts.MaxWait),
				}, nil)
			}
			if opts.ProgressInterval > 0 && opts.OnProgress != nil && now.Sub(lastProgress) >= opts.ProgressInterval {
				lastProgress = now
				statusLine, _, _ := currentStatusLine(r, msgCache, opts.PickupTimeout, opts.ReviewTimeout, now)
				if statusLine != "" {
					opts.OnProgress(statusLine)
				}
			}
		}
	}
}

func evalLead(
	r *room.Room,
	meta room.Meta,
	peers []room.Peer,
	allMsgs []msg.Message,
	msgCache map[string]msg.Message,
	lead room.Peer,
	cursor int,
	minPeers int,
	pickupTimeout time.Duration,
	reviewTimeout time.Duration,
	now time.Time,
	timedOutAcc *[]string,
	timedOutSet map[string]bool,
) (Result, func(), bool, time.Time, error) {
	unread := messagesAfter(allMsgs, cursor)
	commitCursor := func() {
		if maxSeq := highestSeq(unread); maxSeq > cursor {
			_ = r.AdvanceCursor(lead.ID, maxSeq, now)
		}
	}

	// Targeted note to lead (or human broadcast) wakes lead immediately.
	if hasTargetedNote(unread, lead) {
		summary := room.ComputeRoundSummary(meta, peers, allMsgs)
		return Result{
			Event:      EventNote,
			Round:      meta.CurrentRound,
			Messages:   unread,
			Summary:    summary,
			StatusLine: summary.FormatOneLine(now, pickupTimeout, reviewTimeout),
		}, commitCursor, true, time.Time{}, nil
	}

	// If no proposal round is currently open, lead only wakes on targeted notes or close.
	if !meta.RoundOpen || meta.CurrentRound == 0 {
		return Result{}, nil, false, time.Time{}, nil
	}

	roundStart := meta.RoundStartedAt
	if roundStart.IsZero() {
		roundStart = meta.LastActivityAt
	}

	// Check per-peer pickup (3m) and review (1h) deadlines for active peers that have not responded yet.
	summary := room.ComputeRoundSummary(meta, peers, allMsgs)
	var newlyTimedOutPickup []string
	var newlyTimedOutReview []string

	for _, p := range summary.PendingPickup {
		base := roundStart
		if p.JoinedAt.After(base) {
			base = p.JoinedAt
		}
		if now.Sub(base) >= pickupTimeout {
			newlyTimedOutPickup = append(newlyTimedOutPickup, p.ID)
		}
	}
	for _, p := range summary.Reviewing {
		base := p.PickedUpAt
		if base.IsZero() {
			base = roundStart
		}
		if p.LastRoundActivityAt.After(base) {
			base = p.LastRoundActivityAt
		}
		if now.Sub(base) >= reviewTimeout {
			newlyTimedOutReview = append(newlyTimedOutReview, p.ID)
		}
	}

	if len(newlyTimedOutPickup) > 0 {
		marked, _ := r.MarkStale(newlyTimedOutPickup, meta.CurrentRound, fmt.Sprintf("pickup timeout %s", pickupTimeout), now)
		for _, id := range marked {
			if !timedOutSet[id] {
				timedOutSet[id] = true
				*timedOutAcc = append(*timedOutAcc, id)
			}
		}
	}
	if len(newlyTimedOutReview) > 0 {
		marked, _ := r.MarkStale(newlyTimedOutReview, meta.CurrentRound, fmt.Sprintf("review timeout %s", reviewTimeout), now)
		for _, id := range marked {
			if !timedOutSet[id] {
				timedOutSet[id] = true
				*timedOutAcc = append(*timedOutAcc, id)
			}
		}
	}

	// Reload snapshot if we just marked peers stale.
	if len(newlyTimedOutPickup) > 0 || len(newlyTimedOutReview) > 0 {
		var err error
		meta, peers, allMsgs, err = r.SnapshotStateCached(msgCache)
		if err != nil {
			return Result{}, nil, false, time.Time{}, err
		}
		unread = messagesAfter(allMsgs, cursor)
		summary = room.ComputeRoundSummary(meta, peers, allMsgs)
	}

	respondedCount := len(summary.Approved) + len(summary.ChangesRequested) + len(summary.Abstained)
	pendingCount := len(summary.Reviewing) + len(summary.PendingPickup)
	activeCount := respondedCount + pendingCount

	leftDuringRound := 0
	for _, p := range summary.Left {
		if !p.LeftAt.IsZero() && !p.LeftAt.Before(roundStart) {
			leftDuringRound++
		}
	}

	// If every peer active in this round explicitly left (and none responded, none stale), return immediately.
	if leftDuringRound > 0 && activeCount == 0 && len(summary.Stale) == 0 {
		return Result{
			Event:      EventNoPeers,
			Round:      meta.CurrentRound,
			Messages:   unread,
			Summary:    summary,
			StatusLine: summary.FormatOneLine(now, pickupTimeout, reviewTimeout),
			Reason:     "all peers have left the room",
		}, commitCursor, true, time.Time{}, nil
	}

	nextDL := earliestLeadDeadline(roundStart, activeCount, minPeers, summary, pickupTimeout, reviewTimeout)

	// Still waiting for enough peers to join (activeCount < minPeers)?
	if activeCount < minPeers {
		// If nobody is currently pending and we haven't reached pickupTimeout since round start, wait for joins.
		if now.Sub(roundStart) < pickupTimeout {
			return Result{}, nil, false, nextDL, nil
		}
		// Pickup timeout elapsed without reaching minPeers, wait only if an already-joined peer is still reviewing.
		if pendingCount > 0 {
			return Result{}, nil, false, nextDL, nil
		}
		msgs := collectLeadWakeMessages(unread, summary)
		sort.Strings(*timedOutAcc)
		reason := fmt.Sprintf("no peer joined within pickup timeout (%s)", pickupTimeout)
		if respondedCount > 0 {
			reason = fmt.Sprintf("only %d/%d peers responded within pickup timeout (%s)", respondedCount, minPeers, pickupTimeout)
		} else if len(*timedOutAcc) > 0 || len(summary.Stale) > 0 {
			reason = "all active peers timed out"
		}
		return Result{
			Event:         EventTimeout,
			Round:         meta.CurrentRound,
			Messages:      msgs,
			Summary:       summary,
			StatusLine:    summary.FormatOneLine(now, pickupTimeout, reviewTimeout),
			TimedOutPeers: append([]string(nil), (*timedOutAcc)...),
			Reason:        reason,
		}, commitCursor, true, time.Time{}, nil
	}

	// Enough active peers exist (>= minPeers); wait until all remaining active peers respond.
	if pendingCount > 0 {
		return Result{}, nil, false, nextDL, nil
	}

	// All remaining active peers have responded!
	msgs := collectLeadWakeMessages(unread, summary)
	sort.Strings(*timedOutAcc)
	event := EventRoundReady
	reason := ""
	if respondedCount == 0 {
		event = EventTimeout
		reason = "all active peers timed out"
	}
	return Result{
		Event:         event,
		Round:         meta.CurrentRound,
		Messages:      msgs,
		Summary:       summary,
		StatusLine:    summary.FormatOneLine(now, pickupTimeout, reviewTimeout),
		TimedOutPeers: append([]string(nil), (*timedOutAcc)...),
		Reason:        reason,
	}, commitCursor, true, time.Time{}, nil
}

func earliestLeadDeadline(
	roundStart time.Time,
	activeCount int,
	minPeers int,
	summary room.RoundSummary,
	pickupTimeout time.Duration,
	reviewTimeout time.Duration,
) time.Time {
	var minDL time.Time
	consider := func(t time.Time) {
		if t.IsZero() {
			return
		}
		if minDL.IsZero() || t.Before(minDL) {
			minDL = t
		}
	}
	if activeCount < minPeers {
		consider(roundStart.Add(pickupTimeout))
	}
	for _, p := range summary.PendingPickup {
		base := roundStart
		if p.JoinedAt.After(base) {
			base = p.JoinedAt
		}
		consider(base.Add(pickupTimeout))
	}
	for _, p := range summary.Reviewing {
		base := p.PickedUpAt
		if base.IsZero() {
			base = roundStart
		}
		if p.LastRoundActivityAt.After(base) {
			base = p.LastRoundActivityAt
		}
		consider(base.Add(reviewTimeout))
	}
	return minDL
}

func evalPeer(
	r *room.Room,
	meta room.Meta,
	peers []room.Peer,
	allMsgs []msg.Message,
	peer room.Peer,
	cursor int,
	pickupTimeout time.Duration,
	reviewTimeout time.Duration,
	now time.Time,
) (Result, func(), bool, error) {
	// 1. Open proposal that has not yet been delivered to this peer.
	// Once delivered (ReviewingRound == CurrentRound and cursor >= LastProposalSeq),
	// the peer can wait for targeted notes (e.g. a lead reply to a question) without
	// immediately re-receiving the same proposal.
	proposalNotDelivered := peer.ReviewingRound != meta.CurrentRound || cursor < meta.LastProposalSeq
	if meta.RoundOpen && meta.CurrentRound > 0 && peer.LastReviewedRound < meta.CurrentRound && proposalNotDelivered {
		var msgs []msg.Message
		if cursor == 0 {
			msgs = room.SelectCatchUp(meta, allMsgs, peer.ID)
		} else {
			msgs = messagesAfter(allMsgs, cursor)
			// Ensure the current proposal is included even if cursor was somehow ahead of it.
			if !containsSeq(msgs, meta.LastProposalSeq) && meta.LastProposalSeq > 0 {
				for _, m := range allMsgs {
					if m.Seq == meta.LastProposalSeq {
						msgs = append([]msg.Message{m}, msgs...)
						break
					}
				}
			}
		}
		upTo := highestSeq(msgs)
		if upTo < meta.LastProposalSeq {
			upTo = meta.LastProposalSeq
		}
		// Compute status line with the peer reflected as reviewing; persist only after delivery succeeds.
		peersPreview := make([]room.Peer, len(peers))
		copy(peersPreview, peers)
		for i := range peersPreview {
			if peersPreview[i].ID == peer.ID {
				if peersPreview[i].ReviewingRound != meta.CurrentRound {
					peersPreview[i].ReviewingRound = meta.CurrentRound
					peersPreview[i].PickedUpAt = now
				}
				if peersPreview[i].Status == room.PeerStale {
					peersPreview[i].Status = room.PeerActive
				}
				break
			}
		}
		summary := room.ComputeRoundSummary(meta, peersPreview, allMsgs)
		commit := func() {
			_, _ = r.MarkReviewing(peer.ID, meta.CurrentRound, upTo, now)
		}
		return Result{
			Event:      EventProposal,
			Round:      meta.CurrentRound,
			Messages:   msgs,
			Summary:    summary,
			StatusLine: summary.FormatOneLine(now, pickupTimeout, reviewTimeout),
		}, commit, true, nil
	}

	// 2. Targeted note addressed to this peer (or human broadcast).
	// Routine final messages and silent notes do NOT wake sleeping peers (zero wasted tokens).
	unread := messagesAfter(allMsgs, cursor)
	if hasTargetedNote(unread, peer) {
		summary := room.ComputeRoundSummary(meta, peers, allMsgs)
		commit := func() {
			if maxSeq := highestSeq(unread); maxSeq > cursor {
				_ = r.AdvanceCursor(peer.ID, maxSeq, now)
			}
		}
		return Result{
			Event:      EventNote,
			Round:      meta.CurrentRound,
			Messages:   unread,
			Summary:    summary,
			StatusLine: summary.FormatOneLine(now, pickupTimeout, reviewTimeout),
		}, commit, true, nil
	}

	return Result{}, nil, false, nil
}

func hasTargetedNote(unread []msg.Message, receiver room.Peer) bool {
	for _, m := range unread {
		if m.Kind != msg.KindNote {
			continue
		}
		if m.From == receiver.ID {
			continue
		}
		to := strings.TrimSpace(m.To)
		if m.Role == msg.RoleHuman {
			// Human notes wake targeted recipient, or everyone if untargeted / "all".
			if to == "" || to == "all" || to == receiver.ID {
				return true
			}
			if to == "peers" && receiver.Role == msg.RolePeer {
				return true
			}
			if to == "lead" && receiver.Role == msg.RoleLead {
				return true
			}
			continue
		}
		if to == "" {
			// Silent sync note: does not wake anyone.
			continue
		}
		if to == "all" || to == receiver.ID {
			return true
		}
		if to == "lead" && receiver.Role == msg.RoleLead {
			return true
		}
		if to == "peers" && receiver.Role == msg.RolePeer {
			return true
		}
	}
	return false
}

func currentStatusLine(r *room.Room, msgCache map[string]msg.Message, pickupOverride, reviewOverride time.Duration, now time.Time) (string, int, room.RoundSummary) {
	meta, peers, allMsgs, err := r.SnapshotStateCached(msgCache)
	if err != nil {
		return "", 0, room.RoundSummary{}
	}
	p := pickupOverride
	if p <= 0 {
		p = meta.PickupTimeout
	}
	rv := reviewOverride
	if rv <= 0 {
		rv = meta.ReviewTimeout
	}
	summary := room.ComputeRoundSummary(meta, peers, allMsgs)
	if meta.CurrentRound == 0 {
		return fmt.Sprintf("waiting for first proposal (active peers: %d)", countActivePeers(peers)), 0, summary
	}
	if !meta.RoundOpen {
		return fmt.Sprintf("idle after round %d (waiting for next proposal or close)", meta.CurrentRound), meta.CurrentRound, summary
	}
	return summary.FormatOneLine(now, p, rv), meta.CurrentRound, summary
}

func countActivePeers(peers []room.Peer) int {
	n := 0
	for _, p := range peers {
		if p.Role == msg.RolePeer && p.Status == room.PeerActive {
			n++
		}
	}
	return n
}

func collectLeadWakeMessages(unread []msg.Message, summary room.RoundSummary) []msg.Message {
	if len(unread) > 0 {
		return unread
	}
	// If lead already manually read messages before wait, still surface current-round verdicts.
	var out []msg.Message
	for _, m := range summary.VerdictsByPeer {
		out = append(out, m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

func findPeer(peers []room.Peer, id string) (room.Peer, bool) {
	for _, p := range peers {
		if p.ID == id {
			return p, true
		}
	}
	return room.Peer{}, false
}

func messagesAfter(all []msg.Message, seq int) []msg.Message {
	var out []msg.Message
	for _, m := range all {
		if m.Seq > seq {
			out = append(out, m)
		}
	}
	return out
}

func highestSeq(msgs []msg.Message) int {
	max := 0
	for _, m := range msgs {
		if m.Seq > max {
			max = m.Seq
		}
	}
	return max
}

func containsSeq(msgs []msg.Message, seq int) bool {
	for _, m := range msgs {
		if m.Seq == seq {
			return true
		}
	}
	return false
}

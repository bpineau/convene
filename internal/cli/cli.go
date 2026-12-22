package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/bpineau/convene/internal/gitinfo"
	"github.com/bpineau/convene/internal/msg"
	"github.com/bpineau/convene/internal/room"
	"github.com/bpineau/convene/internal/wait"
	"github.com/bpineau/convene/internal/watch"
)

// Deps holds I/O streams and embedded assets injected by main or tests.
type Deps struct {
	Version string
	SkillFS fs.FS
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
}

type commonFlags struct {
	workspace string
	roomName  string
	dir       string
	asJSON    bool
}

func bindCommonFlags(fs *flag.FlagSet, c *commonFlags) {
	fs.StringVar(&c.workspace, "C", "", "workspace directory (default: current directory)")
	fs.StringVar(&c.workspace, "workspace", "", "workspace directory (default: current directory)")
	fs.StringVar(&c.roomName, "room", "", "named room (shared across directories)")
	fs.StringVar(&c.dir, "dir", "", "explicit room storage directory override")
	fs.BoolVar(&c.asJSON, "json", false, "output JSON")
}

// Run executes the CLI and returns the process exit code.
func Run(args []string, deps Deps) int {
	if deps.Stdout == nil {
		deps.Stdout = os.Stdout
	}
	if deps.Stderr == nil {
		deps.Stderr = os.Stderr
	}
	if deps.Stdin == nil {
		deps.Stdin = os.Stdin
	}

	if len(args) == 0 {
		printUsage(deps.Stdout)
		return 0
	}

	cmd := args[0]
	rest := args[1:]

	var err error
	var exitCode int

	switch cmd {
	case "-h", "--help", "help":
		printUsage(deps.Stdout)
		return 0
	case "-v", "--version", "version":
		outf(deps.Stdout, "convene %s\n", deps.Version)
		return 0
	case "start":
		err = runStart(rest, deps)
	case "join":
		err = runJoin(rest, deps)
	case "post":
		exitCode, err = runPost(rest, deps)
	case "wait":
		err = runWait(rest, deps)
	case "read":
		err = runRead(rest, deps)
	case "status":
		err = runStatus(rest, deps)
	case "leave":
		err = runLeave(rest, deps)
	case "close":
		err = runClose(rest, deps)
	case "watch":
		err = runWatch(rest, deps)
	case "install-skill":
		err = runInstallSkill(rest, deps)
	default:
		outf(deps.Stderr, "convene: unknown command %q\n\n", cmd)
		printUsage(deps.Stderr)
		return 1
	}

	if err != nil {
		if exitCode == 0 {
			exitCode = 1
		}
		outf(deps.Stderr, "convene %s: %v\n", cmd, err)
		return exitCode
	}
	return exitCode
}

func printUsage(w io.Writer) {
	outstr(w, `convene - live peer review across AI agent terminals

Usage:
  convene <command> [flags]

Commands:
  start          Start a convene room as lead (or claim a waiting room)
  join           Join a convene room as a peer
  post           Post a message (proposal, review, note, final)
  wait           Wait for the next relevant event or round barrier
  read           Read room messages (unread, catchup, round, or all)
  status         Show room state, round, peers, and verdicts
  leave          Leave the room cleanly as a peer
  close          Close the room (lead only; releases waiting peers)
  watch          Live-stream room activity in a terminal
  install-skill  Install SKILL.md and PROTOCOL.md into agent skill directories

Common flags:
  -C, --workspace <dir>  Target workspace directory (default: cwd)
  --room <name>          Named room shared across directories
  --dir <path>           Explicit room storage directory override
  --json                 Structured JSON output

Run "convene <command> -h" for command-specific flags.
`)
}

func runStart(args []string, deps Deps) error {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	fs.SetOutput(deps.Stderr)
	var cf commonFlags
	bindCommonFlags(fs, &cf)

	var agent, model, effort, topic string
	var pickupTimeout, reviewTimeout, abandonAfter time.Duration
	var maxRounds int
	var force bool
	fs.StringVar(&agent, "agent", "", "agent harness or vendor (e.g. claude, codex, gemini, pi)")
	fs.StringVar(&model, "model", "", "model name/version (e.g. claude-opus-4.6, gpt-5.4)")
	fs.StringVar(&effort, "effort", "", "optional reasoning effort level (omitted if unknown)")
	fs.StringVar(&topic, "topic", "", "short description of the session topic")
	fs.DurationVar(&pickupTimeout, "pickup-timeout", room.DefaultPickupTimeout, "timeout for peers to pick up a round or join")
	fs.DurationVar(&reviewTimeout, "review-timeout", room.DefaultReviewTimeout, "timeout for peers actively reviewing a round")
	fs.IntVar(&maxRounds, "max-rounds", room.DefaultMaxRounds, "soft cap on rounds per human turn")
	fs.DurationVar(&abandonAfter, "abandon-after", room.AbandonThreshold(), "inactivity threshold to treat an unclosed room as abandoned")
	fs.BoolVar(&force, "force", false, "archive an already active room and start fresh")
	if err := fs.Parse(args); err != nil {
		return err
	}

	r, err := room.Resolve(room.LocateOpts{Workspace: cf.workspace, RoomName: cf.roomName, Dir: cf.dir})
	if err != nil {
		return err
	}
	res, err := r.Start(room.StartOpts{
		Agent:         agent,
		Model:         model,
		Effort:        effort,
		Topic:         topic,
		PickupTimeout: pickupTimeout,
		ReviewTimeout: reviewTimeout,
		MaxRounds:     maxRounds,
		AbandonAfter:  abandonAfter,
		Force:         force,
	})
	if err != nil {
		return err
	}

	if cf.asJSON {
		return writeJSON(deps.Stdout, res)
	}
	if res.ArchivedNotice != "" {
		outf(deps.Stdout, "Notice: %s\n", res.ArchivedNotice)
	}
	sel := selectorFlags(cf, r.Loc)
	outf(deps.Stdout, "You are %s (lead) in room %s (workspace: %s); pass --as %s%s to every convene command.\n",
		res.Lead.ID, res.Meta.RoomID, res.Meta.Workspace, res.Lead.ID, sel)
	outf(deps.Stdout, "Room dir: %s\n", r.Loc.RoomDir)
	outf(deps.Stdout, "Deadlines: pickup=%s review=%s max_rounds=%d\n",
		res.Meta.PickupTimeout, res.Meta.ReviewTimeout, res.Meta.MaxRounds)
	if len(res.ExistingPeers) > 0 {
		var ids []string
		for _, p := range res.ExistingPeers {
			if p.Status == room.PeerActive {
				ids = append(ids, p.ID)
			}
		}
		if len(ids) > 0 {
			outf(deps.Stdout, "Waiting peers already joined: %s\n", strings.Join(ids, ", "))
		}
	}
	outf(deps.Stdout, "Next: post a proposal with `convene post --as %s%s --kind proposal --mode <code|plan|answer|mixed> ...` then wait with `convene wait --as %s%s`.\n",
		res.Lead.ID, sel, res.Lead.ID, sel)
	return nil
}

func runJoin(args []string, deps Deps) error {
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	fs.SetOutput(deps.Stderr)
	var cf commonFlags
	bindCommonFlags(fs, &cf)

	var agent, model, effort, focus string
	var abandonAfter time.Duration
	var rejoinAbandoned bool
	fs.StringVar(&agent, "agent", "", "agent harness or vendor (e.g. claude, codex, gemini, pi)")
	fs.StringVar(&model, "model", "", "model name/version (e.g. claude-opus-4.6, gpt-5.4)")
	fs.StringVar(&effort, "effort", "", "optional reasoning effort level (omitted if unknown)")
	fs.StringVar(&focus, "focus", "", "optional focus or human instruction for this peer")
	fs.DurationVar(&abandonAfter, "abandon-after", room.AbandonThreshold(), "inactivity threshold for abandoned room detection")
	fs.BoolVar(&rejoinAbandoned, "rejoin-abandoned", false, "explicitly attach to an abandoned room")
	if err := fs.Parse(args); err != nil {
		return err
	}

	r, err := room.Resolve(room.LocateOpts{Workspace: cf.workspace, RoomName: cf.roomName, Dir: cf.dir})
	if err != nil {
		return err
	}
	res, err := r.Join(room.JoinOpts{
		Agent:           agent,
		Model:           model,
		Effort:          effort,
		Focus:           focus,
		AbandonAfter:    abandonAfter,
		RejoinAbandoned: rejoinAbandoned,
	})
	if err != nil {
		return err
	}

	if cf.asJSON {
		return writeJSON(deps.Stdout, res)
	}
	if res.ArchivedNotice != "" {
		outf(deps.Stdout, "Notice: %s\n", res.ArchivedNotice)
	}
	sel := selectorFlags(cf, r.Loc)
	outf(deps.Stdout, "You are %s (peer) in room %s (workspace: %s); pass --as %s%s to every convene command.\n",
		res.Peer.ID, res.Meta.RoomID, res.Meta.Workspace, res.Peer.ID, sel)
	outf(deps.Stdout, "Room dir: %s\n", r.Loc.RoomDir)
	if r.Loc.IsGitRepo {
		entries, _ := gitinfo.IndexEntryCount(r.Loc.Workspace)
		packKiB, _ := gitinfo.PackSizeKiB(r.Loc.Workspace)
		if warn := formatLargeRepoWarning(entries, packKiB, gitinfo.LargeIndexEntriesThreshold, gitinfo.LargePackThresholdKiB); warn != "" {
			outf(deps.Stdout, "WARNING: %s\n", warn)
		}
	}
	if res.CreatedWaiting {
		outln(deps.Stdout, "Status: created room in waiting-for-lead state.")
	} else if res.Meta.LeadID != "" {
		outf(deps.Stdout, "Lead: %s (round %d, open=%v)\n", res.Meta.LeadID, res.Meta.CurrentRound, res.Meta.RoundOpen)
	}
	if len(res.CatchUpMessages) > 0 {
		outln(deps.Stdout, "\n--- Catch-up messages ---")
		for _, m := range res.CatchUpMessages {
			printMessagePlain(deps.Stdout, m)
		}
	}
	if res.Meta.RoundOpen && res.Meta.CurrentRound > 0 {
		outf(deps.Stdout, "\nAction: marked reviewing round %d. Inspect the immutable target and submit `convene post --as %s%s --kind review --verdict <approve|changes-requested|abstain> ...`.\n",
			res.Meta.CurrentRound, res.Peer.ID, sel)
	} else {
		outf(deps.Stdout, "\nAction: wait for the next proposal with `convene wait --as %s%s`.\n", res.Peer.ID, sel)
	}
	return nil
}

func runPost(args []string, deps Deps) (int, error) {
	fs := flag.NewFlagSet("post", flag.ContinueOnError)
	fs.SetOutput(deps.Stderr)
	var cf commonFlags
	bindCommonFlags(fs, &cf)

	var asID, kind, verdict, outcome, mode, baseRef, to, focus, message, filePath string
	var replyTo, round int
	var rmFile bool
	fs.StringVar(&asID, "as", "", "participant ID (or 'human' for human notes)")
	fs.StringVar(&kind, "kind", "", "message kind: proposal, review, note, final")
	fs.StringVar(&verdict, "verdict", "", "review verdict: approve, changes-requested, abstain")
	fs.StringVar(&outcome, "outcome", "", "final outcome: consensus, override, timeout")
	fs.StringVar(&mode, "mode", "", "proposal mode (required for proposal): code, plan, answer, mixed")
	fs.StringVar(&baseRef, "base", "", "optional git base ref for code review diffs")
	fs.StringVar(&to, "to", "", "optional recipient for note (peer id, lead, peers, all) to wake target")
	fs.IntVar(&replyTo, "reply-to", 0, "optional message sequence number being replied to")
	fs.IntVar(&round, "round", 0, "optional explicit round number for review validation")
	fs.StringVar(&focus, "focus", "", "optional updated focus text for note")
	fs.StringVar(&message, "m", "", "message body text")
	fs.StringVar(&message, "message", "", "message body text")
	fs.StringVar(&filePath, "file", "", "read message body from file path")
	fs.BoolVar(&rmFile, "rm-file", false, "remove --file after posting")
	if err := fs.Parse(args); err != nil {
		return 1, err
	}

	body, err := readBody(message, filePath, fs.Args(), deps.Stdin)
	if err != nil {
		return 1, err
	}
	if strings.TrimSpace(body) == "" {
		if kind == msg.KindReview && verdict == msg.VerdictApprove {
			body = "Approved."
		} else if kind == msg.KindReview && verdict == msg.VerdictAbstain {
			body = "Abstained."
		} else {
			return 1, fmt.Errorf("empty message body: pass -m, --file <path>, or --file - for stdin")
		}
	}

	r, err := room.Resolve(room.LocateOpts{Workspace: cf.workspace, RoomName: cf.roomName, Dir: cf.dir})
	if err != nil {
		return 1, err
	}

	res, err := r.Post(room.PostOpts{
		As:      asID,
		Kind:    kind,
		Verdict: verdict,
		Outcome: outcome,
		Mode:    mode,
		BaseRef: baseRef,
		To:      to,
		ReplyTo: replyTo,
		Round:   round,
		Focus:   focus,
		Body:    body,
	})
	if err != nil {
		var supErr *room.SupersededError
		if errors.As(err, &supErr) {
			if cf.asJSON {
				_ = writeJSON(deps.Stdout, map[string]any{
					"error":            "superseded",
					"attempted_round":  supErr.AttemptedRound,
					"current_round":    supErr.CurrentRound,
					"proposal_seq":     supErr.ProposalSeq,
					"current_messages": supErr.CurrentMessages,
				})
				return 2, nil
			}
			outf(deps.Stdout, "WARNING: round %d was superseded by round %d (proposal #%04d).\n",
				supErr.AttemptedRound, supErr.CurrentRound, supErr.ProposalSeq)
			outf(deps.Stdout, "Your review was NOT counted for round %d. Marked reviewing round %d; review the new proposal below:\n",
				supErr.CurrentRound, supErr.CurrentRound)
			for _, m := range supErr.CurrentMessages {
				printMessagePlain(deps.Stdout, m)
			}
			return 2, nil
		}
		return 1, err
	}

	if rmFile && filePath != "" {
		_ = os.Remove(filePath)
	}

	if cf.asJSON {
		return 0, writeJSON(deps.Stdout, res)
	}
	outf(deps.Stdout, "Posted #%04d (%s, round %d) -> %s\n",
		res.Message.Seq, res.Message.Kind, res.Message.Round, res.Message.Filename)
	if res.Message.TargetCommit != "" {
		outf(deps.Stdout, "Target: %s (%s) ref=%s worktree=%s\n",
			res.Message.TargetCommit, res.Message.TargetKind, res.Message.TargetRef, res.Message.Worktree)
	}
	if res.Warning != "" {
		outf(deps.Stdout, "WARNING: %s\n", res.Warning)
	}
	if res.TraceabilityFooter != "" {
		outf(deps.Stdout, "Traceability: %s\n", res.TraceabilityFooter)
	}
	return 0, nil
}

func runWait(args []string, deps Deps) error {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	fs.SetOutput(deps.Stderr)
	var cf commonFlags
	bindCommonFlags(fs, &cf)

	var asID string
	var after, minPeers int
	var pickupTimeout, reviewTimeout, maxWait, progressInterval time.Duration
	fs.StringVar(&asID, "as", "", "participant ID")
	fs.IntVar(&after, "after", 0, "optional sequence cursor override")
	fs.IntVar(&minPeers, "min-peers", 1, "minimum active peers required before completing a round (lead)")
	fs.DurationVar(&pickupTimeout, "pickup-timeout", 0, "override room pickup timeout (default from room: 3m)")
	fs.DurationVar(&reviewTimeout, "review-timeout", 0, "override room review timeout (default from room: 1h)")
	fs.DurationVar(&maxWait, "max-wait", 0, "per-command wait budget (0 = no idle timeout; use e.g. 9m or 4m for bounded tool timeouts)")
	fs.DurationVar(&progressInterval, "progress", 0, "optional interval to print 1-line status updates to stderr while waiting")
	if err := fs.Parse(args); err != nil {
		return err
	}

	r, err := room.Resolve(room.LocateOpts{Workspace: cf.workspace, RoomName: cf.roomName, Dir: cf.dir})
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	_, err = wait.Run(ctx, r, wait.Options{
		As:               asID,
		After:            after,
		MinPeers:         minPeers,
		PickupTimeout:    pickupTimeout,
		ReviewTimeout:    reviewTimeout,
		MaxWait:          maxWait,
		ProgressInterval: progressInterval,
		OnProgress: func(line string) {
			outf(deps.Stderr, "[convene] %s\n", line)
		},
		Deliver: func(res wait.Result) error {
			return writeWaitResult(deps.Stdout, res, cf.asJSON)
		},
	})
	return err
}

func writeWaitResult(w io.Writer, res wait.Result, asJSON bool) error {
	var buf bytes.Buffer
	if asJSON {
		if err := writeJSON(&buf, res); err != nil {
			return err
		}
	} else {
		outf(&buf, "event: %s\n", res.Event)
		if res.Round > 0 {
			outf(&buf, "round: %d\n", res.Round)
		}
		if res.StatusLine != "" {
			outf(&buf, "status: %s\n", res.StatusLine)
		}
		if res.Reason != "" {
			outf(&buf, "reason: %s\n", res.Reason)
		}
		if len(res.TimedOutPeers) > 0 {
			outf(&buf, "timed_out_peers: %s\n", strings.Join(res.TimedOutPeers, ", "))
		}
		if len(res.Messages) > 0 {
			outln(&buf, "")
			for _, m := range res.Messages {
				printMessagePlain(&buf, m)
			}
		}
	}
	_, err := w.Write(buf.Bytes())
	return err
}

func runRead(args []string, deps Deps) error {
	fs := flag.NewFlagSet("read", flag.ContinueOnError)
	fs.SetOutput(deps.Stderr)
	var cf commonFlags
	bindCommonFlags(fs, &cf)

	var asID string
	var unread, catchup, all bool
	var round, since int
	fs.StringVar(&asID, "as", "", "participant ID (updates cursor and marks open proposal as reviewing for peers)")
	fs.BoolVar(&unread, "unread", false, "read messages after participant's cursor (default when --as is set)")
	fs.BoolVar(&catchup, "catchup", false, "read latest final + current round proposal and reviews")
	fs.BoolVar(&all, "all", false, "read all messages in the room")
	fs.IntVar(&round, "round", 0, "read messages from a specific round")
	fs.IntVar(&since, "since", 0, "read messages with seq > N")
	if err := fs.Parse(args); err != nil {
		return err
	}

	r, err := room.Resolve(room.LocateOpts{Workspace: cf.workspace, RoomName: cf.roomName, Dir: cf.dir})
	if err != nil {
		return err
	}
	meta, peers, allMsgs, err := r.SnapshotState()
	if err != nil {
		return err
	}

	var caller *room.Peer
	if asID != "" {
		if !room.IsValidID(asID) {
			return fmt.Errorf("%w: %q", room.ErrInvalidID, asID)
		}
		for i := range peers {
			if peers[i].ID == asID {
				caller = &peers[i]
				break
			}
		}
		if caller == nil {
			return fmt.Errorf("%w: %q", room.ErrPeerNotFound, asID)
		}
	}

	unreadMode := false
	var selected []msg.Message
	switch {
	case all:
		selected = allMsgs
	case round > 0:
		for _, m := range allMsgs {
			if m.Round == round {
				selected = append(selected, m)
			}
		}
	case since > 0:
		for _, m := range allMsgs {
			if m.Seq > since {
				selected = append(selected, m)
			}
		}
	case catchup:
		selected = room.SelectCatchUp(meta, allMsgs, asID)
	case unread || caller != nil:
		unreadMode = true
		cursor := 0
		if caller != nil {
			cursor = caller.Cursor
		}
		for _, m := range allMsgs {
			if m.Seq > cursor {
				selected = append(selected, m)
			}
		}
	default:
		selected = room.SelectCatchUp(meta, allMsgs, "")
	}

	if caller != nil {
		now := time.Now().UTC()
		maxSeq := caller.Cursor
		sawOpenProposal := false
		for _, m := range selected {
			if m.Seq > maxSeq {
				maxSeq = m.Seq
			}
			if meta.RoundOpen && m.Kind == msg.KindProposal && m.Round == meta.CurrentRound {
				sawOpenProposal = true
			}
		}
		if caller.Role == msg.RolePeer && sawOpenProposal && caller.LastReviewedRound < meta.CurrentRound {
			_, _ = r.MarkReviewing(caller.ID, meta.CurrentRound, maxSeq, now)
		} else if maxSeq > caller.Cursor {
			_ = r.AdvanceCursor(caller.ID, maxSeq, now)
		}
	}

	if cf.asJSON {
		if selected == nil {
			selected = []msg.Message{}
		}
		return writeJSON(deps.Stdout, selected)
	}
	if len(selected) == 0 {
		if unreadMode && caller != nil {
			if meta.CurrentRound > 0 {
				outf(deps.Stdout, "(no unread messages; cursor is at #%04d, round %d - pass --round %d or --catchup to re-read)\n",
					caller.Cursor, meta.CurrentRound, meta.CurrentRound)
			} else {
				outf(deps.Stdout, "(no unread messages; cursor is at #%04d)\n", caller.Cursor)
			}
			return nil
		}
		outln(deps.Stdout, "(no matching messages)")
		return nil
	}
	for _, m := range selected {
		printMessagePlain(deps.Stdout, m)
	}
	return nil
}

func runStatus(args []string, deps Deps) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(deps.Stderr)
	var cf commonFlags
	bindCommonFlags(fs, &cf)

	var asID string
	var abandonAfter time.Duration
	fs.StringVar(&asID, "as", "", "optional participant ID (accepted for consistency with other commands)")
	fs.DurationVar(&abandonAfter, "abandon-after", room.AbandonThreshold(), "inactivity threshold for abandoned status")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if asID != "" && !room.IsValidID(asID) {
		return fmt.Errorf("%w: %q", room.ErrInvalidID, asID)
	}

	r, err := room.Resolve(room.LocateOpts{Workspace: cf.workspace, RoomName: cf.roomName, Dir: cf.dir})
	if err != nil {
		return err
	}
	meta, peers, allMsgs, err := r.SnapshotState()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	abandoned := meta.IsAbandoned(now, abandonAfter)
	summary := room.ComputeRoundSummary(meta, peers, allMsgs)

	var currentProposal *msg.Message
	for i := len(allMsgs) - 1; i >= 0; i-- {
		if allMsgs[i].Kind == msg.KindProposal && allMsgs[i].Round == meta.CurrentRound {
			m := allMsgs[i]
			currentProposal = &m
			break
		}
	}

	if cf.asJSON {
		return writeJSON(deps.Stdout, map[string]any{
			"room":             meta,
			"room_dir":         r.Loc.RoomDir,
			"abandoned":        abandoned,
			"peers":            peers,
			"message_count":    len(allMsgs),
			"current_proposal": currentProposal,
			"round_summary":    summary.FormatOneLine(now, meta.PickupTimeout, meta.ReviewTimeout),
		})
	}

	statusStr := meta.Status
	if abandoned {
		statusStr += fmt.Sprintf(" (ABANDONED: inactive for %s)", now.Sub(meta.LastActivityAt).Truncate(time.Minute))
	}
	outf(deps.Stdout, "Room:      %s\n", meta.RoomID)
	outf(deps.Stdout, "Dir:       %s\n", r.Loc.RoomDir)
	outf(deps.Stdout, "Workspace: %s\n", meta.Workspace)
	if meta.Topic != "" {
		outf(deps.Stdout, "Topic:     %s\n", meta.Topic)
	}
	outf(deps.Stdout, "Status:    %s\n", statusStr)
	outf(deps.Stdout, "Round:     %d (open=%v, messages=%d)\n", meta.CurrentRound, meta.RoundOpen, len(allMsgs))
	outf(deps.Stdout, "Deadlines: pickup=%s review=%s max_rounds=%d\n", meta.PickupTimeout, meta.ReviewTimeout, meta.MaxRounds)
	if currentProposal != nil && currentProposal.TargetCommit != "" {
		outf(deps.Stdout, "Target:    %s (%s) ref=%s worktree=%s\n",
			currentProposal.TargetCommit, currentProposal.TargetKind, currentProposal.TargetRef, currentProposal.Worktree)
	}
	if meta.CurrentRound > 0 {
		outf(deps.Stdout, "Summary:   %s\n", summary.FormatOneLine(now, meta.PickupTimeout, meta.ReviewTimeout))
	}

	outln(deps.Stdout, "\nParticipants:")
	if len(peers) == 0 {
		outln(deps.Stdout, "  (none)")
		return nil
	}
	for _, p := range peers {
		var metaParts []string
		metaParts = append(metaParts, p.Role, p.Status)
		if p.Model != "" {
			metaParts = append(metaParts, "model="+p.Model)
		}
		if p.Effort != "" {
			metaParts = append(metaParts, "effort="+p.Effort)
		}
		if p.Role == msg.RolePeer && meta.CurrentRound > 0 {
			if m, ok := summary.VerdictsByPeer[p.ID]; ok {
				metaParts = append(metaParts, fmt.Sprintf("r%d=%s", meta.CurrentRound, m.Verdict))
			} else if p.Status == room.PeerActive && p.ReviewingRound == meta.CurrentRound {
				metaParts = append(metaParts, fmt.Sprintf("r%d=reviewing(%s)", meta.CurrentRound, now.Sub(p.PickedUpAt).Truncate(time.Second)))
			} else if p.Status == room.PeerActive && meta.RoundOpen {
				metaParts = append(metaParts, fmt.Sprintf("r%d=not-picked-up", meta.CurrentRound))
			}
		}
		outf(deps.Stdout, "  - %s [%s]\n", p.ID, strings.Join(metaParts, ", "))
		if p.Focus != "" {
			outf(deps.Stdout, "      focus:       %s\n", p.Focus)
		}
		if p.LastAction != "" {
			ago := now.Sub(p.LastSeen).Truncate(time.Second)
			if ago < 0 {
				ago = 0
			}
			outf(deps.Stdout, "      last_action: %s (%s ago)\n", p.LastAction, ago)
		}
	}
	return nil
}

func runLeave(args []string, deps Deps) error {
	fs := flag.NewFlagSet("leave", flag.ContinueOnError)
	fs.SetOutput(deps.Stderr)
	var cf commonFlags
	bindCommonFlags(fs, &cf)

	var asID, reason string
	fs.StringVar(&asID, "as", "", "participant ID")
	fs.StringVar(&reason, "m", "", "optional leave reason")
	fs.StringVar(&reason, "message", "", "optional leave reason")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if asID == "" {
		return fmt.Errorf("--as <id> is required")
	}
	if reason == "" && len(fs.Args()) > 0 {
		reason = strings.Join(fs.Args(), " ")
	}

	r, err := room.Resolve(room.LocateOpts{Workspace: cf.workspace, RoomName: cf.roomName, Dir: cf.dir})
	if err != nil {
		return err
	}
	m, err := r.Leave(asID, reason, nil)
	if err != nil {
		return err
	}
	if cf.asJSON {
		return writeJSON(deps.Stdout, m)
	}
	outf(deps.Stdout, "%s left room %s (#%04d).\n", asID, r.Loc.RoomID, m.Seq)
	return nil
}

func runClose(args []string, deps Deps) error {
	fs := flag.NewFlagSet("close", flag.ContinueOnError)
	fs.SetOutput(deps.Stderr)
	var cf commonFlags
	bindCommonFlags(fs, &cf)

	var asID, summary string
	var force bool
	fs.StringVar(&asID, "as", "", "lead participant ID (or 'human')")
	fs.StringVar(&summary, "m", "", "optional closing summary")
	fs.StringVar(&summary, "message", "", "optional closing summary")
	fs.BoolVar(&force, "force", false, "allow closing even if caller is not the lead")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if summary == "" && len(fs.Args()) > 0 {
		summary = strings.Join(fs.Args(), " ")
	}

	r, err := room.Resolve(room.LocateOpts{Workspace: cf.workspace, RoomName: cf.roomName, Dir: cf.dir})
	if err != nil {
		return err
	}
	m, err := r.Close(asID, summary, force, nil)
	if err != nil {
		return err
	}
	if cf.asJSON {
		return writeJSON(deps.Stdout, m)
	}
	outf(deps.Stdout, "Closed room %s (#%04d) and cleaned up local refs/convene/%s/.\n", r.Loc.RoomID, m.Seq, r.Loc.RoomID)
	return nil
}

func runWatch(args []string, deps Deps) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(deps.Stderr)
	var cf commonFlags
	bindCommonFlags(fs, &cf)

	var fromStart, noColor bool
	fs.BoolVar(&fromStart, "from-start", false, "replay all messages from #0001")
	fs.BoolVar(&noColor, "no-color", false, "disable ANSI color output")
	if err := fs.Parse(args); err != nil {
		return err
	}

	r, err := room.Resolve(room.LocateOpts{Workspace: cf.workspace, RoomName: cf.roomName, Dir: cf.dir})
	if err != nil {
		return err
	}

	color := !noColor && os.Getenv("NO_COLOR") == ""
	if f, ok := deps.Stdout.(*os.File); ok {
		if fi, err := f.Stat(); err == nil && (fi.Mode()&os.ModeCharDevice) == 0 {
			color = false
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return watch.Run(ctx, r, watch.Options{
		FromStart: fromStart,
		Color:     color,
		Out:       deps.Stdout,
	})
}

func runInstallSkill(args []string, deps Deps) error {
	fl := flag.NewFlagSet("install-skill", flag.ContinueOnError)
	fl.SetOutput(deps.Stderr)
	var dest string
	fl.StringVar(&dest, "dest", "", "custom destination directory for SKILL.md and PROTOCOL.md")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if deps.SkillFS == nil {
		return fmt.Errorf("embedded skill files unavailable")
	}

	home, err := os.UserHomeDir()
	if err != nil && dest == "" {
		return fmt.Errorf("resolve home directory: %w", err)
	}

	var targets []string
	if dest != "" {
		targets = []string{dest}
	} else {
		arg := "all"
		if fl.NArg() > 0 {
			arg = strings.ToLower(strings.TrimSpace(fl.Arg(0)))
		}
		targetMap := map[string]string{
			"claude": filepath.Join(home, ".claude", "skills", "convene"),
			"codex":  filepath.Join(home, ".codex", "skills", "convene"),
			"agents": filepath.Join(home, ".agents", "skills", "convene"),
			"pi":     filepath.Join(home, ".pi", "agent", "skills", "convene"),
		}
		if arg == "all" {
			// Codex, Antigravity/Gemini, and pi all discover ~/.agents/skills;
			// installing claude + agents avoids duplicate-skill warnings.
			// Keep codex and pi as explicit targets for setups that do not scan ~/.agents/skills.
			targets = []string{targetMap["claude"], targetMap["agents"]}
		} else if p, ok := targetMap[arg]; ok {
			targets = []string{p}
		} else {
			return fmt.Errorf("unknown target %q (choose: claude, codex, agents, pi, all, or use --dest <dir>)", arg)
		}
	}

	for _, dir := range targets {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
		for _, name := range []string{"SKILL.md", "PROTOCOL.md"} {
			data, err := fs.ReadFile(deps.SkillFS, name)
			if err != nil {
				return fmt.Errorf("read embedded %s: %w", name, err)
			}
			outPath := filepath.Join(dir, name)
			if err := os.WriteFile(outPath, data, 0644); err != nil {
				return fmt.Errorf("write %s: %w", outPath, err)
			}
		}
		outf(deps.Stdout, "Installed convene skill -> %s\n", dir)
	}
	return nil
}

func readBody(message, filePath string, positional []string, stdin io.Reader) (string, error) {
	if message != "" {
		return message, nil
	}
	if filePath != "" {
		if filePath == "-" {
			if stdin == nil {
				return "", nil
			}
			data, err := io.ReadAll(stdin)
			return string(data), err
		}
		data, err := os.ReadFile(filePath)
		if err != nil {
			return "", fmt.Errorf("read --file %s: %w", filePath, err)
		}
		return string(data), nil
	}
	if len(positional) > 0 {
		return strings.Join(positional, " "), nil
	}
	return "", nil
}

func printMessagePlain(w io.Writer, m msg.Message) {
	var tags []string
	if m.Round > 0 {
		tags = append(tags, fmt.Sprintf("round=%d", m.Round))
	}
	tags = append(tags, "kind="+m.Kind)
	if m.Mode != "" {
		tags = append(tags, "mode="+m.Mode)
	}
	if m.Verdict != "" {
		tags = append(tags, "verdict="+m.Verdict)
	}
	if m.Outcome != "" {
		tags = append(tags, "outcome="+m.Outcome)
	}
	if m.To != "" {
		tags = append(tags, "to="+m.To)
	}
	if m.ReplyTo > 0 {
		tags = append(tags, fmt.Sprintf("reply_to=%d", m.ReplyTo))
	}
	outf(w, "=== #%04d %s (%s) [%s] %s ===\n",
		m.Seq, m.From, m.Role, strings.Join(tags, " "), m.Timestamp.UTC().Format(time.RFC3339))
	if m.TargetCommit != "" {
		outf(w, "target_commit: %s (%s)\n", m.TargetCommit, m.TargetKind)
		if m.TargetRef != "" {
			outf(w, "target_ref: %s\n", m.TargetRef)
		}
		if m.Worktree != "" {
			outf(w, "worktree: %s\n", m.Worktree)
		}
		if m.GitBase != "" && m.GitBase != m.TargetCommit {
			outf(w, "git_base: %s\n", m.GitBase)
		}
		if len(m.ChangedFiles) > 0 {
			outf(w, "changed_files: %s\n", strings.Join(m.ChangedFiles, ", "))
		}
	}
	if strings.TrimSpace(m.Body) != "" {
		outln(w, m.Body)
	}
	outln(w, "")
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func outf(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

func outln(w io.Writer, args ...any) {
	_, _ = fmt.Fprintln(w, args...)
}

func outstr(w io.Writer, s string) {
	_, _ = fmt.Fprint(w, s)
}

func selectorFlags(cf commonFlags, loc room.Location) string {
	switch {
	case cf.dir != "":
		return " --dir " + shellArg(loc.RoomDir)
	case cf.roomName != "":
		return " --room " + shellArg(cf.roomName)
	case cf.workspace != "":
		return " -C " + shellArg(loc.Workspace)
	default:
		return ""
	}
}

func shellArg(s string) string {
	if s == "" {
		return "''"
	}
	if !strings.ContainsAny(s, " \t\n\"'\\$&|;<>()*?[]{}!#~`") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func formatLargeRepoWarning(entries uint32, sizePackKiB int64, entryLimit uint32, packLimitKiB int64) string {
	var reasons []string
	if entryLimit > 0 && entries > entryLimit {
		reasons = append(reasons, fmt.Sprintf("%d tracked files", entries))
	}
	if packLimitKiB > 0 && sizePackKiB > packLimitKiB {
		reasons = append(reasons, fmt.Sprintf("size-pack %.1f GiB", float64(sizePackKiB)/(1024*1024)))
	}
	if len(reasons) == 0 {
		return ""
	}
	return fmt.Sprintf("large git repository (%s); warn the human before creating a full worktree, or use a sparse worktree (`git -C <worktree> worktree add --no-checkout --detach <wt> <target_commit> && git -C <wt> sparse-checkout set --cone <dirs-of-changed_files> && git -C <wt> checkout`).", strings.Join(reasons, ", "))
}

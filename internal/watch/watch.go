package watch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/bpineau/convene/internal/msg"
	"github.com/bpineau/convene/internal/room"
)

// Options configures `convene watch`.
type Options struct {
	FromStart    bool
	PollInterval time.Duration
	Color        bool
	Out          io.Writer
}

const (
	ansiReset  = "\033[0m"
	ansiBold   = "\033[1m"
	ansiDim    = "\033[2m"
	ansiRed    = "\033[31m"
	ansiGreen  = "\033[32m"
	ansiYellow = "\033[33m"
	ansiBlue   = "\033[34m"
	ansiCyan   = "\033[36m"
)

// Run streams room messages and status transitions to opts.Out until ctx is canceled or room closes.
func Run(ctx context.Context, r *room.Room, opts Options) error {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	poll := opts.PollInterval
	if poll <= 0 {
		poll = 250 * time.Millisecond
	}

	outf(out, "%sWatching room %s (%s)%s\n", c(opts.Color, ansiDim), r.Loc.RoomID, r.Loc.RoomDir, c(opts.Color, ansiReset))

	lastSeq := 0
	initialized := false
	printedWaiting := false
	msgCache := make(map[string]msg.Message)
	lastFP := ""

	render := func() (bool, error) {
		fp := r.Fingerprint()
		if initialized && fp == lastFP {
			return false, nil
		}
		meta, peers, msgs, err := r.SnapshotStateCached(msgCache)
		if err != nil {
			if errors.Is(err, room.ErrRoomNotFound) {
				if !printedWaiting {
					outf(out, "%sWaiting for room to be created...%s\n", c(opts.Color, ansiDim), c(opts.Color, ansiReset))
					printedWaiting = true
				}
				return false, nil
			}
			return false, err
		}
		lastFP = fp

		if !initialized {
			initialized = true
			if !opts.FromStart && len(msgs) > 0 {
				// Start from current round (or last 3 messages if no proposal yet).
				startSeq := meta.LastProposalSeq
				if startSeq == 0 && len(msgs) > 3 {
					startSeq = msgs[len(msgs)-3].Seq
				}
				for _, m := range msgs {
					if m.Seq < startSeq {
						lastSeq = m.Seq
					}
				}
			}
		}

		printedAny := false
		for _, m := range msgs {
			if m.Seq <= lastSeq {
				continue
			}
			printMessage(out, m, opts.Color)
			lastSeq = m.Seq
			printedAny = true
		}

		if printedAny && meta.RoundOpen && meta.CurrentRound > 0 {
			summary := room.ComputeRoundSummary(meta, peers, msgs)
			outf(out, "%s[status] %s%s\n",
				c(opts.Color, ansiDim),
				summary.FormatOneLine(time.Now().UTC(), meta.PickupTimeout, meta.ReviewTimeout),
				c(opts.Color, ansiReset))
		}

		if meta.Status == room.StatusClosed {
			outf(out, "%s[closed] Room %s closed.%s\n", c(opts.Color, ansiDim), meta.RoomID, c(opts.Color, ansiReset))
			return true, nil
		}
		return false, nil
	}

	if done, err := render(); err != nil || done {
		return err
	}

	ticker := time.NewTicker(poll)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if done, err := render(); err != nil || done {
				return err
			}
		}
	}
}

func printMessage(out io.Writer, m msg.Message, color bool) {
	ts := m.Timestamp.Local().Format("15:04:05")
	roleColor := ansiCyan
	switch m.Role {
	case msg.RoleLead:
		roleColor = ansiBlue
	case msg.RoleHuman:
		roleColor = ansiYellow
	}

	var badges []string
	if m.Round > 0 {
		badges = append(badges, fmt.Sprintf("r%d", m.Round))
	}
	badges = append(badges, m.Kind)
	if m.Mode != "" {
		badges = append(badges, m.Mode)
	}
	if m.Verdict != "" {
		vColor := ansiYellow
		switch m.Verdict {
		case msg.VerdictApprove:
			vColor = ansiGreen
		case msg.VerdictChangesRequested:
			vColor = ansiRed
		}
		badges = append(badges, c(color, vColor+ansiBold)+strings.ToUpper(m.Verdict)+c(color, ansiReset))
	}
	if m.Outcome != "" {
		badges = append(badges, "outcome="+m.Outcome)
	}
	if m.To != "" {
		badges = append(badges, "to="+m.To)
	}

	outf(out, "\n%s#%04d%s %s%s%s %s%s %s%s [%s]\n",
		c(color, ansiBold), m.Seq, c(color, ansiReset),
		c(color, ansiDim), ts, c(color, ansiReset),
		c(color, roleColor+ansiBold), strings.ToUpper(m.Role), m.From, c(color, ansiReset),
		strings.Join(badges, " | "),
	)
	if m.TargetCommit != "" {
		short := m.TargetCommit
		if len(short) > 12 {
			short = short[:12]
		}
		outf(out, "%starget: %s (%s) ref=%s worktree=%s%s\n",
			c(color, ansiDim), short, m.TargetKind, m.TargetRef, m.Worktree, c(color, ansiReset))
	}
	if strings.TrimSpace(m.Body) != "" {
		outln(out, m.Body)
	}
}

func outf(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

func outln(w io.Writer, args ...any) {
	_, _ = fmt.Fprintln(w, args...)
}

func c(enabled bool, code string) string {
	if !enabled {
		return ""
	}
	return code
}

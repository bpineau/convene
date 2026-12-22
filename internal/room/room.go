package room

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bpineau/convene/internal/gitinfo"
	"github.com/bpineau/convene/internal/msg"
)

const (
	StatusWaitingForLead = "waiting-for-lead"
	StatusActive         = "active"
	StatusClosed         = "closed"

	PeerActive = "active"
	PeerStale  = "stale"
	PeerLeft   = "left"

	DefaultPickupTimeout = 3 * time.Minute
	DefaultReviewTimeout = 60 * time.Minute
	DefaultMaxRounds     = 3
	DefaultAbandonAfter  = 4 * time.Hour
)

var (
	ErrRoomNotFound  = errors.New("room does not exist (if the room is in another directory or named, pass -C <workspace> or --room <name>)")
	ErrRoomAbandoned = errors.New("room is abandoned")
	ErrRoomClosed    = errors.New("room is closed")
	ErrPeerNotFound  = errors.New("participant not found")
	ErrInvalidID     = errors.New("invalid participant ID")
)

// IsValidID reports whether id matches the safe slug charset [a-z0-9][a-z0-9-]* (max 128 chars).
func IsValidID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	if id[0] == '-' || id[len(id)-1] == '-' {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

// SupersededError is returned when a peer attempts to post a review against an outdated round.
type SupersededError struct {
	AttemptedRound  int
	CurrentRound    int
	ProposalSeq     int
	CurrentMessages []msg.Message
}

func (e *SupersededError) Error() string {
	return fmt.Sprintf("round %d was superseded by round %d (proposal #%04d); review not counted", e.AttemptedRound, e.CurrentRound, e.ProposalSeq)
}

// LocateOpts controls how a room directory and ID are resolved.
type LocateOpts struct {
	Workspace string
	RoomName  string
	Dir       string
}

// Location holds the resolved room coordinates on disk.
type Location struct {
	RoomID       string
	RoomDir      string
	Workspace    string
	GitCommonDir string
	IsGitRepo    bool
}

// Meta is persisted in room.json.
type Meta struct {
	RoomID           string        `json:"room_id"`
	Workspace        string        `json:"workspace"`
	GitCommonDir     string        `json:"git_common_dir,omitempty"`
	StartHead        string        `json:"start_head,omitempty"`
	LastTargetCommit string        `json:"last_target_commit,omitempty"`
	Topic            string        `json:"topic,omitempty"`
	Status           string        `json:"status"`
	LeadID           string        `json:"lead_id,omitempty"`
	CurrentRound     int           `json:"current_round"`
	RoundOpen        bool          `json:"round_open"`
	RoundStartedAt   time.Time     `json:"round_started_at,omitempty"`
	LastProposalSeq  int           `json:"last_proposal_seq,omitempty"`
	LastFinalSeq     int           `json:"last_final_seq,omitempty"`
	NextSeq          int           `json:"next_seq"`
	PickupTimeout    time.Duration `json:"pickup_timeout"`
	ReviewTimeout    time.Duration `json:"review_timeout"`
	MaxRounds        int           `json:"max_rounds"`
	CreatedAt        time.Time     `json:"created_at"`
	LastActivityAt   time.Time     `json:"last_activity_at"`
	ClosedAt         time.Time     `json:"closed_at,omitempty"`
}

// IsAbandoned reports whether an unclosed room has been inactive longer than threshold.
func (m Meta) IsAbandoned(now time.Time, threshold time.Duration) bool {
	if m.Status == StatusClosed || threshold <= 0 {
		return false
	}
	ref := m.LastActivityAt
	if ref.IsZero() {
		ref = m.CreatedAt
	}
	if ref.IsZero() {
		return false
	}
	return now.Sub(ref) >= threshold
}

// Peer is persisted in peers/<id>.json.
type Peer struct {
	ID                  string    `json:"id"`
	Role                string    `json:"role"`
	Agent               string    `json:"agent,omitempty"`
	Model               string    `json:"model,omitempty"`
	Effort              string    `json:"effort,omitempty"`
	Focus               string    `json:"focus,omitempty"`
	Status              string    `json:"status"`
	Cursor              int       `json:"cursor"`
	ReviewingRound      int       `json:"reviewing_round,omitempty"`
	PickedUpAt          time.Time `json:"picked_up_at,omitempty"`
	LastRoundActivityAt time.Time `json:"last_round_activity_at,omitempty"`
	LastReviewedRound   int       `json:"last_reviewed_round,omitempty"`
	LastVerdict         string    `json:"last_verdict,omitempty"`
	LastVerdictRound    int       `json:"last_verdict_round,omitempty"`
	LastAction          string    `json:"last_action,omitempty"`
	JoinedAt            time.Time `json:"joined_at"`
	LastSeen            time.Time `json:"last_seen"`
	LeftAt              time.Time `json:"left_at,omitempty"`
}

// Room is a handle to a convene room directory.
type Room struct {
	Loc Location
}

// AbandonThreshold returns the configured abandoned-room inactivity duration.
func AbandonThreshold() time.Duration {
	if raw := os.Getenv("CONVENE_ABANDON_AFTER"); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return DefaultAbandonAfter
}

// Resolve computes the canonical room location from workspace / --room / --dir flags.
func Resolve(opts LocateOpts) (*Room, error) {
	ws := opts.Workspace
	if ws == "" {
		var err error
		ws, err = os.Getwd()
		if err != nil {
			return nil, fmt.Errorf("getwd: %w", err)
		}
	}
	absWS, err := filepath.Abs(ws)
	if err != nil {
		return nil, fmt.Errorf("abs workspace: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(absWS); err == nil {
		absWS = resolved
	}

	ginfo, _ := gitinfo.Inspect(absWS)

	if opts.Dir != "" {
		absDir, err := filepath.Abs(opts.Dir)
		if err != nil {
			return nil, fmt.Errorf("abs dir: %w", err)
		}
		roomID := sanitizeSlug(filepath.Base(absDir))
		if roomID == "" {
			roomID = "room"
		}
		return &Room{Loc: Location{
			RoomID:       roomID,
			RoomDir:      absDir,
			Workspace:    absWS,
			GitCommonDir: ginfo.CommonDir,
			IsGitRepo:    ginfo.IsRepo,
		}}, nil
	}

	baseDir := DefaultBaseDir()
	if err := ensureSecureDir(baseDir); err != nil {
		return nil, err
	}
	roomsRoot := filepath.Join(baseDir, "rooms")
	if err := os.MkdirAll(roomsRoot, 0700); err != nil {
		return nil, fmt.Errorf("create rooms dir: %w", err)
	}

	var roomID string
	if opts.RoomName != "" {
		slug := sanitizeSlug(opts.RoomName)
		if slug == "" {
			return nil, fmt.Errorf("invalid room name %q", opts.RoomName)
		}
		roomID = "room-" + slug
	} else {
		keySource := absWS
		prefix := sanitizeSlug(filepath.Base(absWS))
		if ginfo.IsRepo && ginfo.CommonDir != "" {
			keySource = ginfo.CommonDir
			prefix = sanitizeSlug(ginfo.RepoName)
		}
		if prefix == "" {
			prefix = "workspace"
		}
		sum := sha256.Sum256([]byte(keySource))
		hash8 := hex.EncodeToString(sum[:4])
		roomID = prefix + "-" + hash8
	}

	return &Room{Loc: Location{
		RoomID:       roomID,
		RoomDir:      filepath.Join(roomsRoot, roomID),
		Workspace:    absWS,
		GitCommonDir: ginfo.CommonDir,
		IsGitRepo:    ginfo.IsRepo,
	}}, nil
}

func (r *Room) metaPath() string    { return filepath.Join(r.Loc.RoomDir, "room.json") }
func (r *Room) peersDir() string    { return filepath.Join(r.Loc.RoomDir, "peers") }
func (r *Room) messagesDir() string { return filepath.Join(r.Loc.RoomDir, "messages") }
func (r *Room) archiveDir() string  { return filepath.Join(r.Loc.RoomDir, "archive") }
func (r *Room) peerPath(id string) string {
	return filepath.Join(r.peersDir(), id+".json")
}

// MessagesDir returns the room's messages directory path.
func (r *Room) MessagesDir() string { return r.messagesDir() }

// Exists reports whether room.json currently exists on disk.
func (r *Room) Exists() bool {
	_, err := os.Stat(r.metaPath())
	return err == nil
}

// StartOpts configures `convene start`.
type StartOpts struct {
	Agent         string
	Model         string
	Effort        string
	Topic         string
	PickupTimeout time.Duration
	ReviewTimeout time.Duration
	MaxRounds     int
	AbandonAfter  time.Duration
	Force         bool
	Now           func() time.Time
}

// StartResult is returned by Start.
type StartResult struct {
	Meta           Meta   `json:"meta"`
	Lead           Peer   `json:"lead"`
	ExistingPeers  []Peer `json:"existing_peers,omitempty"`
	ArchivedNotice string `json:"archived_notice,omitempty"`
	ClaimedWaiting bool   `json:"claimed_waiting,omitempty"`
}

// Start initializes a new room (or claims lead in a waiting-for-lead room).
// Closed or abandoned rooms are archived first (with a clear notice if abandoned).
func (r *Room) Start(opts StartOpts) (StartResult, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	now := nowFn().UTC()

	abandonAfter := opts.AbandonAfter
	if abandonAfter <= 0 {
		abandonAfter = AbandonThreshold()
	}
	pickup := opts.PickupTimeout
	if pickup <= 0 {
		pickup = DefaultPickupTimeout
	}
	review := opts.ReviewTimeout
	if review <= 0 {
		review = DefaultReviewTimeout
	}
	maxRounds := opts.MaxRounds
	if maxRounds <= 0 {
		maxRounds = DefaultMaxRounds
	}

	lock, err := acquireLock(r.Loc.RoomDir)
	if err != nil {
		return StartResult{}, err
	}
	defer lock.Release()

	var res StartResult
	existing, err := r.readMetaUnlocked()
	if err == nil {
		switch {
		case existing.Status == StatusClosed:
			archPath, err := r.archiveUnlocked(existing, now)
			if err != nil {
				return StartResult{}, err
			}
			res.ArchivedNotice = fmt.Sprintf("archived previous closed room to %s", archPath)
		case existing.IsAbandoned(now, abandonAfter):
			inactive := now.Sub(existing.LastActivityAt).Truncate(time.Minute)
			archPath, err := r.archiveUnlocked(existing, now)
			if err != nil {
				return StartResult{}, err
			}
			res.ArchivedNotice = fmt.Sprintf("archived abandoned room (inactive %s, previous lead: %s, round %d) to %s",
				inactive, emptyDash(existing.LeadID), existing.CurrentRound, archPath)
		case existing.Status == StatusWaitingForLead && existing.LeadID == "":
			// Claim lead in an existing room created by an early-joining peer.
			if err := r.ensureSubdirsUnlocked(); err != nil {
				return StartResult{}, err
			}
			peers, err := r.readPeersUnlocked()
			if err != nil {
				return StartResult{}, err
			}
			leadID := allocateID(peers, opts.Agent, opts.Model, opts.Effort)
			lead := Peer{
				ID:         leadID,
				Role:       msg.RoleLead,
				Agent:      opts.Agent,
				Model:      opts.Model,
				Effort:     opts.Effort,
				Status:     PeerActive,
				Cursor:     existing.NextSeq - 1,
				LastAction: "started room as lead",
				JoinedAt:   now,
				LastSeen:   now,
			}
			if lead.Cursor < 0 {
				lead.Cursor = 0
			}
			existing.Status = StatusActive
			existing.LeadID = leadID
			if existing.StartHead == "" && r.Loc.IsGitRepo {
				existing.StartHead = gitinfo.HeadCommit(r.Loc.Workspace)
			}
			if opts.Topic != "" {
				existing.Topic = opts.Topic
			}
			existing.PickupTimeout = pickup
			existing.ReviewTimeout = review
			existing.MaxRounds = maxRounds
			existing.LastActivityAt = now

			seq := nextSeqForMeta(&existing)
			joinMsg := msg.Message{
				Seq:       seq,
				From:      leadID,
				Role:      msg.RoleLead,
				Model:     opts.Model,
				Effort:    opts.Effort,
				Kind:      msg.KindJoin,
				Timestamp: now,
				Body:      formatStartBody(opts.Topic),
			}
			if _, err := msg.WriteAtomic(r.messagesDir(), joinMsg); err != nil {
				return StartResult{}, err
			}
			lead.Cursor = seq
			if err := r.writePeerUnlocked(lead); err != nil {
				return StartResult{}, err
			}
			if err := r.writeMetaUnlocked(existing); err != nil {
				return StartResult{}, err
			}
			res.Meta = existing
			res.Lead = lead
			res.ExistingPeers = filterRole(peers, msg.RolePeer)
			res.ClaimedWaiting = true
			return res, nil
		default:
			if !opts.Force {
				return StartResult{}, fmt.Errorf("room %s already has active lead %s (round %d); use --room <name> for a separate session, `convene join` to join as peer, or --force to archive and restart",
					existing.RoomID, existing.LeadID, existing.CurrentRound)
			}
			archPath, err := r.archiveUnlocked(existing, now)
			if err != nil {
				return StartResult{}, err
			}
			res.ArchivedNotice = fmt.Sprintf("archived active room (--force, previous lead: %s) to %s", existing.LeadID, archPath)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return StartResult{}, err
	}

	if err := r.ensureSubdirsUnlocked(); err != nil {
		return StartResult{}, err
	}

	leadID := allocateID(nil, opts.Agent, opts.Model, opts.Effort)
	startHead := ""
	if r.Loc.IsGitRepo {
		startHead = gitinfo.HeadCommit(r.Loc.Workspace)
	}
	meta := Meta{
		RoomID:         r.Loc.RoomID,
		Workspace:      r.Loc.Workspace,
		GitCommonDir:   r.Loc.GitCommonDir,
		StartHead:      startHead,
		Topic:          opts.Topic,
		Status:         StatusActive,
		LeadID:         leadID,
		NextSeq:        1,
		PickupTimeout:  pickup,
		ReviewTimeout:  review,
		MaxRounds:      maxRounds,
		CreatedAt:      now,
		LastActivityAt: now,
	}
	seq := nextSeqForMeta(&meta)
	lead := Peer{
		ID:         leadID,
		Role:       msg.RoleLead,
		Agent:      opts.Agent,
		Model:      opts.Model,
		Effort:     opts.Effort,
		Status:     PeerActive,
		Cursor:     seq,
		LastAction: "started room as lead",
		JoinedAt:   now,
		LastSeen:   now,
	}
	joinMsg := msg.Message{
		Seq:       seq,
		From:      leadID,
		Role:      msg.RoleLead,
		Model:     opts.Model,
		Effort:    opts.Effort,
		Kind:      msg.KindJoin,
		Timestamp: now,
		Body:      formatStartBody(opts.Topic),
	}
	if _, err := msg.WriteAtomic(r.messagesDir(), joinMsg); err != nil {
		return StartResult{}, err
	}
	if err := r.writePeerUnlocked(lead); err != nil {
		return StartResult{}, err
	}
	if err := r.writeMetaUnlocked(meta); err != nil {
		return StartResult{}, err
	}

	res.Meta = meta
	res.Lead = lead
	return res, nil
}

// JoinOpts configures `convene join`.
type JoinOpts struct {
	Agent           string
	Model           string
	Effort          string
	Focus           string
	AbandonAfter    time.Duration
	RejoinAbandoned bool
	Now             func() time.Time
}

// JoinResult is returned by Join.
type JoinResult struct {
	Meta            Meta          `json:"meta"`
	Peer            Peer          `json:"peer"`
	CatchUpMessages []msg.Message `json:"catch_up_messages,omitempty"`
	ArchivedNotice  string        `json:"archived_notice,omitempty"`
	CreatedWaiting  bool          `json:"created_waiting,omitempty"`
}

// Join registers a new peer in the room (archiving any previously closed room
// and creating a waiting-for-lead room if needed). Refuses to silently attach
// to an abandoned room.
func (r *Room) Join(opts JoinOpts) (JoinResult, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	now := nowFn().UTC()

	abandonAfter := opts.AbandonAfter
	if abandonAfter <= 0 {
		abandonAfter = AbandonThreshold()
	}

	lock, err := acquireLock(r.Loc.RoomDir)
	if err != nil {
		return JoinResult{}, err
	}
	defer lock.Release()

	var res JoinResult
	needFreshWaiting := false
	meta, err := r.readMetaUnlocked()
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return JoinResult{}, err
		}
		needFreshWaiting = true
	} else {
		switch {
		case meta.Status == StatusClosed:
			archPath, err := r.archiveUnlocked(meta, now)
			if err != nil {
				return JoinResult{}, err
			}
			res.ArchivedNotice = fmt.Sprintf("archived previous closed room to %s", archPath)
			needFreshWaiting = true
		case meta.IsAbandoned(now, abandonAfter) && !opts.RejoinAbandoned:
			inactive := now.Sub(meta.LastActivityAt).Truncate(time.Minute)
			return JoinResult{}, fmt.Errorf("%w: room %s has been inactive for %s (lead: %s, round %d, last activity: %s); ask the lead to run `convene start` to archive it, pass `--rejoin-abandoned` to resume, or use `--room <name>`",
				ErrRoomAbandoned, meta.RoomID, inactive, emptyDash(meta.LeadID), meta.CurrentRound, meta.LastActivityAt.Format(time.RFC3339))
		default:
			if err := r.ensureSubdirsUnlocked(); err != nil {
				return JoinResult{}, err
			}
		}
	}

	if needFreshWaiting {
		if err := r.ensureSubdirsUnlocked(); err != nil {
			return JoinResult{}, err
		}
		startHead := ""
		if r.Loc.IsGitRepo {
			startHead = gitinfo.HeadCommit(r.Loc.Workspace)
		}
		meta = Meta{
			RoomID:         r.Loc.RoomID,
			Workspace:      r.Loc.Workspace,
			GitCommonDir:   r.Loc.GitCommonDir,
			StartHead:      startHead,
			Status:         StatusWaitingForLead,
			NextSeq:        1,
			PickupTimeout:  DefaultPickupTimeout,
			ReviewTimeout:  DefaultReviewTimeout,
			MaxRounds:      DefaultMaxRounds,
			CreatedAt:      now,
			LastActivityAt: now,
		}
		res.CreatedWaiting = true
	}

	existingPeers, err := r.readPeersUnlocked()
	if err != nil {
		return JoinResult{}, err
	}
	peerID := allocateID(existingPeers, opts.Agent, opts.Model, opts.Effort)

	// Read existing messages before adding our own join message so catch-up shows prior context.
	priorMsgs, err := msg.ReadAll(r.messagesDir())
	if err != nil {
		return JoinResult{}, err
	}
	catchUp := SelectCatchUp(meta, priorMsgs, peerID)

	seq := nextSeqForMeta(&meta)
	focus := strings.TrimSpace(opts.Focus)
	body := "Joined as peer."
	if focus != "" {
		body = fmt.Sprintf("Joined as peer. Focus: %s", focus)
	}
	joinMsg := msg.Message{
		Seq:       seq,
		Round:     meta.CurrentRound,
		From:      peerID,
		Role:      msg.RolePeer,
		Model:     opts.Model,
		Effort:    opts.Effort,
		Kind:      msg.KindJoin,
		Focus:     focus,
		Timestamp: now,
		Body:      body,
	}
	if _, err := msg.WriteAtomic(r.messagesDir(), joinMsg); err != nil {
		return JoinResult{}, err
	}

	peer := Peer{
		ID:         peerID,
		Role:       msg.RolePeer,
		Agent:      opts.Agent,
		Model:      opts.Model,
		Effort:     opts.Effort,
		Focus:      focus,
		Status:     PeerActive,
		Cursor:     seq,
		LastAction: "joined room",
		JoinedAt:   now,
		LastSeen:   now,
	}
	// If a proposal round is already open, catching up immediately counts as picking up that round.
	if meta.RoundOpen && meta.CurrentRound > 0 {
		peer.ReviewingRound = meta.CurrentRound
		peer.PickedUpAt = now
		peer.LastAction = fmt.Sprintf("joined and reviewing round %d", meta.CurrentRound)
	}

	meta.LastActivityAt = now
	if err := r.writePeerUnlocked(peer); err != nil {
		return JoinResult{}, err
	}
	if err := r.writeMetaUnlocked(meta); err != nil {
		return JoinResult{}, err
	}

	res.Meta = meta
	res.Peer = peer
	res.CatchUpMessages = catchUp
	return res, nil
}

// PostOpts configures `convene post`.
type PostOpts struct {
	As      string
	Kind    string
	Verdict string
	Outcome string
	Mode    string
	BaseRef string
	To      string
	ReplyTo int
	Round   int
	Focus   string
	Body    string
	Now     func() time.Time
}

// PostResult is returned by Post.
type PostResult struct {
	Message            msg.Message `json:"message"`
	Meta               Meta        `json:"meta"`
	TraceabilityFooter string      `json:"traceability_footer,omitempty"`
	Warning            string      `json:"warning,omitempty"`
}

// Post atomically appends a message and updates room/peer state.
func (r *Room) Post(opts PostOpts) (PostResult, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	now := nowFn().UTC()

	if !msg.ValidUserKind(opts.Kind) {
		return PostResult{}, fmt.Errorf("invalid message kind %q (allowed: proposal, review, note, final)", opts.Kind)
	}
	if opts.As == "" {
		return PostResult{}, fmt.Errorf("--as <id> is required")
	}
	if !IsValidID(opts.As) {
		return PostResult{}, fmt.Errorf("%w: %q (must match [a-z0-9][a-z0-9-]*)", ErrInvalidID, opts.As)
	}

	lock, err := acquireLock(r.Loc.RoomDir)
	if err != nil {
		return PostResult{}, err
	}
	defer lock.Release()

	meta, err := r.readMetaUnlocked()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return PostResult{}, ErrRoomNotFound
		}
		return PostResult{}, err
	}
	if meta.Status == StatusClosed {
		return PostResult{}, ErrRoomClosed
	}

	var sender Peer
	isHuman := opts.As == msg.RoleHuman
	if isHuman {
		if opts.Kind != msg.KindNote {
			return PostResult{}, fmt.Errorf("human sender may only post kind 'note'")
		}
		sender = Peer{ID: msg.RoleHuman, Role: msg.RoleHuman}
	} else {
		sender, err = r.readPeerUnlocked(opts.As)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return PostResult{}, fmt.Errorf("%w: %q (run `convene status` to list participants)", ErrPeerNotFound, opts.As)
			}
			return PostResult{}, err
		}
		if sender.Status == PeerLeft {
			return PostResult{}, fmt.Errorf("participant %q has already left the room", opts.As)
		}
	}

	// Enforce role permissions per kind.
	switch opts.Kind {
	case msg.KindProposal, msg.KindFinal:
		if sender.Role != msg.RoleLead {
			return PostResult{}, fmt.Errorf("only the lead may post %q (caller %q has role %q)", opts.Kind, sender.ID, sender.Role)
		}
	case msg.KindReview:
		if sender.Role != msg.RolePeer {
			return PostResult{}, fmt.Errorf("only a peer may post %q (caller %q has role %q)", opts.Kind, sender.ID, sender.Role)
		}
		if !msg.ValidVerdict(opts.Verdict) {
			return PostResult{}, fmt.Errorf("review requires --verdict (approve, changes-requested, or abstain)")
		}
	}

	m := msg.Message{
		From:      sender.ID,
		Role:      sender.Role,
		Model:     sender.Model,
		Effort:    sender.Effort,
		Kind:      opts.Kind,
		To:        strings.TrimSpace(opts.To),
		ReplyTo:   opts.ReplyTo,
		Focus:     strings.TrimSpace(opts.Focus),
		Timestamp: now,
		Body:      opts.Body,
	}

	var traceFooter string
	var warning string

	switch opts.Kind {
	case msg.KindProposal:
		if opts.Mode == "" {
			return PostResult{}, fmt.Errorf("proposal requires --mode (allowed: code, plan, answer, mixed)")
		}
		if !msg.ValidMode(opts.Mode) {
			return PostResult{}, fmt.Errorf("invalid mode %q (allowed: code, plan, answer, mixed)", opts.Mode)
		}
		newRound := meta.CurrentRound + 1
		m.Round = newRound

		mode := opts.Mode
		if mode != msg.ModeAnswer && r.Loc.IsGitRepo {
			baseRef := opts.BaseRef
			if baseRef == "" {
				if meta.LastTargetCommit != "" {
					baseRef = meta.LastTargetCommit
				} else if meta.StartHead != "" {
					baseRef = meta.StartHead
				}
			}
			snap, snapErr := gitinfo.CaptureSnapshot(r.Loc.Workspace, meta.RoomID, newRound, baseRef)
			if snapErr != nil {
				return PostResult{}, fmt.Errorf("capture git snapshot: %w", snapErr)
			}
			m.Worktree = snap.WorktreeRoot
			m.GitBranch = snap.Branch
			m.GitHead = snap.Head
			m.GitBase = snap.Base
			m.TargetCommit = snap.TargetCommit
			m.TargetRef = snap.TargetRef
			m.TargetKind = snap.TargetKind
			dirty := snap.Dirty
			m.GitDirty = &dirty
			m.ChangedFiles = snap.ChangedFiles
			meta.LastTargetCommit = snap.TargetCommit
		}
		m.Mode = mode
		if (m.Mode == msg.ModeCode || m.Mode == msg.ModeMixed) && m.TargetCommit != "" && m.GitBase == m.TargetCommit {
			short := m.TargetCommit
			if len(short) > 12 {
				short = short[:12]
			}
			warning = fmt.Sprintf("git_base equals target_commit (%s); no diff or changed_files will be shown to peers. If work was committed before `convene start`, re-post with `--base <commit-before-work>` (or use `--mode plan` / `--mode answer`).", short)
		}

		seq := nextSeqForMeta(&meta)
		m.Seq = seq
		fname, err := msg.WriteAtomic(r.messagesDir(), m)
		if err != nil {
			return PostResult{}, err
		}
		m.Filename = fname

		meta.CurrentRound = newRound
		meta.RoundOpen = true
		meta.RoundStartedAt = now
		meta.LastProposalSeq = seq
		meta.LastActivityAt = now
		sender.Cursor = seq
		sender.LastSeen = now
		sender.Status = PeerActive
		sender.LastAction = fmt.Sprintf("posted proposal #%04d (round %d, %s)", seq, newRound, mode)

	case msg.KindReview:
		if !meta.RoundOpen || meta.CurrentRound == 0 {
			if meta.CurrentRound > 0 {
				return PostResult{}, fmt.Errorf("round %d is already closed (final posted); review was not saved - repost your feedback with `convene post --as %s --kind note --to lead -m \"...\"`",
					meta.CurrentRound, sender.ID)
			}
			return PostResult{}, fmt.Errorf("no open proposal round yet; wait for the lead or send a note with `convene post --as %s --kind note --to lead -m \"...\"`",
				sender.ID)
		}
		// Check for superseded round!
		attempted := opts.Round
		if attempted > 0 && attempted != meta.CurrentRound {
			return PostResult{}, r.handleSupersededReviewUnlocked(meta, &sender, attempted, now)
		}
		if attempted == 0 && sender.ReviewingRound > 0 && sender.ReviewingRound < meta.CurrentRound {
			return PostResult{}, r.handleSupersededReviewUnlocked(meta, &sender, sender.ReviewingRound, now)
		}

		seq := nextSeqForMeta(&meta)
		m.Seq = seq
		m.Round = meta.CurrentRound
		m.Verdict = opts.Verdict
		fname, err := msg.WriteAtomic(r.messagesDir(), m)
		if err != nil {
			return PostResult{}, err
		}
		m.Filename = fname

		meta.LastActivityAt = now
		sender.Cursor = seq
		sender.LastSeen = now
		sender.Status = PeerActive
		sender.ReviewingRound = meta.CurrentRound
		if sender.PickedUpAt.IsZero() {
			sender.PickedUpAt = now
		}
		sender.LastReviewedRound = meta.CurrentRound
		sender.LastVerdict = opts.Verdict
		sender.LastVerdictRound = meta.CurrentRound
		sender.LastAction = fmt.Sprintf("posted review #%04d (%s) for round %d", seq, opts.Verdict, meta.CurrentRound)

	case msg.KindNote:
		seq := nextSeqForMeta(&meta)
		m.Seq = seq
		m.Round = meta.CurrentRound
		fname, err := msg.WriteAtomic(r.messagesDir(), m)
		if err != nil {
			return PostResult{}, err
		}
		m.Filename = fname

		meta.LastActivityAt = now
		if isHuman {
			// A human note directed to a specific peer updates that peer's visible focus.
			if m.To != "" && m.To != "all" && m.To != "peers" && m.To != "lead" {
				if target, tErr := r.readPeerUnlocked(m.To); tErr == nil {
					newFocus := m.Focus
					if newFocus == "" {
						newFocus = summarizeFocus(m.Body)
					}
					if newFocus != "" {
						target.Focus = newFocus
						_ = r.writePeerUnlocked(target)
					}
				}
			}
		} else {
			sender.Cursor = seq
			sender.LastSeen = now
			sender.Status = PeerActive
			if m.Focus != "" {
				sender.Focus = m.Focus
			}
			if sender.Role == msg.RolePeer && meta.RoundOpen && sender.ReviewingRound == meta.CurrentRound {
				sender.LastRoundActivityAt = now
			}
			sender.LastAction = fmt.Sprintf("posted note #%04d", seq)
		}

	case msg.KindFinal:
		if opts.Outcome != "" && !msg.ValidOutcome(opts.Outcome) {
			return PostResult{}, fmt.Errorf("invalid outcome %q (allowed: consensus, override, timeout)", opts.Outcome)
		}
		peers, err := r.readPeersUnlocked()
		if err != nil {
			return PostResult{}, err
		}
		allMsgs, err := msg.ReadAll(r.messagesDir())
		if err != nil {
			return PostResult{}, err
		}
		summary := ComputeRoundSummary(meta, peers, allMsgs)

		outcome := opts.Outcome
		if outcome == "" {
			switch {
			case len(summary.ChangesRequested) > 0:
				outcome = msg.OutcomeOverride
			case len(summary.Approved) == 0 && len(summary.Abstained) == 0:
				outcome = msg.OutcomeTimeout
			case len(summary.Stale) > 0:
				outcome = msg.OutcomeTimeout
			default:
				outcome = msg.OutcomeConsensus
			}
		}

		seq := nextSeqForMeta(&meta)
		m.Seq = seq
		m.Round = meta.CurrentRound
		m.Outcome = outcome
		fname, err := msg.WriteAtomic(r.messagesDir(), m)
		if err != nil {
			return PostResult{}, err
		}
		m.Filename = fname

		meta.RoundOpen = false
		meta.LastFinalSeq = seq
		meta.LastActivityAt = now
		sender.Cursor = seq
		sender.LastSeen = now
		sender.Status = PeerActive
		sender.LastAction = fmt.Sprintf("posted final #%04d (round %d, %s)", seq, meta.CurrentRound, outcome)
		traceFooter = summary.FormatTraceability(meta.CurrentRound, outcome)
	}

	if !isHuman {
		if err := r.writePeerUnlocked(sender); err != nil {
			return PostResult{}, err
		}
	}
	if err := r.writeMetaUnlocked(meta); err != nil {
		return PostResult{}, err
	}

	return PostResult{
		Message:            m,
		Meta:               meta,
		TraceabilityFooter: traceFooter,
		Warning:            warning,
	}, nil
}

func (r *Room) handleSupersededReviewUnlocked(meta Meta, peer *Peer, attempted int, now time.Time) error {
	allMsgs, _ := msg.ReadAll(r.messagesDir())
	var currentMsgs []msg.Message
	latestSeq := peer.Cursor
	for _, m := range allMsgs {
		if m.Seq >= meta.LastProposalSeq {
			currentMsgs = append(currentMsgs, m)
		}
		if m.Seq > latestSeq {
			latestSeq = m.Seq
		}
	}
	peer.ReviewingRound = meta.CurrentRound
	peer.PickedUpAt = now
	peer.LastSeen = now
	peer.Status = PeerActive
	peer.Cursor = latestSeq
	peer.LastAction = fmt.Sprintf("reviewing round %d (round %d superseded)", meta.CurrentRound, attempted)
	_ = r.writePeerUnlocked(*peer)

	return &SupersededError{
		AttemptedRound:  attempted,
		CurrentRound:    meta.CurrentRound,
		ProposalSeq:     meta.LastProposalSeq,
		CurrentMessages: currentMsgs,
	}
}

// Leave marks a participant as having left the room and posts a leave event.
// If the lead leaves, LeadID is cleared and the room returns to waiting-for-lead
// so a new lead can claim it without --force or archiving active peers.
func (r *Room) Leave(peerID, reason string, nowFn func() time.Time) (msg.Message, error) {
	if !IsValidID(peerID) {
		return msg.Message{}, fmt.Errorf("%w: %q", ErrInvalidID, peerID)
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	now := nowFn().UTC()

	lock, err := acquireLock(r.Loc.RoomDir)
	if err != nil {
		return msg.Message{}, err
	}
	defer lock.Release()

	meta, err := r.readMetaUnlocked()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return msg.Message{}, ErrRoomNotFound
		}
		return msg.Message{}, err
	}
	peer, err := r.readPeerUnlocked(peerID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return msg.Message{}, fmt.Errorf("%w: %q", ErrPeerNotFound, peerID)
		}
		return msg.Message{}, err
	}

	seq := nextSeqForMeta(&meta)
	body := "Left room."
	if strings.TrimSpace(reason) != "" {
		body = fmt.Sprintf("Left room: %s", strings.TrimSpace(reason))
	}
	leaveMsg := msg.Message{
		Seq:       seq,
		Round:     meta.CurrentRound,
		From:      peer.ID,
		Role:      peer.Role,
		Model:     peer.Model,
		Effort:    peer.Effort,
		Kind:      msg.KindLeave,
		Timestamp: now,
		Body:      body,
	}
	fname, err := msg.WriteAtomic(r.messagesDir(), leaveMsg)
	if err != nil {
		return msg.Message{}, err
	}
	leaveMsg.Filename = fname

	peer.Status = PeerLeft
	peer.LeftAt = now
	peer.LastSeen = now
	peer.Cursor = seq
	peer.LastAction = "left room"
	meta.LastActivityAt = now

	if peer.Role == msg.RoleLead && meta.LeadID == peer.ID {
		meta.LeadID = ""
		meta.RoundOpen = false
		if meta.Status == StatusActive {
			meta.Status = StatusWaitingForLead
		}
	}

	if err := r.writePeerUnlocked(peer); err != nil {
		return msg.Message{}, err
	}
	if err := r.writeMetaUnlocked(meta); err != nil {
		return msg.Message{}, err
	}
	return leaveMsg, nil
}

// Close closes the room (lead only unless force is true), wakes all peers, and cleans up refs/convene/.
func (r *Room) Close(callerID, summary string, force bool, nowFn func() time.Time) (msg.Message, error) {
	if callerID != "" && !IsValidID(callerID) {
		return msg.Message{}, fmt.Errorf("%w: %q", ErrInvalidID, callerID)
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	now := nowFn().UTC()

	lock, err := acquireLock(r.Loc.RoomDir)
	if err != nil {
		return msg.Message{}, err
	}
	defer lock.Release()

	meta, err := r.readMetaUnlocked()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return msg.Message{}, ErrRoomNotFound
		}
		return msg.Message{}, err
	}
	if meta.Status == StatusClosed {
		return msg.Message{}, ErrRoomClosed
	}

	role := msg.RoleLead
	model := ""
	effort := ""
	from := callerID
	if callerID != "" && callerID != msg.RoleHuman {
		peer, pErr := r.readPeerUnlocked(callerID)
		if pErr != nil {
			if !force {
				return msg.Message{}, fmt.Errorf("%w: %q", ErrPeerNotFound, callerID)
			}
		} else {
			if peer.Role != msg.RoleLead && !force {
				return msg.Message{}, fmt.Errorf("only the lead (%s) may close the room (use --force to override)", meta.LeadID)
			}
			role = peer.Role
			model = peer.Model
			effort = peer.Effort
			peer.LastSeen = now
			peer.LastAction = "closed room"
			_ = r.writePeerUnlocked(peer)
		}
	} else if callerID == "" {
		if meta.LeadID != "" && !force {
			return msg.Message{}, fmt.Errorf("--as <lead-id> is required to close room (lead is %s)", meta.LeadID)
		}
		from = msg.RoleHuman
		role = msg.RoleHuman
	} else {
		role = msg.RoleHuman
	}

	seq := nextSeqForMeta(&meta)
	body := "Session closed."
	if strings.TrimSpace(summary) != "" {
		body = strings.TrimSpace(summary)
	}
	closeMsg := msg.Message{
		Seq:       seq,
		Round:     meta.CurrentRound,
		From:      from,
		Role:      role,
		Model:     model,
		Effort:    effort,
		Kind:      msg.KindClose,
		Timestamp: now,
		Body:      body,
	}
	fname, err := msg.WriteAtomic(r.messagesDir(), closeMsg)
	if err != nil {
		return msg.Message{}, err
	}
	closeMsg.Filename = fname

	meta.Status = StatusClosed
	meta.RoundOpen = false
	meta.ClosedAt = now
	meta.LastActivityAt = now

	if err := r.writeMetaUnlocked(meta); err != nil {
		return msg.Message{}, err
	}

	// Best-effort cleanup of local snapshot refs under refs/convene/<room-id>/.
	_ = gitinfo.CleanupRoomRefs(meta.Workspace, meta.RoomID)
	return closeMsg, nil
}

// Fingerprint returns a cheap, lock-free stat signature covering room.json, peers/,
// and messages/ so waiters skip acquiring locks and parsing files when nothing changed.
func (r *Room) Fingerprint() string {
	return statFingerprint(r.metaPath()) + "|" + statFingerprint(r.peersDir()) + "|" + statFingerprint(r.messagesDir())
}

// SnapshotState reads room metadata, peers, and messages consistently under the room lock.
func (r *Room) SnapshotState() (Meta, []Peer, []msg.Message, error) {
	return r.SnapshotStateCached(nil)
}

// SnapshotStateCached reads room state under the room lock, reusing already-parsed
// immutable messages from cache (keyed by filename).
func (r *Room) SnapshotStateCached(cache map[string]msg.Message) (Meta, []Peer, []msg.Message, error) {
	lock, err := acquireLock(r.Loc.RoomDir)
	if err != nil {
		return Meta{}, nil, nil, err
	}
	defer lock.Release()

	meta, err := r.readMetaUnlocked()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Meta{}, nil, nil, ErrRoomNotFound
		}
		return Meta{}, nil, nil, err
	}
	peers, err := r.readPeersUnlocked()
	if err != nil {
		return Meta{}, nil, nil, err
	}
	msgs, err := msg.ReadIncremental(r.messagesDir(), cache)
	if err != nil {
		return Meta{}, nil, nil, err
	}
	return meta, peers, msgs, nil
}

// MarkReviewing atomically records that a peer picked up round R and advances its cursor.
// PickedUpAt is only set on the first pickup of round R so re-entry never resets the deadline.
// Reviving a stale peer on the same round refreshes LastRoundActivityAt so it gets a fresh review window.
func (r *Room) MarkReviewing(peerID string, round int, upToSeq int, now time.Time) (Peer, error) {
	lock, err := acquireLock(r.Loc.RoomDir)
	if err != nil {
		return Peer{}, err
	}
	defer lock.Release()

	peer, err := r.readPeerUnlocked(peerID)
	if err != nil {
		return Peer{}, err
	}
	wasStale := peer.Status == PeerStale
	if peer.Role == msg.RolePeer && round > 0 {
		if peer.ReviewingRound != round {
			peer.ReviewingRound = round
			peer.PickedUpAt = now.UTC()
			peer.LastRoundActivityAt = time.Time{}
		} else if wasStale {
			peer.LastRoundActivityAt = now.UTC()
		}
		peer.LastAction = fmt.Sprintf("reviewing round %d", round)
	}
	if wasStale {
		peer.Status = PeerActive
	}
	if upToSeq > peer.Cursor {
		peer.Cursor = upToSeq
	}
	peer.LastSeen = now.UTC()
	if err := r.writePeerUnlocked(peer); err != nil {
		return Peer{}, err
	}
	return peer, nil
}

// AdvanceCursor updates a participant's read cursor and last_seen timestamp.
func (r *Room) AdvanceCursor(peerID string, upToSeq int, now time.Time) error {
	lock, err := acquireLock(r.Loc.RoomDir)
	if err != nil {
		return err
	}
	defer lock.Release()

	peer, err := r.readPeerUnlocked(peerID)
	if err != nil {
		return err
	}
	if upToSeq > peer.Cursor {
		peer.Cursor = upToSeq
	}
	if peer.Status == PeerStale {
		peer.Status = PeerActive
	}
	peer.LastSeen = now.UTC()
	return r.writePeerUnlocked(peer)
}

// MarkStale marks active peers in peerIDs as stale if they still have not reviewed round R.
func (r *Room) MarkStale(peerIDs []string, round int, reason string, now time.Time) ([]string, error) {
	if len(peerIDs) == 0 {
		return nil, nil
	}
	lock, err := acquireLock(r.Loc.RoomDir)
	if err != nil {
		return nil, err
	}
	defer lock.Release()

	var marked []string
	for _, id := range peerIDs {
		peer, err := r.readPeerUnlocked(id)
		if err != nil {
			continue
		}
		if peer.Status != PeerActive || peer.LastReviewedRound >= round {
			continue
		}
		peer.Status = PeerStale
		peer.LastAction = fmt.Sprintf("timed out on round %d (%s)", round, reason)
		if err := r.writePeerUnlocked(peer); err == nil {
			marked = append(marked, id)
		}
	}
	return marked, nil
}

// RoundSummary summarizes peer statuses and verdicts for the current round.
type RoundSummary struct {
	Round            int
	Approved         []string
	ChangesRequested []string
	Abstained        []string
	Reviewing        []Peer
	PendingPickup    []Peer
	Stale            []Peer
	Left             []Peer
	VerdictsByPeer   map[string]msg.Message
}

// ComputeRoundSummary calculates the latest verdict per peer for meta.CurrentRound.
func ComputeRoundSummary(meta Meta, peers []Peer, messages []msg.Message) RoundSummary {
	s := RoundSummary{
		Round:          meta.CurrentRound,
		VerdictsByPeer: make(map[string]msg.Message),
	}
	for _, m := range messages {
		if m.Kind == msg.KindReview && m.Round == meta.CurrentRound {
			s.VerdictsByPeer[m.From] = m
		}
	}
	for _, p := range peers {
		if p.Role != msg.RolePeer {
			continue
		}
		if m, ok := s.VerdictsByPeer[p.ID]; ok {
			switch m.Verdict {
			case msg.VerdictApprove:
				s.Approved = append(s.Approved, p.ID)
			case msg.VerdictChangesRequested:
				s.ChangesRequested = append(s.ChangesRequested, p.ID)
			case msg.VerdictAbstain:
				s.Abstained = append(s.Abstained, p.ID)
			}
			continue
		}
		switch p.Status {
		case PeerLeft:
			s.Left = append(s.Left, p)
		case PeerStale:
			s.Stale = append(s.Stale, p)
		default:
			if meta.CurrentRound > 0 && p.ReviewingRound == meta.CurrentRound {
				s.Reviewing = append(s.Reviewing, p)
			} else {
				s.PendingPickup = append(s.PendingPickup, p)
			}
		}
	}
	sort.Strings(s.Approved)
	sort.Strings(s.ChangesRequested)
	sort.Strings(s.Abstained)
	return s
}

// FormatOneLine renders a concise status line suitable for human progress updates.
func (s RoundSummary) FormatOneLine(now time.Time, pickupTimeout, reviewTimeout time.Duration) string {
	responded := len(s.Approved) + len(s.ChangesRequested) + len(s.Abstained)
	totalActive := responded + len(s.Reviewing) + len(s.PendingPickup)
	var parts []string
	parts = append(parts, fmt.Sprintf("round %d: %d/%d responded", s.Round, responded, totalActive))
	if len(s.Approved) > 0 {
		parts = append(parts, "approved="+strings.Join(s.Approved, ","))
	}
	if len(s.ChangesRequested) > 0 {
		parts = append(parts, "changes-requested="+strings.Join(s.ChangesRequested, ","))
	}
	if len(s.Abstained) > 0 {
		parts = append(parts, "abstained="+strings.Join(s.Abstained, ","))
	}
	if len(s.Reviewing) > 0 {
		var revs []string
		for _, p := range s.Reviewing {
			elapsed := now.Sub(p.PickedUpAt).Truncate(time.Second)
			if p.PickedUpAt.IsZero() || elapsed < 0 {
				elapsed = 0
			}
			revs = append(revs, fmt.Sprintf("%s (%s/%s)", p.ID, elapsed, reviewTimeout))
		}
		parts = append(parts, "reviewing="+strings.Join(revs, ", "))
	}
	if len(s.PendingPickup) > 0 {
		var pends []string
		for _, p := range s.PendingPickup {
			pends = append(pends, p.ID)
		}
		parts = append(parts, fmt.Sprintf("not-picked-up=%s (limit %s)", strings.Join(pends, ","), pickupTimeout))
	}
	if len(s.Stale) > 0 {
		var stales []string
		for _, p := range s.Stale {
			stales = append(stales, p.ID)
		}
		parts = append(parts, "stale="+strings.Join(stales, ","))
	}
	return strings.Join(parts, " | ")
}

// FormatTraceability builds the one-line footer for the lead's final response to the human.
func (s RoundSummary) FormatTraceability(round int, outcome string) string {
	approved := "none"
	if len(s.Approved) > 0 {
		approved = strings.Join(s.Approved, ", ")
	}
	var extras []string
	if len(s.Abstained) > 0 {
		extras = append(extras, "abstained: "+strings.Join(s.Abstained, ", "))
	}
	if len(s.ChangesRequested) > 0 {
		extras = append(extras, "declined objections from: "+strings.Join(s.ChangesRequested, ", "))
	}
	if len(s.Stale) > 0 {
		var ids []string
		for _, p := range s.Stale {
			ids = append(ids, p.ID)
		}
		extras = append(extras, "timed out: "+strings.Join(ids, ", "))
	}
	line := fmt.Sprintf("[convene] round %d (%s) | approved: %s", round, outcome, approved)
	if len(extras) > 0 {
		line += " | " + strings.Join(extras, " | ")
	}
	return line
}

// SelectCatchUp returns a compact context slice for late-joining peers:
// the latest final message, the current proposal and its round messages,
// plus any recent notes targeting this peer or all peers since the last final.
func SelectCatchUp(meta Meta, messages []msg.Message, peerID string) []msg.Message {
	if meta.CurrentRound == 0 && meta.LastFinalSeq == 0 {
		return messages
	}
	var out []msg.Message
	seen := make(map[int]bool)
	add := func(m msg.Message) {
		if !seen[m.Seq] {
			seen[m.Seq] = true
			out = append(out, m)
		}
	}
	for _, m := range messages {
		if meta.LastFinalSeq > 0 && m.Seq == meta.LastFinalSeq {
			add(m)
			continue
		}
		if meta.LastProposalSeq > 0 && m.Seq >= meta.LastProposalSeq {
			add(m)
			continue
		}
		if m.Seq > meta.LastFinalSeq && m.Kind == msg.KindNote {
			if m.Role == msg.RoleHuman || m.To == "" || m.To == "all" || m.To == "peers" || m.To == peerID {
				add(m)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

func (r *Room) ensureSubdirsUnlocked() error {
	for _, d := range []string{r.Loc.RoomDir, r.peersDir(), r.messagesDir()} {
		if err := os.MkdirAll(d, 0700); err != nil {
			return err
		}
	}
	return nil
}

func (r *Room) archiveUnlocked(existing Meta, now time.Time) (string, error) {
	_ = gitinfo.CleanupRoomRefs(existing.Workspace, existing.RoomID)

	if err := os.MkdirAll(r.archiveDir(), 0700); err != nil {
		return "", err
	}
	stamp := now.UTC().Format("20060102-150405.000")
	dest := filepath.Join(r.archiveDir(), stamp)
	if err := os.MkdirAll(dest, 0700); err != nil {
		return "", err
	}
	for _, item := range []string{"room.json", "peers", "messages"} {
		src := filepath.Join(r.Loc.RoomDir, item)
		if _, err := os.Stat(src); err == nil {
			if err := os.Rename(src, filepath.Join(dest, item)); err != nil {
				return "", fmt.Errorf("archive %s: %w", item, err)
			}
		}
	}
	return dest, nil
}

func (r *Room) readMetaUnlocked() (Meta, error) {
	data, err := os.ReadFile(r.metaPath())
	if err != nil {
		return Meta{}, err
	}
	var m Meta
	if err := json.Unmarshal(data, &m); err != nil {
		return Meta{}, fmt.Errorf("parse room.json: %w", err)
	}
	if m.PickupTimeout <= 0 {
		m.PickupTimeout = DefaultPickupTimeout
	}
	if m.ReviewTimeout <= 0 {
		m.ReviewTimeout = DefaultReviewTimeout
	}
	if m.MaxRounds <= 0 {
		m.MaxRounds = DefaultMaxRounds
	}
	return m, nil
}

func (r *Room) writeMetaUnlocked(m Meta) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomic(r.Loc.RoomDir, "room.json", data, 0600)
}

func (r *Room) readPeerUnlocked(id string) (Peer, error) {
	if !IsValidID(id) {
		return Peer{}, fmt.Errorf("%w: %q", ErrInvalidID, id)
	}
	data, err := os.ReadFile(r.peerPath(id))
	if err != nil {
		return Peer{}, err
	}
	var p Peer
	if err := json.Unmarshal(data, &p); err != nil {
		return Peer{}, fmt.Errorf("parse peer %s: %w", id, err)
	}
	return p, nil
}

func (r *Room) readPeersUnlocked() ([]Peer, error) {
	entries, err := os.ReadDir(r.peersDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var peers []Peer
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(r.peersDir(), e.Name()))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		var p Peer
		if err := json.Unmarshal(data, &p); err != nil {
			return nil, err
		}
		peers = append(peers, p)
	}
	sort.Slice(peers, func(i, j int) bool {
		if peers[i].Role != peers[j].Role {
			return peers[i].Role == msg.RoleLead
		}
		if !peers[i].JoinedAt.Equal(peers[j].JoinedAt) {
			return peers[i].JoinedAt.Before(peers[j].JoinedAt)
		}
		return peers[i].ID < peers[j].ID
	})
	return peers, nil
}

func (r *Room) writePeerUnlocked(p Peer) error {
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return writeFileAtomic(r.peersDir(), p.ID+".json", data, 0600)
}

func writeFileAtomic(dir, finalName string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, filepath.Join(dir, finalName)); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func nextSeqForMeta(meta *Meta) int {
	if meta.NextSeq < 1 {
		meta.NextSeq = 1
	}
	seq := meta.NextSeq
	meta.NextSeq = seq + 1
	return seq
}

// allocateID builds a deterministic, collision-free participant slug:
// [agent-]<model>[-effort]-<N> (omitting effort when unknown/empty, avoiding agent/model duplication).
func allocateID(existing []Peer, agent, model, effort string) string {
	agentSlug := sanitizeSlug(agent)
	modelSlug := sanitizeSlug(model)
	effortSlug := sanitizeSlug(effort)

	var parts []string
	if agentSlug != "" && modelSlug != "" {
		if strings.HasPrefix(modelSlug, agentSlug+"-") || modelSlug == agentSlug {
			parts = append(parts, modelSlug)
		} else {
			parts = append(parts, agentSlug, modelSlug)
		}
	} else if modelSlug != "" {
		parts = append(parts, modelSlug)
	} else if agentSlug != "" {
		parts = append(parts, agentSlug)
	} else {
		parts = append(parts, "agent")
	}
	if effortSlug != "" {
		parts = append(parts, effortSlug)
	}
	base := strings.Join(parts, "-")

	used := make(map[string]bool, len(existing))
	for _, p := range existing {
		used[p.ID] = true
	}
	for n := 1; ; n++ {
		cand := base + "-" + strconv.Itoa(n)
		if !used[cand] {
			return cand
		}
	}
}

func sanitizeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	lastDash := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash && b.Len() > 0 {
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func filterRole(peers []Peer, role string) []Peer {
	var out []Peer
	for _, p := range peers {
		if p.Role == role {
			out = append(out, p)
		}
	}
	return out
}

func formatStartBody(topic string) string {
	if strings.TrimSpace(topic) == "" {
		return "Started convene session as lead."
	}
	return fmt.Sprintf("Started convene session as lead. Topic: %s", strings.TrimSpace(topic))
}

func emptyDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func summarizeFocus(body string) string {
	s := strings.TrimSpace(body)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = strings.TrimSpace(s[:idx])
	}
	if len(s) > 120 {
		s = strings.TrimSpace(s[:117]) + "..."
	}
	return s
}

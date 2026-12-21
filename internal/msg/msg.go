package msg

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	KindProposal = "proposal"
	KindReview   = "review"
	KindNote     = "note"
	KindFinal    = "final"
	KindJoin     = "join"
	KindLeave    = "leave"
	KindClose    = "close"
)

const (
	RoleLead  = "lead"
	RolePeer  = "peer"
	RoleHuman = "human"
)

const (
	VerdictApprove          = "approve"
	VerdictChangesRequested = "changes-requested"
	VerdictAbstain          = "abstain"
)

const (
	OutcomeConsensus = "consensus"
	OutcomeOverride  = "override"
	OutcomeTimeout   = "timeout"
)

const (
	ModeCode   = "code"
	ModePlan   = "plan"
	ModeAnswer = "answer"
	ModeMixed  = "mixed"
)

// Message represents a single immutable room message stored as Markdown with YAML frontmatter.
type Message struct {
	Seq          int       `json:"seq"`
	Round        int       `json:"round,omitempty"`
	From         string    `json:"from"`
	Role         string    `json:"role"`
	Model        string    `json:"model,omitempty"`
	Effort       string    `json:"effort,omitempty"`
	Kind         string    `json:"kind"`
	Verdict      string    `json:"verdict,omitempty"`
	Outcome      string    `json:"outcome,omitempty"`
	Mode         string    `json:"mode,omitempty"`
	To           string    `json:"to,omitempty"`
	ReplyTo      int       `json:"reply_to,omitempty"`
	Focus        string    `json:"focus,omitempty"`
	Worktree     string    `json:"worktree,omitempty"`
	GitBranch    string    `json:"git_branch,omitempty"`
	GitHead      string    `json:"git_head,omitempty"`
	GitBase      string    `json:"git_base,omitempty"`
	TargetCommit string    `json:"target_commit,omitempty"`
	TargetRef    string    `json:"target_ref,omitempty"`
	TargetKind   string    `json:"target_kind,omitempty"`
	GitDirty     *bool     `json:"git_dirty,omitempty"`
	ChangedFiles []string  `json:"changed_files,omitempty"`
	Timestamp    time.Time `json:"timestamp"`
	Body         string    `json:"body"`
	Filename     string    `json:"filename,omitempty"`
}

// ValidUserKind reports whether k is one of the user-postable message kinds.
func ValidUserKind(k string) bool {
	switch k {
	case KindProposal, KindReview, KindNote, KindFinal:
		return true
	default:
		return false
	}
}

// ValidVerdict reports whether v is a valid review verdict.
func ValidVerdict(v string) bool {
	switch v {
	case VerdictApprove, VerdictChangesRequested, VerdictAbstain:
		return true
	default:
		return false
	}
}

// ValidOutcome reports whether o is a valid final outcome.
func ValidOutcome(o string) bool {
	switch o {
	case OutcomeConsensus, OutcomeOverride, OutcomeTimeout:
		return true
	default:
		return false
	}
}

// ValidMode reports whether m is a valid proposal mode.
func ValidMode(m string) bool {
	switch m {
	case ModeCode, ModePlan, ModeAnswer, ModeMixed:
		return true
	default:
		return false
	}
}

// BuildFilename returns the normalized message filename: <NNNN>-<role>-<id>-<kind>.md.
func BuildFilename(seq int, role, id, kind string) string {
	return fmt.Sprintf("%04d-%s-%s-%s.md", seq, role, id, kind)
}

// IsFinalizedFilename reports whether a directory entry name is a finalized message file.
// Dot-prefixed files and temporary files are ignored.
func IsFinalizedFilename(name string) bool {
	if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".md") {
		return false
	}
	idx := strings.IndexByte(name, '-')
	if idx < 4 {
		return false
	}
	for i := 0; i < idx; i++ {
		if name[i] < '0' || name[i] > '9' {
			return false
		}
	}
	return true
}

// ParseSeqFromFilename extracts the leading sequence number from a finalized message filename.
func ParseSeqFromFilename(name string) (int, bool) {
	if !IsFinalizedFilename(name) {
		return 0, false
	}
	idx := strings.IndexByte(name, '-')
	n, err := strconv.Atoi(name[:idx])
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// Format serializes a Message into YAML frontmatter + Markdown body.
func Format(m Message) []byte {
	var b bytes.Buffer
	b.WriteString("---\n")
	writeInt(&b, "seq", m.Seq)
	if m.Round > 0 {
		writeInt(&b, "round", m.Round)
	}
	writeStr(&b, "from", m.From)
	writeStr(&b, "role", m.Role)
	if m.Model != "" {
		writeStr(&b, "model", m.Model)
	}
	if m.Effort != "" {
		writeStr(&b, "effort", m.Effort)
	}
	writeStr(&b, "kind", m.Kind)
	if m.Verdict != "" {
		writeStr(&b, "verdict", m.Verdict)
	}
	if m.Outcome != "" {
		writeStr(&b, "outcome", m.Outcome)
	}
	if m.Mode != "" {
		writeStr(&b, "mode", m.Mode)
	}
	if m.To != "" {
		writeStr(&b, "to", m.To)
	}
	if m.ReplyTo > 0 {
		writeInt(&b, "reply_to", m.ReplyTo)
	}
	if m.Focus != "" {
		writeStr(&b, "focus", m.Focus)
	}
	if m.Worktree != "" {
		writeStr(&b, "worktree", m.Worktree)
	}
	if m.GitBranch != "" {
		writeStr(&b, "git_branch", m.GitBranch)
	}
	if m.GitHead != "" {
		writeStr(&b, "git_head", m.GitHead)
	}
	if m.GitBase != "" {
		writeStr(&b, "git_base", m.GitBase)
	}
	if m.TargetCommit != "" {
		writeStr(&b, "target_commit", m.TargetCommit)
	}
	if m.TargetRef != "" {
		writeStr(&b, "target_ref", m.TargetRef)
	}
	if m.TargetKind != "" {
		writeStr(&b, "target_kind", m.TargetKind)
	}
	if m.GitDirty != nil {
		if *m.GitDirty {
			b.WriteString("git_dirty: true\n")
		} else {
			b.WriteString("git_dirty: false\n")
		}
	}
	if len(m.ChangedFiles) > 0 {
		b.WriteString("changed_files:\n")
		for _, f := range m.ChangedFiles {
			b.WriteString("  - ")
			b.WriteString(encodeScalar(f))
			b.WriteByte('\n')
		}
	}
	ts := m.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	writeStr(&b, "timestamp", ts.UTC().Format(time.RFC3339Nano))
	b.WriteString("---\n")
	body := strings.TrimRight(m.Body, "\n")
	if body != "" {
		b.WriteByte('\n')
		b.WriteString(body)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// Parse deserializes a Markdown message file with YAML frontmatter.
func Parse(data []byte, filename string) (Message, error) {
	var m Message
	m.Filename = filename

	norm := bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	if !bytes.HasPrefix(norm, []byte("---\n")) {
		return Message{}, fmt.Errorf("%s: missing opening frontmatter delimiter", filename)
	}

	rest := norm[4:]
	var headerBytes, bodyBytes []byte
	found := false
	pos := 0
	for pos <= len(rest) {
		nl := bytes.IndexByte(rest[pos:], '\n')
		var line []byte
		nextPos := len(rest) + 1
		if nl < 0 {
			line = rest[pos:]
		} else {
			line = rest[pos : pos+nl]
			nextPos = pos + nl + 1
		}
		if bytes.Equal(line, []byte("---")) {
			headerBytes = rest[:pos]
			if nextPos <= len(rest) {
				bodyBytes = rest[nextPos:]
			}
			found = true
			break
		}
		if nl < 0 {
			break
		}
		pos = nextPos
	}
	if !found {
		return Message{}, fmt.Errorf("%s: missing closing frontmatter delimiter", filename)
	}

	var currentListKey string
	scanner := bufio.NewScanner(bytes.NewReader(headerBytes))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, "  - ") && currentListKey != "" {
			val := decodeScalar(strings.TrimSpace(line[4:]))
			if currentListKey == "changed_files" {
				m.ChangedFiles = append(m.ChangedFiles, val)
			}
			continue
		}
		currentListKey = ""
		colon := strings.IndexByte(line, ':')
		if colon < 0 {
			continue
		}
		key := strings.TrimSpace(line[:colon])
		rawVal := strings.TrimSpace(line[colon+1:])
		if rawVal == "" {
			currentListKey = key
			continue
		}
		val := decodeScalar(rawVal)
		switch key {
		case "seq":
			m.Seq, _ = strconv.Atoi(val)
		case "round":
			m.Round, _ = strconv.Atoi(val)
		case "from":
			m.From = val
		case "role":
			m.Role = val
		case "model":
			m.Model = val
		case "effort":
			m.Effort = val
		case "kind":
			m.Kind = val
		case "verdict":
			m.Verdict = val
		case "outcome":
			m.Outcome = val
		case "mode":
			m.Mode = val
		case "to":
			m.To = val
		case "reply_to":
			m.ReplyTo, _ = strconv.Atoi(val)
		case "focus":
			m.Focus = val
		case "worktree":
			m.Worktree = val
		case "git_branch":
			m.GitBranch = val
		case "git_head":
			m.GitHead = val
		case "git_base":
			m.GitBase = val
		case "target_commit":
			m.TargetCommit = val
		case "target_ref":
			m.TargetRef = val
		case "target_kind":
			m.TargetKind = val
		case "git_dirty":
			bVal := val == "true"
			m.GitDirty = &bVal
		case "timestamp":
			if ts, err := time.Parse(time.RFC3339Nano, val); err == nil {
				m.Timestamp = ts
			} else if ts, err := time.Parse(time.RFC3339, val); err == nil {
				m.Timestamp = ts
			}
		}
	}

	body := string(bodyBytes)
	body = strings.TrimPrefix(body, "\n")
	body = strings.TrimRight(body, "\n")
	m.Body = body
	return m, nil
}

// WriteAtomic writes m to a dot-prefixed temp file in messagesDir and renames it atomically.
func WriteAtomic(messagesDir string, m Message) (string, error) {
	name := BuildFilename(m.Seq, m.Role, m.From, m.Kind)
	data := Format(m)
	tmp, err := os.CreateTemp(messagesDir, ".tmp-*")
	if err != nil {
		return "", fmt.Errorf("create temp message: %w", err)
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
		return "", fmt.Errorf("write temp message: %w", err)
	}
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("chmod temp message: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close temp message: %w", err)
	}
	finalPath := filepath.Join(messagesDir, name)
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return "", fmt.Errorf("rename message %s: %w", name, err)
	}
	cleanup = false
	return name, nil
}

// ReadAll reads and parses all finalized messages in messagesDir sorted by sequence number.
func ReadAll(messagesDir string) ([]Message, error) {
	return ReadIncremental(messagesDir, nil)
}

// ReadIncremental reads finalized messages in messagesDir, reusing already-parsed
// immutable messages from cache (keyed by filename) so repeated polls only parse new files.
func ReadIncremental(messagesDir string, cache map[string]Message) ([]Message, error) {
	entries, err := os.ReadDir(messagesDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	type entrySeq struct {
		name string
		seq  int
	}
	var valid []entrySeq
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if seq, ok := ParseSeqFromFilename(e.Name()); ok {
			valid = append(valid, entrySeq{name: e.Name(), seq: seq})
		}
	}
	sort.Slice(valid, func(i, j int) bool {
		if valid[i].seq != valid[j].seq {
			return valid[i].seq < valid[j].seq
		}
		return valid[i].name < valid[j].name
	})

	msgs := make([]Message, 0, len(valid))
	for _, v := range valid {
		if cache != nil {
			if cached, ok := cache[v.name]; ok {
				msgs = append(msgs, cached)
				continue
			}
		}
		data, err := os.ReadFile(filepath.Join(messagesDir, v.name))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		m, err := Parse(data, v.name)
		if err != nil {
			return nil, err
		}
		if m.Seq == 0 {
			m.Seq = v.seq
		}
		if cache != nil {
			cache[v.name] = m
		}
		msgs = append(msgs, m)
	}
	return msgs, nil
}

func writeStr(b *bytes.Buffer, key, val string) {
	b.WriteString(key)
	b.WriteString(": ")
	b.WriteString(encodeScalar(val))
	b.WriteByte('\n')
}

func writeInt(b *bytes.Buffer, key string, val int) {
	b.WriteString(key)
	b.WriteString(": ")
	b.WriteString(strconv.Itoa(val))
	b.WriteByte('\n')
}

func encodeScalar(s string) string {
	if s == "" {
		return `""`
	}
	needsQuote := strings.HasPrefix(s, " ") || strings.HasSuffix(s, " ") ||
		strings.ContainsAny(s, "\n\r\t\"':#{}[],&*?|>!%@`\\")
	if !needsQuote && (s == "true" || s == "false" || s == "null" || s == "~") {
		needsQuote = true
	}
	if needsQuote {
		return strconv.Quote(s)
	}
	return s
}

func decodeScalar(s string) string {
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		if u, err := strconv.Unquote(s); err == nil {
			return u
		}
	}
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
	}
	return s
}

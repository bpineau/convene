package msg

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFormatAndParseRoundTrip(t *testing.T) {
	dirty := true
	ts := time.Date(2026, 12, 21, 18, 30, 0, 123456000, time.UTC)
	orig := Message{
		Seq:          7,
		Round:        2,
		From:         "claude-opus-4-6-high-1",
		Role:         RoleLead,
		Model:        "claude-opus-4.6",
		Effort:       "high",
		Kind:         KindProposal,
		Mode:         ModeCode,
		To:           "all",
		ReplyTo:      5,
		Focus:        "check: concurrency & edge #1",
		Worktree:     "/tmp/my repo:1",
		GitBranch:    "main",
		GitHead:      "0123456789abcdef",
		GitBase:      "fedcba9876543210",
		TargetCommit: "aaaaaaaaaaaaaaaa",
		TargetRef:    "refs/convene/demo/round-2",
		TargetKind:   "snapshot",
		GitDirty:     &dirty,
		ChangedFiles: []string{"pkg/a.go", "docs/notes: 1.md"},
		Timestamp:    ts,
		Body:         "Line 1\n\n---\n\nLine after horizontal rule\nWith \"quotes\" and : colons",
	}

	raw := Format(orig)
	got, err := Parse(raw, BuildFilename(orig.Seq, orig.Role, orig.From, orig.Kind))
	if err != nil {
		t.Fatalf("Parse failed: %v\nraw:\n%s", err, string(raw))
	}

	if got.Seq != orig.Seq || got.Round != orig.Round || got.From != orig.From || got.Role != orig.Role {
		t.Fatalf("core mismatch: got=%+v", got)
	}
	if got.Model != orig.Model || got.Effort != orig.Effort || got.Kind != orig.Kind || got.Mode != orig.Mode {
		t.Fatalf("meta mismatch: got=%+v", got)
	}
	if got.Focus != orig.Focus || got.Worktree != orig.Worktree || got.TargetCommit != orig.TargetCommit {
		t.Fatalf("quoted field mismatch: got=%+v", got)
	}
	if got.GitDirty == nil || !*got.GitDirty {
		t.Fatalf("expected GitDirty=true, got %v", got.GitDirty)
	}
	if len(got.ChangedFiles) != 2 || got.ChangedFiles[0] != "pkg/a.go" || got.ChangedFiles[1] != "docs/notes: 1.md" {
		t.Fatalf("ChangedFiles mismatch: %#v", got.ChangedFiles)
	}
	if !got.Timestamp.Equal(ts) {
		t.Fatalf("Timestamp mismatch: got=%v want=%v", got.Timestamp, ts)
	}
	if got.Body != orig.Body {
		t.Fatalf("Body mismatch:\ngot:  %q\nwant: %q", got.Body, orig.Body)
	}
}

func TestIsFinalizedFilenameAndAtomicWriteRead(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"0001-lead-claude-1-proposal.md", true},
		{"10000-peer-codex-1-review.md", true},
		{".tmp-0001-draft.md", false},
		{".hidden.md", false},
		{"notes.md", false},
		{"001-short.md", false},
		{"0001-lead-claude-1-proposal.tmp", false},
	}
	for _, tc := range cases {
		if got := IsFinalizedFilename(tc.name); got != tc.want {
			t.Errorf("IsFinalizedFilename(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}

	dir := t.TempDir()
	// Drop a dot-prefixed temp file that must be ignored.
	if err := os.WriteFile(filepath.Join(dir, ".tmp-9999-inprogress.md"), []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, seq := range []int{2, 1} {
		_, err := WriteAtomic(dir, Message{
			Seq:       seq,
			From:      "claude-1",
			Role:      RoleLead,
			Kind:      KindNote,
			Timestamp: time.Now().UTC(),
			Body:      "msg",
		})
		if err != nil {
			t.Fatalf("WriteAtomic seq=%d: %v", seq, err)
		}
	}
	msgs, err := ReadAll(dir)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Seq != 1 || msgs[1].Seq != 2 {
		t.Fatalf("unexpected ReadAll result: %+v", msgs)
	}
}

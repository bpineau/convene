package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestCLIEndToEndWorkflowAndSupersededExitCode(t *testing.T) {
	roomDir := filepath.Join(t.TempDir(), "room")
	ws := t.TempDir()
	skillDest := filepath.Join(t.TempDir(), "installed-skill")
	sfs := fstest.MapFS{
		"SKILL.md":    &fstest.MapFile{Data: []byte("# Skill\n")},
		"PROTOCOL.md": &fstest.MapFile{Data: []byte("# Protocol\n")},
	}

	runCLI := func(args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		code := Run(args, Deps{
			Version: "test",
			SkillFS: sfs,
			Stdin:   strings.NewReader(""),
			Stdout:  &out,
			Stderr:  &errBuf,
		})
		return code, out.String(), errBuf.String()
	}

	// install-skill
	code, out, errOut := runCLI("install-skill", "--dest", skillDest)
	if code != 0 || !strings.Contains(out, skillDest) {
		t.Fatalf("install-skill code=%d out=%q err=%q", code, out, errOut)
	}

	// start
	code, out, errOut = runCLI("start", "-C", ws, "--dir", roomDir, "--model", "claude-opus-4.6", "--topic", "demo")
	if code != 0 {
		t.Fatalf("start failed: %d %s %s", code, out, errOut)
	}
	if !strings.Contains(out, "You are claude-opus-4-6-1 (lead)") {
		t.Fatalf("missing compaction identity line in start output: %q", out)
	}

	// join
	code, out, errOut = runCLI("join", "-C", ws, "--dir", roomDir, "--model", "gpt-5.4", "--effort", "xhigh", "--focus", "concurrency")
	if code != 0 {
		t.Fatalf("join failed: %d %s %s", code, out, errOut)
	}
	if !strings.Contains(out, "You are gpt-5-4-xhigh-1 (peer)") {
		t.Fatalf("missing compaction identity line in join output: %q", out)
	}

	// post proposal round 1
	code, out, errOut = runCLI("post", "-C", ws, "--dir", roomDir, "--as", "claude-opus-4-6-1", "--kind", "proposal", "--mode", "answer", "-m", "Draft answer v1")
	if code != 0 {
		t.Fatalf("post proposal r1 failed: %d %s %s", code, out, errOut)
	}

	// peer reads round 1 (marks reviewing round 1)
	code, out, errOut = runCLI("read", "-C", ws, "--dir", roomDir, "--as", "gpt-5-4-xhigh-1")
	if code != 0 || !strings.Contains(out, "Draft answer v1") {
		t.Fatalf("peer read failed: %d %s %s", code, out, errOut)
	}

	// lead supersedes with round 2
	code, out, errOut = runCLI("post", "-C", ws, "--dir", roomDir, "--as", "claude-opus-4-6-1", "--kind", "proposal", "--mode", "answer", "-m", "Draft answer v2")
	if code != 0 {
		t.Fatalf("post proposal r2 failed: %d %s %s", code, out, errOut)
	}

	// peer tries to submit stale review -> exit code 2 + warning + v2 printed
	code, out, errOut = runCLI("post", "-C", ws, "--dir", roomDir, "--as", "gpt-5-4-xhigh-1", "--kind", "review", "--verdict", "approve", "-m", "stale ok")
	if code != 2 || !strings.Contains(out, "superseded") || !strings.Contains(out, "Draft answer v2") {
		t.Fatalf("expected superseded exit code 2, got code=%d out=%q err=%q", code, out, errOut)
	}

	// peer now reviews round 2 cleanly
	code, out, errOut = runCLI("post", "-C", ws, "--dir", roomDir, "--as", "gpt-5-4-xhigh-1", "--kind", "review", "--verdict", "approve", "-m", "verified v2")
	if code != 0 {
		t.Fatalf("post review r2 failed: %d %s %s", code, out, errOut)
	}

	// status shows focus and last_action
	code, out, errOut = runCLI("status", "-C", ws, "--dir", roomDir)
	if code != 0 || !strings.Contains(out, "focus:       concurrency") || !strings.Contains(out, "last_action:") {
		t.Fatalf("status output missing focus/last_action: %d %s %s", code, out, errOut)
	}

	// final emits traceability footer
	code, out, errOut = runCLI("post", "-C", ws, "--dir", roomDir, "--as", "claude-opus-4-6-1", "--kind", "final", "-m", "Final validated answer v2")
	if code != 0 || !strings.Contains(out, "Traceability: [convene] round 2 (consensus) | approved: gpt-5-4-xhigh-1") {
		t.Fatalf("final output missing traceability: %d %s %s", code, out, errOut)
	}

	// close
	code, out, errOut = runCLI("close", "-C", ws, "--dir", roomDir, "--as", "claude-opus-4-6-1", "-m", "done")
	if code != 0 {
		t.Fatalf("close failed: %d %s %s", code, out, errOut)
	}
}

func TestPostDoesNotBlockOnOpenStdinAndSupportsDashFile(t *testing.T) {
	roomDir := filepath.Join(t.TempDir(), "room")
	ws := t.TempDir()

	runCLI := func(stdin io.Reader, args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		code := Run(args, Deps{
			Version: "test",
			Stdin:   stdin,
			Stdout:  &out,
			Stderr:  &errBuf,
		})
		return code, out.String(), errBuf.String()
	}

	if code, _, e := runCLI(nil, "start", "-C", ws, "--dir", roomDir, "--model", "claude"); code != 0 {
		t.Fatalf("start: %s", e)
	}
	if code, _, e := runCLI(nil, "join", "-C", ws, "--dir", roomDir, "--model", "codex"); code != 0 {
		t.Fatalf("join: %s", e)
	}
	if code, _, e := runCLI(nil, "post", "-C", ws, "--dir", roomDir, "--as", "claude-1", "--kind", "proposal", "--mode", "answer", "-m", "r1"); code != 0 {
		t.Fatalf("proposal: %s", e)
	}

	// Open pipe that never closes: post without --file - MUST NOT block!
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	defer func() { _ = pr.Close() }()

	done := make(chan int, 1)
	var errOut string
	go func() {
		code, _, e := runCLI(pr, "post", "-C", ws, "--dir", roomDir, "--as", "codex-1", "--kind", "review", "--verdict", "approve")
		errOut = e
		done <- code
	}()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("review without -m failed: code=%d err=%s", code, errOut)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("post blocked waiting on open stdin without --file -")
	}

	// Explicit --file - reads stdin cleanly.
	code, _, e := runCLI(strings.NewReader("from explicit stdin"), "post", "-C", ws, "--dir", roomDir, "--as", "codex-1", "--kind", "note", "--file", "-")
	if code != 0 {
		t.Fatalf("post --file - failed: %d %s", code, e)
	}

	// Path traversal in --as is rejected by read and post.
	code, _, e = runCLI(nil, "read", "-C", ws, "--dir", roomDir, "--as", "../room")
	if code == 0 || !strings.Contains(e, "invalid participant ID") {
		t.Fatalf("expected invalid participant ID on read, got code=%d err=%q", code, e)
	}
}

func TestInstallSkillAllAvoidsDuplicatesAndKeepsExplicitTargets(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	sfs := fstest.MapFS{
		"SKILL.md":    &fstest.MapFile{Data: []byte("# Skill\n")},
		"PROTOCOL.md": &fstest.MapFile{Data: []byte("# Protocol\n")},
	}

	runCLI := func(args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		code := Run(args, Deps{
			Version: "test",
			SkillFS: sfs,
			Stdin:   strings.NewReader(""),
			Stdout:  &out,
			Stderr:  &errBuf,
		})
		return code, out.String(), errBuf.String()
	}

	if code, _, errOut := runCLI("install-skill", "all"); code != 0 {
		t.Fatalf("install-skill all failed: %d %s", code, errOut)
	}
	for _, wantDir := range []string{
		filepath.Join(fakeHome, ".claude", "skills", "convene"),
		filepath.Join(fakeHome, ".agents", "skills", "convene"),
	} {
		if _, err := os.Stat(filepath.Join(wantDir, "SKILL.md")); err != nil {
			t.Fatalf("expected SKILL.md in %s: %v", wantDir, err)
		}
	}
	for _, unwantedDir := range []string{
		filepath.Join(fakeHome, ".codex", "skills", "convene"),
		filepath.Join(fakeHome, ".pi", "agent", "skills", "convene"),
	} {
		if _, err := os.Stat(unwantedDir); !os.IsNotExist(err) {
			t.Fatalf("install-skill all should not create %s (avoids duplicate discovery)", unwantedDir)
		}
	}

	// Explicit codex target still installs to ~/.codex/skills/convene.
	if code, _, errOut := runCLI("install-skill", "codex"); code != 0 {
		t.Fatalf("install-skill codex failed: %d %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(fakeHome, ".codex", "skills", "convene", "SKILL.md")); err != nil {
		t.Fatalf("expected explicit codex install: %v", err)
	}
}

package cli

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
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

	// start after close archives the previous room and prints Notice: exactly once.
	code, out, errOut = runCLI("start", "-C", ws, "--dir", roomDir, "--model", "claude-opus-4.6")
	if code != 0 {
		t.Fatalf("start after close failed: %d %s %s", code, out, errOut)
	}
	if got := strings.Count(out, "Notice: "); got != 1 {
		t.Fatalf("expected exactly 1 Notice line on start after close, got %d:\n%s", got, out)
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

func TestSelectorInIdentityLineAndRoomNotFoundHint(t *testing.T) {
	t.Setenv("CONVENE_DIR", t.TempDir())
	ws := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(ws); err == nil {
		ws = resolved
	}
	otherDir := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(otherDir); err == nil {
		otherDir = resolved
	}

	runCLI := func(args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		code := Run(args, Deps{
			Version: "test",
			Stdin:   strings.NewReader(""),
			Stdout:  &out,
			Stderr:  &errBuf,
		})
		return code, out.String(), errBuf.String()
	}

	// Missing room error suggests -C and --room.
	code, _, errOut := runCLI("status", "-C", ws)
	if code == 0 || !strings.Contains(errOut, "-C") || !strings.Contains(errOut, "--room") {
		t.Fatalf("expected -C/--room hint on missing room, got code=%d err=%q", code, errOut)
	}

	// Passing relative -C prints resolved absolute -C <ws> in identity and Next/Action lines.
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(otherDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	relWS, err := filepath.Rel(otherDir, ws)
	if err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runCLI("start", "-C", relWS, "--model", "claude")
	if code != 0 {
		t.Fatalf("start -C rel failed: %d %s %s", code, out, errOut)
	}
	wantLead := "pass --as claude-1 -C " + ws + " to every convene command."
	if !strings.Contains(out, wantLead) {
		t.Fatalf("start output missing %q:\n%s", wantLead, out)
	}

	code, out, errOut = runCLI("join", "-C", relWS, "--model", "codex")
	if code != 0 {
		t.Fatalf("join -C rel failed: %d %s %s", code, out, errOut)
	}
	wantPeer := "pass --as codex-1 -C " + ws + " to every convene command."
	if !strings.Contains(out, wantPeer) {
		t.Fatalf("join output missing %q:\n%s", wantPeer, out)
	}
	if !strings.Contains(out, "convene wait --as codex-1 -C "+ws) {
		t.Fatalf("join Action line missing -C selector:\n%s", out)
	}

	// Named room prints --room <name>.
	code, out, errOut = runCLI("start", "--room", "audit-room", "--model", "gemini")
	if code != 0 {
		t.Fatalf("start --room failed: %d %s %s", code, out, errOut)
	}
	if !strings.Contains(out, "pass --as gemini-1 --room audit-room to every convene command.") {
		t.Fatalf("start --room missing selector:\n%s", out)
	}

	// Implicit room from cwd omits selector flags.
	if err := os.Chdir(ws); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = runCLI("join", "--model", "gemini")
	if code != 0 {
		t.Fatalf("implicit join failed: %d %s %s", code, out, errOut)
	}
	if !strings.Contains(out, "pass --as gemini-1 to every convene command.") {
		t.Fatalf("implicit join should omit selector:\n%s", out)
	}
}

func TestProposalWarnsWhenBaseEqualsTargetInCodeMode(t *testing.T) {
	t.Setenv("CONVENE_DIR", t.TempDir())
	repo := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@local")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("v1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "-A")
	runGit("commit", "-m", "c1")
	c1 := runGit("rev-parse", "HEAD")

	// Commit work BEFORE `convene start`!
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("v2\n"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "-A")
	runGit("commit", "-m", "c2-before-start")

	runCLI := func(args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		code := Run(args, Deps{
			Version: "test",
			Stdin:   strings.NewReader(""),
			Stdout:  &out,
			Stderr:  &errBuf,
		})
		return code, out.String(), errBuf.String()
	}

	if code, _, e := runCLI("start", "-C", repo, "--model", "claude"); code != 0 {
		t.Fatalf("start: %s", e)
	}

	// Missing --mode on proposal MUST fail and list all valid modes.
	code, _, errOut := runCLI("post", "-C", repo, "--as", "claude-1", "--kind", "proposal", "-m", "missing mode")
	if code == 0 {
		t.Fatal("expected post proposal without --mode to fail")
	}
	for _, m := range []string{"code", "plan", "answer", "mixed"} {
		if !strings.Contains(errOut, m) {
			t.Fatalf("missing --mode error %q should list %q", errOut, m)
		}
	}

	// Explicit --mode code -> MUST warn when base == target!
	code, out, errOut := runCLI("post", "-C", repo, "--as", "claude-1", "--kind", "proposal", "--mode", "code", "-m", "review c2")
	if code != 0 {
		t.Fatalf("post code mode failed: %d %s %s", code, out, errOut)
	}
	if !strings.Contains(out, "WARNING:") || !strings.Contains(out, "--base") {
		t.Fatalf("expected --base warning for code proposal when base==target, got:\n%s", out)
	}

	// Explicit --mode plan -> MUST NOT warn.
	code, out, errOut = runCLI("post", "-C", repo, "--as", "claude-1", "--kind", "proposal", "--mode", "plan", "-m", "plan")
	if code != 0 {
		t.Fatalf("post plan failed: %d %s %s", code, out, errOut)
	}
	if strings.Contains(out, "WARNING:") {
		t.Fatalf("plan proposal should not warn on base==target:\n%s", out)
	}

	// Explicit --base c1 with --mode code -> MUST NOT warn and should show changed files on read.
	code, out, errOut = runCLI("post", "-C", repo, "--as", "claude-1", "--kind", "proposal", "--mode", "code", "--base", c1, "-m", "review c2 with base")
	if code != 0 {
		t.Fatalf("post with --base failed: %d %s %s", code, out, errOut)
	}
	if strings.Contains(out, "WARNING:") {
		t.Fatalf("proposal with explicit --base should not warn:\n%s", out)
	}
	code, readOut, errOut := runCLI("read", "-C", repo, "--round", "3")
	if code != 0 || !strings.Contains(readOut, "git_base: "+c1) || !strings.Contains(readOut, "changed_files: a.txt") {
		t.Fatalf("expected git_base and changed_files on round 3, got code=%d out=%q err=%q", code, readOut, errOut)
	}
}

func TestFormatLargeRepoWarning(t *testing.T) {
	const (
		entryLimit = 100_000
		packLimit  = 1024 * 1024 // 1 GiB in KiB
	)

	// At or below both thresholds -> no warning.
	if w := formatLargeRepoWarning(entryLimit, packLimit, entryLimit, packLimit); w != "" {
		t.Fatalf("expected empty warning at exact boundary, got %q", w)
	}

	// Exceeds tracked-file count only (e.g. shallow llvm-project: 195k files, 352 MiB pack).
	wFiles := formatLargeRepoWarning(195_824, 360_494, entryLimit, packLimit)
	for _, want := range []string{"195824 tracked files", "warn the human", "--no-checkout", "sparse-checkout"} {
		if !strings.Contains(wFiles, want) {
			t.Fatalf("file-count warning missing %q:\n%s", want, wFiles)
		}
	}
	if strings.Contains(wFiles, "size-pack") {
		t.Fatalf("file-count-only warning should not mention size-pack:\n%s", wFiles)
	}

	// Exceeds size-pack only (e.g. binary-heavy repo > 1 GiB).
	wPack := formatLargeRepoWarning(50, 1572864, entryLimit, packLimit)
	for _, want := range []string{"size-pack 1.5 GiB", "warn the human", "--no-checkout", "sparse-checkout"} {
		if !strings.Contains(wPack, want) {
			t.Fatalf("pack-size warning missing %q:\n%s", want, wPack)
		}
	}

	// Exceeds both thresholds -> reports both.
	wBoth := formatLargeRepoWarning(120_000, 2*1024*1024, entryLimit, packLimit)
	if !strings.Contains(wBoth, "120000 tracked files") || !strings.Contains(wBoth, "size-pack 2.0 GiB") {
		t.Fatalf("combined warning missing expected metrics:\n%s", wBoth)
	}
}

type failingWriter struct{ err error }

func (f failingWriter) Write([]byte) (int, error) { return 0, f.err }

func TestStatusAsFlagEmptyReadJSONAndBrokenPipeWait(t *testing.T) {
	roomDir := filepath.Join(t.TempDir(), "room")
	ws := t.TempDir()

	runCLI := func(args ...string) (int, string, string) {
		var out, errBuf bytes.Buffer
		code := Run(args, Deps{
			Version: "test",
			Stdin:   strings.NewReader(""),
			Stdout:  &out,
			Stderr:  &errBuf,
		})
		return code, out.String(), errBuf.String()
	}

	if code, _, e := runCLI("start", "-C", ws, "--dir", roomDir, "--model", "claude"); code != 0 {
		t.Fatalf("start: %s", e)
	}
	if code, _, e := runCLI("join", "-C", ws, "--dir", roomDir, "--model", "qwen4"); code != 0 {
		t.Fatalf("join: %s", e)
	}

	// status accepts --as <id> for consistency with other commands, and rejects invalid IDs.
	code, out, errOut := runCLI("status", "-C", ws, "--dir", roomDir, "--as", "qwen4-1")
	if code != 0 || !strings.Contains(out, "qwen4-1") {
		t.Fatalf("status --as failed: code=%d out=%q err=%q", code, out, errOut)
	}
	code, _, errOut = runCLI("status", "-C", ws, "--dir", roomDir, "--as", "../bad")
	if code == 0 || !strings.Contains(errOut, "invalid participant ID") {
		t.Fatalf("expected invalid participant ID error on status --as, got code=%d err=%q", code, errOut)
	}

	// Empty read --json returns [] (never null).
	code, out, errOut = runCLI("read", "-C", ws, "--dir", roomDir, "--as", "qwen4-1", "--json")
	if code != 0 || strings.TrimSpace(out) != "[]" {
		t.Fatalf("expected empty JSON array [], got code=%d out=%q err=%q", code, out, errOut)
	}

	// Post proposal, read it once, then re-read with --as (no scope flag) -> clear unread hint.
	if code, _, e := runCLI("post", "-C", ws, "--dir", roomDir, "--as", "claude-1", "--kind", "proposal", "--mode", "plan", "-m", "plan r1"); code != 0 {
		t.Fatalf("proposal r1: %s", e)
	}
	if code, _, e := runCLI("read", "-C", ws, "--dir", roomDir, "--as", "qwen4-1"); code != 0 {
		t.Fatalf("read r1: %s", e)
	}
	code, out, errOut = runCLI("read", "-C", ws, "--dir", roomDir, "--as", "qwen4-1")
	if code != 0 || !strings.Contains(out, "no unread messages") || !strings.Contains(out, "--round 1") {
		t.Fatalf("expected helpful unread hint, got code=%d out=%q err=%q", code, out, errOut)
	}

	// Open round 2 and run `convene wait` with a failing stdout (broken pipe).
	if code, _, e := runCLI("post", "-C", ws, "--dir", roomDir, "--as", "claude-1", "--kind", "proposal", "--mode", "plan", "-m", "plan r2"); code != 0 {
		t.Fatalf("proposal r2: %s", e)
	}
	var errBuf bytes.Buffer
	code = Run([]string{"wait", "-C", ws, "--dir", roomDir, "--as", "qwen4-1"}, Deps{
		Version: "test",
		Stdin:   strings.NewReader(""),
		Stdout:  failingWriter{err: errors.New("broken pipe")},
		Stderr:  &errBuf,
	})
	if code == 0 {
		t.Fatalf("expected non-zero exit when wait stdout fails")
	}

	// A healthy wait afterwards MUST still receive round 2!
	code, out, errOut = runCLI("wait", "-C", ws, "--dir", roomDir, "--as", "qwen4-1")
	if code != 0 || !strings.Contains(out, "event: proposal") || !strings.Contains(out, "plan r2") {
		t.Fatalf("expected healthy wait to still receive round 2, got code=%d out=%q err=%q", code, out, errOut)
	}
}

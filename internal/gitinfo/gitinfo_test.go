package gitinfo

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run(t, dir, "git", "init")
	run(t, dir, "git", "config", "user.name", "Test User")
	run(t, dir, "git", "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("v1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	run(t, dir, "git", "add", "-A")
	run(t, dir, "git", "commit", "-m", "initial")
	return dir
}

func run(t *testing.T, dir string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v failed: %v\n%s", name, args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestInspectLinkedWorktreesShareCommonDir(t *testing.T) {
	repo := initTestRepo(t)
	wtDir := filepath.Join(t.TempDir(), "linked-wt")
	run(t, repo, "git", "worktree", "add", "--detach", wtDir, "HEAD")
	defer func() {
		_ = exec.Command("git", "-C", repo, "worktree", "remove", "--force", wtDir).Run()
	}()

	mainInfo, err := Inspect(repo)
	if err != nil {
		t.Fatalf("Inspect main: %v", err)
	}
	wtInfo, err := Inspect(wtDir)
	if err != nil {
		t.Fatalf("Inspect linked worktree: %v", err)
	}
	if !mainInfo.IsRepo || !wtInfo.IsRepo {
		t.Fatalf("expected both to be git repos: main=%+v wt=%+v", mainInfo, wtInfo)
	}
	if mainInfo.CommonDir != wtInfo.CommonDir {
		t.Fatalf("CommonDir mismatch: main=%q wt=%q", mainInfo.CommonDir, wtInfo.CommonDir)
	}
	if mainInfo.RepoName != wtInfo.RepoName {
		t.Fatalf("RepoName mismatch: main=%q wt=%q", mainInfo.RepoName, wtInfo.RepoName)
	}
	if mainInfo.WorktreeRoot == wtInfo.WorktreeRoot {
		t.Fatalf("expected distinct WorktreeRoot paths, both %q", mainInfo.WorktreeRoot)
	}
}

func TestCaptureSnapshotCleanDirtyAndCleanup(t *testing.T) {
	repo := initTestRepo(t)
	head := run(t, repo, "git", "rev-parse", "HEAD")

	// Clean snapshot pins HEAD directly.
	cleanSnap, err := CaptureSnapshot(repo, "myrepo-1234", 1, "")
	if err != nil {
		t.Fatalf("CaptureSnapshot clean: %v", err)
	}
	if cleanSnap.Dirty {
		t.Fatalf("expected clean snapshot")
	}
	if cleanSnap.TargetCommit != head || cleanSnap.TargetKind != "commit" {
		t.Fatalf("unexpected clean snap: %+v (head=%s)", cleanSnap, head)
	}
	if cleanSnap.TargetRef != "refs/convene/myrepo-1234/round-1" {
		t.Fatalf("unexpected ref: %s", cleanSnap.TargetRef)
	}

	// Dirty working tree: modify tracked file AND add an untracked file.
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("v2-dirty\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "untracked.txt"), []byte("brand-new\n"), 0644); err != nil {
		t.Fatal(err)
	}
	beforeStatus := run(t, repo, "git", "status", "--porcelain=v1", "-uall")
	beforeStash := run(t, repo, "git", "stash", "list")

	dirtySnap, err := CaptureSnapshot(repo, "myrepo-1234", 2, "")
	if err != nil {
		t.Fatalf("CaptureSnapshot dirty: %v", err)
	}
	if !dirtySnap.Dirty || dirtySnap.TargetKind != "snapshot" {
		t.Fatalf("expected dirty snapshot, got %+v", dirtySnap)
	}
	if dirtySnap.TargetCommit == head {
		t.Fatalf("expected new commit OID for dirty snapshot, got HEAD")
	}

	// Verify lead working tree, index, and stash list were completely untouched.
	afterStatus := run(t, repo, "git", "status", "--porcelain=v1", "-uall")
	afterStash := run(t, repo, "git", "stash", "list")
	if beforeStatus != afterStatus {
		t.Fatalf("working tree status changed:\nbefore: %q\nafter:  %q", beforeStatus, afterStatus)
	}
	if beforeStash != afterStash {
		t.Fatalf("stash list changed: before=%q after=%q", beforeStash, afterStash)
	}

	// Verify a peer worktree checked out at TargetCommit sees both modified and untracked files.
	peerWT := filepath.Join(t.TempDir(), "peer-wt")
	run(t, repo, "git", "worktree", "add", "--detach", peerWT, dirtySnap.TargetCommit)
	defer func() {
		_ = exec.Command("git", "-C", repo, "worktree", "remove", "--force", peerWT).Run()
	}()

	gotA, err := os.ReadFile(filepath.Join(peerWT, "a.txt"))
	if err != nil || string(gotA) != "v2-dirty\n" {
		t.Fatalf("peer worktree a.txt = %q (err=%v), want v2-dirty", string(gotA), err)
	}
	gotU, err := os.ReadFile(filepath.Join(peerWT, "untracked.txt"))
	if err != nil || string(gotU) != "brand-new\n" {
		t.Fatalf("peer worktree untracked.txt = %q (err=%v), want brand-new", string(gotU), err)
	}

	// Cleanup removes all refs/convene/myrepo-1234/* refs.
	if err := CleanupRoomRefs(repo, "myrepo-1234"); err != nil {
		t.Fatalf("CleanupRoomRefs: %v", err)
	}
	refs := run(t, repo, "git", "for-each-ref", "refs/convene/myrepo-1234/")
	if refs != "" {
		t.Fatalf("expected empty refs after cleanup, got:\n%s", refs)
	}
}

func TestIndexEntryCountAndPackSize(t *testing.T) {
	repo := initTestRepo(t)
	n, err := IndexEntryCount(repo)
	if err != nil || n != 1 {
		t.Fatalf("IndexEntryCount initial = %d, err=%v; want 1", n, err)
	}

	if err := os.WriteFile(filepath.Join(repo, "b.txt"), []byte("b\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "c.txt"), []byte("c\n"), 0644); err != nil {
		t.Fatal(err)
	}
	run(t, repo, "git", "add", "-A")
	run(t, repo, "git", "commit", "-m", "more")

	n, err = IndexEntryCount(repo)
	if err != nil || n != 3 {
		t.Fatalf("IndexEntryCount after add = %d, err=%v; want 3", n, err)
	}

	// Linked worktree also resolves its own index accurately.
	wt := filepath.Join(t.TempDir(), "wt")
	run(t, repo, "git", "worktree", "add", "--detach", wt, "HEAD")
	defer func() {
		_ = exec.Command("git", "-C", repo, "worktree", "remove", "--force", wt).Run()
	}()
	nWT, err := IndexEntryCount(wt)
	if err != nil || nWT != 3 {
		t.Fatalf("IndexEntryCount linked worktree = %d, err=%v; want 3", nWT, err)
	}

	// Invalid header returns error.
	badIdx := filepath.Join(t.TempDir(), "bad")
	if err := os.WriteFile(badIdx, []byte("NOPE00000000"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadIndexEntryCount(badIdx); err == nil {
		t.Fatal("expected error on non-DIRC index header")
	}

	// ParseCountObjectsSizePackKiB parses KiB values accurately.
	sample := "count: 0\nsize: 0\nin-pack: 205288\npacks: 1\nsize-pack: 1572864\n"
	if got := ParseCountObjectsSizePackKiB(sample); got != 1572864 {
		t.Fatalf("ParseCountObjectsSizePackKiB = %d, want 1572864", got)
	}

	// Real git gc packs objects and PackSizeKiB succeeds.
	run(t, repo, "git", "gc", "-q")
	packKiB, err := PackSizeKiB(repo)
	if err != nil || packKiB < 1 {
		t.Fatalf("PackSizeKiB after git gc = %d, err=%v; want >= 1", packKiB, err)
	}
}

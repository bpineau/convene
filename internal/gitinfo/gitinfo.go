package gitinfo

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	// LargePackThresholdKiB is 1 GiB in KiB (matching git count-objects -v units).
	LargePackThresholdKiB int64 = 1024 * 1024
	// LargeIndexEntriesThreshold is the tracked file count above which a full worktree
	// checkout becomes costly in time and disk space (195k files in llvm-project = 2.8 GiB, 18.8s).
	LargeIndexEntriesThreshold uint32 = 100_000
)

// RepoInfo describes the git context of a workspace directory.
type RepoInfo struct {
	IsRepo       bool
	WorktreeRoot string // canonical path to this worktree root
	CommonDir    string // canonical path to shared .git dir (same across all worktrees)
	RepoName     string // human-readable repo name derived from CommonDir
}

// Snapshot describes an immutable git target pinned for a proposal round.
type Snapshot struct {
	WorktreeRoot string
	Branch       string
	Head         string
	Base         string
	TargetCommit string
	TargetRef    string
	TargetKind   string // "commit" or "snapshot"
	Dirty        bool
	ChangedFiles []string
}

// Inspect discovers whether dir belongs to a git repository and resolves
// both the current worktree root and the shared common git directory.
func Inspect(dir string) (RepoInfo, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return RepoInfo{}, err
	}
	if resolved, err := filepath.EvalSymlinks(absDir); err == nil {
		absDir = resolved
	}

	commonOut, err := runGit(absDir, nil, "rev-parse", "--git-common-dir")
	if err != nil {
		return RepoInfo{IsRepo: false}, nil
	}
	commonDir := strings.TrimSpace(commonOut)
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(absDir, commonDir)
	}
	commonDir = filepath.Clean(commonDir)
	if resolved, err := filepath.EvalSymlinks(commonDir); err == nil {
		commonDir = resolved
	}

	wtRoot := absDir
	if topOut, err := runGit(absDir, nil, "rev-parse", "--show-toplevel"); err == nil {
		top := strings.TrimSpace(topOut)
		if top != "" {
			if resolved, err := filepath.EvalSymlinks(top); err == nil {
				top = resolved
			}
			wtRoot = filepath.Clean(top)
		}
	}

	repoName := deriveRepoName(commonDir, wtRoot)
	return RepoInfo{
		IsRepo:       true,
		WorktreeRoot: wtRoot,
		CommonDir:    commonDir,
		RepoName:     repoName,
	}, nil
}

func deriveRepoName(commonDir, wtRoot string) string {
	base := filepath.Base(commonDir)
	if base == ".git" {
		return filepath.Base(filepath.Dir(commonDir))
	}
	if strings.HasSuffix(base, ".git") && len(base) > 4 {
		return strings.TrimSuffix(base, ".git")
	}
	return filepath.Base(wtRoot)
}

// HeadCommit returns the current HEAD commit SHA for dir, or empty string if
// dir is not a git repo or HEAD is unborn.
func HeadCommit(dir string) string {
	info, err := Inspect(dir)
	if err != nil || !info.IsRepo {
		return ""
	}
	out, err := runGit(info.WorktreeRoot, nil, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// ReadIndexEntryCount reads the tracked entry count from the 12-byte DIRC header
// of a git index file in O(1) without spawning a git subprocess.
func ReadIndexEntryCount(indexPath string) (uint32, error) {
	f, err := os.Open(indexPath)
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()

	var hdr [12]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return 0, err
	}
	if string(hdr[0:4]) != "DIRC" {
		return 0, fmt.Errorf("unexpected git index signature %q", string(hdr[0:4]))
	}
	return binary.BigEndian.Uint32(hdr[8:12]), nil
}

// IndexEntryCount returns the tracked file count from dir's git index header.
func IndexEntryCount(dir string) (uint32, error) {
	fastPath := filepath.Join(dir, ".git", "index")
	if n, err := ReadIndexEntryCount(fastPath); err == nil {
		return n, nil
	}
	idxOut, err := runGit(dir, nil, "rev-parse", "--git-path", "index")
	if err != nil {
		return 0, err
	}
	idxPath := strings.TrimSpace(idxOut)
	if !filepath.IsAbs(idxPath) {
		idxPath = filepath.Join(dir, idxPath)
	}
	return ReadIndexEntryCount(idxPath)
}

// ParseCountObjectsSizePackKiB parses the "size-pack: <N>" KiB field from
// `git count-objects -v` output.
func ParseCountObjectsSizePackKiB(out string) int64 {
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "size-pack:") {
			raw := strings.TrimSpace(strings.TrimPrefix(line, "size-pack:"))
			if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n >= 0 {
				return n
			}
		}
	}
	return 0
}

// PackSizeKiB runs `git count-objects -v` in dir and returns size-pack in KiB.
func PackSizeKiB(dir string) (int64, error) {
	out, err := runGit(dir, nil, "count-objects", "-v")
	if err != nil {
		return 0, err
	}
	return ParseCountObjectsSizePackKiB(out), nil
}

// CaptureSnapshot pins an immutable commit representing the exact current
// state of the worktree (HEAD if clean; otherwise a snapshot commit created
// with a temporary index so the working tree, real index, and stash list are
// never modified). The commit is kept alive under refs/convene/<roomID>/round-<round>.
func CaptureSnapshot(worktreeDir, roomID string, round int, baseRef string) (Snapshot, error) {
	info, err := Inspect(worktreeDir)
	if err != nil {
		return Snapshot{}, err
	}
	if !info.IsRepo {
		return Snapshot{}, fmt.Errorf("%s is not a git repository", worktreeDir)
	}

	wt := info.WorktreeRoot
	snap := Snapshot{
		WorktreeRoot: wt,
	}

	if branchOut, err := runGit(wt, nil, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
		snap.Branch = strings.TrimSpace(branchOut)
	}

	headOut, headErr := runGit(wt, nil, "rev-parse", "--verify", "HEAD")
	hasHead := headErr == nil
	if hasHead {
		snap.Head = strings.TrimSpace(headOut)
	}

	statusOut, err := runGit(wt, nil, "status", "--porcelain=v1", "-uall")
	if err != nil {
		return Snapshot{}, fmt.Errorf("git status: %w", err)
	}
	changed := parsePorcelainFiles(statusOut)
	snap.ChangedFiles = changed
	snap.Dirty = len(changed) > 0

	if baseRef != "" {
		if resolved, err := runGit(wt, nil, "rev-parse", "--verify", baseRef+"^{commit}"); err == nil {
			snap.Base = strings.TrimSpace(resolved)
		} else {
			snap.Base = baseRef
		}
	} else if hasHead {
		snap.Base = snap.Head
	}

	if !snap.Dirty && hasHead {
		snap.TargetCommit = snap.Head
		snap.TargetKind = "commit"
	} else {
		commitOID, err := createWorktreeSnapshotCommit(wt, snap.Head, hasHead, roomID, round)
		if err != nil {
			return Snapshot{}, err
		}
		snap.TargetCommit = commitOID
		if hasHead && commitOID == snap.Head {
			snap.TargetKind = "commit"
		} else {
			snap.TargetKind = "snapshot"
		}
	}

	refName := fmt.Sprintf("refs/convene/%s/round-%d", sanitizeRefSegment(roomID), round)
	if _, err := runGit(wt, nil, "update-ref", refName, snap.TargetCommit); err != nil {
		return Snapshot{}, fmt.Errorf("pin ref %s: %w", refName, err)
	}
	snap.TargetRef = refName

	// Compute the full list of files changed between base and target commit (covers
	// both committed commits since base and any dirty/untracked snapshot edits).
	if snap.Base != "" && snap.TargetCommit != "" && snap.Base != snap.TargetCommit {
		if diffOut, err := runGit(wt, nil, "diff", "--name-only", snap.Base+".."+snap.TargetCommit); err == nil {
			var diffFiles []string
			for _, line := range strings.Split(strings.TrimSpace(diffOut), "\n") {
				line = strings.TrimSpace(line)
				if line != "" {
					diffFiles = append(diffFiles, line)
				}
			}
			snap.ChangedFiles = diffFiles
		}
	}

	return snap, nil
}

// CleanupRoomRefs deletes all refs/convene/<roomID>/* refs in the repo.
// Safe to call even if dir is not a git repo or no refs exist.
func CleanupRoomRefs(dir, roomID string) error {
	info, err := Inspect(dir)
	if err != nil || !info.IsRepo {
		return nil
	}
	prefix := fmt.Sprintf("refs/convene/%s/", sanitizeRefSegment(roomID))
	out, err := runGit(info.WorktreeRoot, nil, "for-each-ref", "--format=%(refname)", prefix)
	if err != nil {
		return nil
	}
	var firstErr error
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		ref := strings.TrimSpace(line)
		if ref == "" {
			continue
		}
		if _, err := runGit(info.WorktreeRoot, nil, "update-ref", "-d", ref); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func createWorktreeSnapshotCommit(wt, headOID string, hasHead bool, roomID string, round int) (string, error) {
	tmpDir := ""
	if fi, err := os.Stat("/tmp"); err == nil && fi.IsDir() {
		tmpDir = "/tmp"
	}
	tmpFile, err := os.CreateTemp(tmpDir, "convene-idx-*")
	if err != nil {
		return "", fmt.Errorf("create temp index: %w", err)
	}
	tmpIdx := tmpFile.Name()
	_ = tmpFile.Close()
	defer func() { _ = os.Remove(tmpIdx) }()

	// Seed the temporary index from the real index if it exists, otherwise start empty.
	realIdxOut, err := runGit(wt, nil, "rev-parse", "--git-path", "index")
	if err == nil {
		realIdx := strings.TrimSpace(realIdxOut)
		if !filepath.IsAbs(realIdx) {
			realIdx = filepath.Join(wt, realIdx)
		}
		if _, statErr := os.Stat(realIdx); statErr == nil {
			if err := copyFile(realIdx, tmpIdx); err != nil {
				return "", fmt.Errorf("copy index: %w", err)
			}
		} else {
			_ = os.Remove(tmpIdx)
		}
	} else {
		_ = os.Remove(tmpIdx)
	}

	idxEnv := []string{"GIT_INDEX_FILE=" + tmpIdx}
	if _, err := runGit(wt, idxEnv, "add", "-A"); err != nil {
		return "", fmt.Errorf("snapshot git add -A: %w", err)
	}
	treeOut, err := runGit(wt, idxEnv, "write-tree")
	if err != nil {
		return "", fmt.Errorf("snapshot git write-tree: %w", err)
	}
	treeOID := strings.TrimSpace(treeOut)

	// If tree matches HEAD^{tree} exactly, return HEAD directly.
	if hasHead {
		if headTreeOut, err := runGit(wt, nil, "rev-parse", "--verify", "HEAD^{tree}"); err == nil {
			if strings.TrimSpace(headTreeOut) == treeOID {
				return headOID, nil
			}
		}
	}

	commitEnv := []string{
		"GIT_AUTHOR_NAME=convene",
		"GIT_AUTHOR_EMAIL=convene@local",
		"GIT_COMMITTER_NAME=convene",
		"GIT_COMMITTER_EMAIL=convene@local",
	}
	args := []string{"commit-tree", treeOID}
	if hasHead {
		args = append(args, "-p", headOID)
	}
	args = append(args, "-m", fmt.Sprintf("convene snapshot %s round %d", roomID, round))
	commitOut, err := runGit(wt, commitEnv, args...)
	if err != nil {
		return "", fmt.Errorf("snapshot git commit-tree: %w", err)
	}
	return strings.TrimSpace(commitOut), nil
}

func parsePorcelainFiles(out string) []string {
	var files []string
	for _, line := range strings.Split(out, "\n") {
		if len(line) < 4 {
			continue
		}
		pathPart := strings.TrimSpace(line[3:])
		if idx := strings.Index(pathPart, " -> "); idx >= 0 {
			pathPart = strings.TrimSpace(pathPart[idx+4:])
		}
		pathPart = strings.Trim(pathPart, "\"")
		if pathPart != "" {
			files = append(files, pathPart)
		}
	}
	return files
}

func sanitizeRefSegment(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		return "room"
	}
	return res
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func runGit(dir string, extraEnv []string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg != "" {
			return "", fmt.Errorf("%w: %s", err, errMsg)
		}
		return "", err
	}
	return stdout.String(), nil
}

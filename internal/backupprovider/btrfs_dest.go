// SPDX-License-Identifier: GPL-3.0-or-later

package backupprovider

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/puqcloud/puq-nas/internal/fsutil"
	"github.com/puqcloud/puq-nas/internal/sysexec"
)

const backupDirName = "@puq-backups"

// testDestRootOverride is used exclusively by unit tests in this package to test under t.TempDir().
var testDestRootOverride string

// BtrfsTreeEntry represents a file or directory inside a read-only Btrfs backup snapshot.
type BtrfsTreeEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size"`
	ModTime string `json:"mod_time"`
}

func resolveBackupBaseDir(slotOrVolRoot string) (string, error) {
	clean := filepath.Clean(strings.TrimSpace(slotOrVolRoot))
	if clean == "" || !filepath.IsAbs(clean) {
		return "", errors.New("destination root must be an absolute path")
	}
	if strings.HasPrefix(clean, "/mnt/volumes/") {
		// Allow either /mnt/volumes/<vol_id>/@puq-backups or /mnt/volumes/<vol_id>/@puq-apps/...
		parts := strings.Split(strings.TrimPrefix(clean, "/mnt/volumes/"), "/")
		if len(parts) == 0 || parts[0] == "" {
			return "", errors.New("invalid volume path")
		}
		volRoot := filepath.Join("/mnt/volumes", parts[0])
		if len(parts) == 1 {
			return filepath.Join(volRoot, backupDirName), nil
		}
		return fsutil.ResolveUnderRoot(volRoot, strings.Join(parts[1:], "/"))
	}
	if strings.HasPrefix(clean, "/puq/slots/backup_storage") {
		if st, err := os.Stat("/puq/slots/backup_storage"); err == nil && st.IsDir() {
			return clean, nil
		}
		// Host-side resolution for containerized Backup Center calling over host.sock
		matches, _ := filepath.Glob("/mnt/volumes/*/@puq-apps/puq-nas-app-backup-center/slots/backup_storage")
		if len(matches) == 0 {
			matches, _ = filepath.Glob("/mnt/volumes/*/@puq-apps/*/slots/backup_storage")
		}
		if len(matches) > 0 {
			hostSlot := matches[0]
			rel := strings.TrimPrefix(strings.TrimPrefix(clean, "/puq/slots/backup_storage"), "/")
			if rel == "" {
				return hostSlot, nil
			}
			return fsutil.ResolveUnderRoot(hostSlot, rel)
		}
		return clean, nil
	}
	if testDestRootOverride != "" && strings.HasPrefix(clean, testDestRootOverride) {
		return clean, nil
	}
	return "", fmt.Errorf("destination path %q is outside allowed storage roots", clean)
}

func validateSafeSegment(seg string) (string, error) {
	s := strings.TrimSpace(seg)
	if s == "" || s == "." || s == ".." || strings.ContainsAny(s, "/\\") {
		return "", fmt.Errorf("invalid path segment %q", seg)
	}
	return s, nil
}

// BeginBtrfsRun prepares .in-progress/<job_id>/<run_id> as a writable Btrfs subvolume (or CoW snapshot of parent_version).
func BeginBtrfsRun(ctx context.Context, destRoot, jobID, runID, parentVersion string) (string, error) {
	base, err := resolveBackupBaseDir(destRoot)
	if err != nil {
		return "", err
	}
	jSeg, err := validateSafeSegment(jobID)
	if err != nil {
		return "", err
	}
	rSeg, err := validateSafeSegment(runID)
	if err != nil {
		return "", err
	}
	inProgParent := filepath.Join(base, ".in-progress", jSeg)
	if err := os.MkdirAll(inProgParent, 0o755); err != nil {
		return "", err
	}
	runPath := filepath.Join(inProgParent, rSeg)
	_ = removeBtrfsSubvolOrDir(ctx, runPath)

	if pSeg, perr := validateSafeSegment(parentVersion); perr == nil {
		parentPath := filepath.Join(base, "jobs", jSeg, "versions", pSeg)
		if st, serr := os.Stat(parentPath); serr == nil && st.IsDir() {
			if _, berr := sysexec.Run(ctx, 30*time.Second, "btrfs", "subvolume", "snapshot", parentPath, runPath); berr == nil {
				return runPath, nil
			}
			// Fallback when parentPath is a plain directory rather than a Btrfs subvolume.
			if merr := os.MkdirAll(runPath, 0o755); merr == nil {
				if _, cerr := sysexec.Run(ctx, 5*time.Minute, "cp", "-a", "--reflink=auto", parentPath+"/.", runPath+"/"); cerr == nil {
					return runPath, nil
				}
				_ = os.RemoveAll(runPath)
			}
		}
	}
	if _, berr := sysexec.Run(ctx, 20*time.Second, "btrfs", "subvolume", "create", runPath); berr != nil {
		if merr := os.MkdirAll(runPath, 0o755); merr != nil {
			return "", fmt.Errorf("create run dir: %w", berr)
		}
	}
	return runPath, nil
}

// FinalizeBtrfsRun atomically moves .in-progress/<job_id>/<run_id> to jobs/<job_id>/versions/<version_tag> and marks it read-only.
func FinalizeBtrfsRun(ctx context.Context, destRoot, jobID, runID, versionTag string) (string, error) {
	base, err := resolveBackupBaseDir(destRoot)
	if err != nil {
		return "", err
	}
	jSeg, err := validateSafeSegment(jobID)
	if err != nil {
		return "", err
	}
	rSeg, err := validateSafeSegment(runID)
	if err != nil {
		return "", err
	}
	vSeg, err := validateSafeSegment(versionTag)
	if err != nil {
		return "", err
	}
	runPath := filepath.Join(base, ".in-progress", jSeg, rSeg)
	if _, err := os.Stat(runPath); err != nil {
		return "", fmt.Errorf("in-progress run path missing: %w", err)
	}
	versionsDir := filepath.Join(base, "jobs", jSeg, "versions")
	if err := os.MkdirAll(versionsDir, 0o755); err != nil {
		return "", err
	}
	finalPath := filepath.Join(versionsDir, vSeg)
	if err := os.Rename(runPath, finalPath); err != nil {
		return "", fmt.Errorf("promote snapshot: %w", err)
	}
	_, _ = sysexec.Run(ctx, 15*time.Second, "btrfs", "property", "set", "-ts", finalPath, "ro", "true")
	invalidateBtrfsStatsCache(base)
	return finalPath, nil
}

// AbortBtrfsRun removes an interrupted .in-progress run subvolume.
func AbortBtrfsRun(ctx context.Context, destRoot, jobID, runID string) error {
	base, err := resolveBackupBaseDir(destRoot)
	if err != nil {
		return err
	}
	jSeg, err := validateSafeSegment(jobID)
	if err != nil {
		return err
	}
	rSeg, err := validateSafeSegment(runID)
	if err != nil {
		return err
	}
	return removeBtrfsSubvolOrDir(ctx, filepath.Join(base, ".in-progress", jSeg, rSeg))
}

// GCBtrfsInProgress cleans orphaned .in-progress subvolumes/directories older than minAge.
func GCBtrfsInProgress(ctx context.Context, destRoot string, minAge time.Duration) (int, error) {
	base, err := resolveBackupBaseDir(destRoot)
	if err != nil {
		return 0, err
	}
	inProgRoot := filepath.Join(base, ".in-progress")
	jobDirs, err := os.ReadDir(inProgRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	removed := 0
	cutoff := time.Now().Add(-minAge)
	for _, jd := range jobDirs {
		if !jd.IsDir() {
			continue
		}
		jPath := filepath.Join(inProgRoot, jd.Name())
		runs, rerr := os.ReadDir(jPath)
		if rerr != nil {
			continue
		}
		for _, rn := range runs {
			rPath := filepath.Join(jPath, rn.Name())
			if info, serr := rn.Info(); serr == nil && minAge > 0 && info.ModTime().After(cutoff) {
				continue
			}
			if removeBtrfsSubvolOrDir(ctx, rPath) == nil {
				removed++
			}
		}
	}
	return removed, nil
}

// DeleteBtrfsSnapshot deletes a finalized RO snapshot version.
func DeleteBtrfsSnapshot(ctx context.Context, destRoot, jobID, versionTag string) error {
	base, err := resolveBackupBaseDir(destRoot)
	if err != nil {
		return err
	}
	jSeg, err := validateSafeSegment(jobID)
	if err != nil {
		return err
	}
	vSeg, err := validateSafeSegment(versionTag)
	if err != nil {
		return err
	}
	target := filepath.Join(base, "jobs", jSeg, "versions", vSeg)
	err = removeBtrfsSubvolOrDir(ctx, target)
	invalidateBtrfsStatsCache(base)
	return err
}

// PurgeBtrfsJob deletes all versioned RO snapshots and in-progress runs belonging to a deleted backup job.
func PurgeBtrfsJob(ctx context.Context, destRoot, jobID string) (int, error) {
	base, err := resolveBackupBaseDir(destRoot)
	if err != nil {
		return 0, err
	}
	jSeg, err := validateSafeSegment(jobID)
	if err != nil {
		return 0, err
	}
	deleted := 0
	versionsDir := filepath.Join(base, "jobs", jSeg, "versions")
	if entries, rerr := os.ReadDir(versionsDir); rerr == nil {
		for _, ent := range entries {
			p := filepath.Join(versionsDir, ent.Name())
			if removeBtrfsSubvolOrDir(ctx, p) == nil {
				deleted++
			}
		}
	}
	jobDir := filepath.Join(base, "jobs", jSeg)
	_ = removeBtrfsSubvolOrDir(ctx, jobDir)
	inProgDir := filepath.Join(base, ".in-progress", jSeg)
	if entries, rerr := os.ReadDir(inProgDir); rerr == nil {
		for _, ent := range entries {
			_ = removeBtrfsSubvolOrDir(ctx, filepath.Join(inProgDir, ent.Name()))
		}
	}
	_ = os.RemoveAll(inProgDir)
	invalidateBtrfsStatsCache(base)
	return deleted, nil
}

func removeBtrfsSubvolOrDir(ctx context.Context, target string) error {
	if _, err := os.Stat(target); os.IsNotExist(err) {
		return nil
	}
	_, _ = sysexec.Run(ctx, 15*time.Second, "btrfs", "property", "set", "-ts", target, "ro", "false")
	if _, err := sysexec.Run(ctx, 30*time.Second, "btrfs", "subvolume", "delete", target); err == nil {
		return nil
	}
	return os.RemoveAll(target)
}

// WriteTarToRun extracts an incoming tar stream safely under the run directory.
func WriteTarToRun(destRoot, jobID, runID string, r io.Reader) (int64, error) {
	base, err := resolveBackupBaseDir(destRoot)
	if err != nil {
		return 0, err
	}
	jSeg, err := validateSafeSegment(jobID)
	if err != nil {
		return 0, err
	}
	rSeg, err := validateSafeSegment(runID)
	if err != nil {
		return 0, err
	}
	runPath := filepath.Join(base, ".in-progress", jSeg, rSeg)
	if _, err := os.Stat(runPath); err != nil {
		return 0, err
	}
	br := bufio.NewReader(r)
	var trSource io.Reader = br
	if magic, perr := br.Peek(2); perr == nil && len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, gerr := gzip.NewReader(br)
		if gerr != nil {
			return 0, gerr
		}
		defer func() { _ = gz.Close() }()
		trSource = gz
	}
	tr := tar.NewReader(trSource)
	var written int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return written, err
		}
		rel := strings.TrimPrefix(filepath.Clean("/"+hdr.Name), "/")
		if rel == "" || rel == "." {
			continue
		}
		target, perr := fsutil.ResolveUnderRoot(runPath, rel)
		if perr != nil {
			return written, perr
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, os.FileMode(hdr.Mode)&0o777|0o755); err != nil {
				return written, err
			}
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return written, err
			}
			_ = os.Remove(target)
			_ = os.Symlink(hdr.Linkname, target)
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return written, err
			}
			n, cerr := writeTarRegCoW(target, os.FileMode(hdr.Mode)&0o777|0o644, tr)
			written += n
			if cerr != nil {
				return written, cerr
			}
			_ = os.Chtimes(target, hdr.AccessTime, hdr.ModTime)
		}
	}
	return written, nil
}

const fallocPunchHoleFlags = 0x03 // FALLOC_FL_KEEP_SIZE | FALLOC_FL_PUNCH_HOLE

func punchZeroOrWrite(f *os.File, off, length int64, zeroBuf []byte, allowPunch bool) error {
	if allowPunch && length >= 4096 {
		if err := syscall.Fallocate(int(f.Fd()), fallocPunchHoleFlags, off, length); err == nil {
			return nil
		}
	}
	rem := length
	curOff := off
	for rem > 0 {
		n := int64(len(zeroBuf))
		if rem < n {
			n = rem
		}
		if _, err := f.WriteAt(zeroBuf[:n], curOff); err != nil {
			return err
		}
		curOff += n
		rem -= n
	}
	return nil
}

// writeTarRegCoW updates an existing Btrfs CoW-cloned file in-place without O_TRUNC,
// skipping identical 256 KiB blocks so untouched extents stay shared on Btrfs.
func writeTarRegCoW(target string, mode os.FileMode, r io.Reader) (int64, error) {
	st, statErr := os.Lstat(target)
	if statErr != nil || !st.Mode().IsRegular() {
		f, oerr := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
		if oerr != nil {
			return 0, oerr
		}
		n, cerr := copySparseTarEntry(f, r)
		_ = f.Close()
		return n, cerr
	}
	oldSize := st.Size()
	f, oerr := os.OpenFile(target, os.O_RDWR, mode)
	if oerr != nil {
		return 0, oerr
	}
	defer func() { _ = f.Close() }()

	const bufSize = 256 * 1024
	inBuf := make([]byte, bufSize)
	oldBuf := make([]byte, bufSize)
	var off int64
	trailingHole := false

	for {
		nr, rerr := r.Read(inBuf)
		if nr > 0 {
			chunk := inBuf[:nr]
			same := false
			if off+int64(nr) <= oldSize {
				if on, _ := f.ReadAt(oldBuf[:nr], off); on == nr && bytes.Equal(chunk, oldBuf[:nr]) {
					same = true
				}
			}
			if !same {
				if nr >= 4096 && isAllZeroBytes(chunk) {
					if off < oldSize {
						if err := punchZeroOrWrite(f, off, int64(nr), make([]byte, 64*1024), true); err != nil {
							return off, err
						}
						trailingHole = false
					} else {
						trailingHole = true
					}
				} else {
					if _, werr := f.WriteAt(chunk, off); werr != nil {
						return off, werr
					}
					trailingHole = false
				}
			} else {
				trailingHole = false
			}
			off += int64(nr)
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				if trailingHole || oldSize != off {
					if terr := f.Truncate(off); terr != nil {
						return off, terr
					}
				}
				return off, nil
			}
			return off, rerr
		}
	}
}

func isAllZeroBytes(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

// copySparseTarEntry writes regular file contents while punching sparse holes for >=4 KiB all-zero chunks.
func copySparseTarEntry(f *os.File, r io.Reader) (int64, error) {
	buf := make([]byte, 256*1024)
	var total int64
	trailingHole := false
	for {
		nr, rerr := r.Read(buf)
		if nr > 0 {
			chunk := buf[:nr]
			if nr >= 4096 && isAllZeroBytes(chunk) {
				if _, serr := f.Seek(int64(nr), io.SeekCurrent); serr != nil {
					nw, werr := f.Write(chunk)
					total += int64(nw)
					if werr != nil {
						return total, werr
					}
					trailingHole = false
				} else {
					total += int64(nr)
					trailingHole = true
				}
			} else {
				nw, werr := f.Write(chunk)
				total += int64(nw)
				if werr != nil {
					return total, werr
				}
				trailingHole = false
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				if trailingHole {
					if terr := f.Truncate(total); terr != nil {
						return total, terr
					}
				}
				return total, nil
			}
			return total, rerr
		}
	}
}

// BrowseSnapshotTree lists directory entries inside a finalized snapshot.
func BrowseSnapshotTree(destRoot, jobID, versionTag, relSub string) ([]BtrfsTreeEntry, error) {
	base, err := resolveBackupBaseDir(destRoot)
	if err != nil {
		return nil, err
	}
	jSeg, err := validateSafeSegment(jobID)
	if err != nil {
		return nil, err
	}
	vSeg, err := validateSafeSegment(versionTag)
	if err != nil {
		return nil, err
	}
	snapRoot := filepath.Join(base, "jobs", jSeg, "versions", vSeg)
	targetDir := snapRoot
	cleanSub := strings.TrimPrefix(filepath.Clean("/"+relSub), "/")
	if cleanSub != "" && cleanSub != "." {
		targetDir, err = fsutil.ResolveUnderRoot(snapRoot, cleanSub)
		if err != nil {
			return nil, err
		}
	}
	entries, err := os.ReadDir(targetDir)
	if err != nil {
		return nil, err
	}
	out := make([]BtrfsTreeEntry, 0, len(entries))
	for _, ent := range entries {
		info, ierr := ent.Info()
		var sz int64
		mod := ""
		if ierr == nil {
			sz = info.Size()
			mod = info.ModTime().UTC().Format(time.RFC3339)
		}
		relPath := ent.Name()
		if cleanSub != "" && cleanSub != "." {
			relPath = filepath.ToSlash(filepath.Join(cleanSub, ent.Name()))
		}
		out = append(out, BtrfsTreeEntry{
			Name:    ent.Name(),
			Path:    relPath,
			IsDir:   ent.IsDir(),
			Size:    sz,
			ModTime: mod,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// StreamSnapshotSubpath writes a tar stream of a file or directory inside a finalized snapshot.
func StreamSnapshotSubpath(destRoot, jobID, versionTag, relSub string, w io.Writer) error {
	base, err := resolveBackupBaseDir(destRoot)
	if err != nil {
		return err
	}
	jSeg, err := validateSafeSegment(jobID)
	if err != nil {
		return err
	}
	vSeg, err := validateSafeSegment(versionTag)
	if err != nil {
		return err
	}
	snapRoot := filepath.Join(base, "jobs", jSeg, "versions", vSeg)
	target := snapRoot
	cleanSub := strings.TrimPrefix(filepath.Clean("/"+relSub), "/")
	if cleanSub != "" && cleanSub != "." {
		target, err = fsutil.ResolveUnderRoot(snapRoot, cleanSub)
		if err != nil {
			return err
		}
	}
	tw := tar.NewWriter(w)
	defer func() { _ = tw.Close() }()
	return filepath.Walk(target, func(p string, info os.FileInfo, werr error) error {
		if werr != nil {
			return werr
		}
		rel, err := filepath.Rel(target, p)
		if err != nil {
			return err
		}
		if rel == "." {
			if !info.IsDir() {
				rel = filepath.Base(target)
			} else {
				return nil
			}
		}
		link := ""
		if info.Mode()&os.ModeSymlink != 0 {
			link, _ = os.Readlink(p)
		}
		hdr, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			_, cerr := io.Copy(tw, f)
			_ = f.Close()
			return cerr
		}
		return nil
	})
}

// StreamSnapshotSelection writes a tar stream containing one or more selected files or directories
// from a finalized snapshot.
func StreamSnapshotSelection(destRoot, jobID, versionTag, basePrefix string, relPaths []string, preserveRelative bool, w io.Writer) error {
	if len(relPaths) == 0 {
		return StreamSnapshotSubpath(destRoot, jobID, versionTag, basePrefix, w)
	}
	base, err := resolveBackupBaseDir(destRoot)
	if err != nil {
		return err
	}
	jSeg, err := validateSafeSegment(jobID)
	if err != nil {
		return err
	}
	vSeg, err := validateSafeSegment(versionTag)
	if err != nil {
		return err
	}
	snapRoot := filepath.Join(base, "jobs", jSeg, "versions", vSeg)
	rootBase := snapRoot
	cleanBase := strings.TrimPrefix(filepath.Clean("/"+basePrefix), "/")
	if cleanBase != "" && cleanBase != "." {
		rootBase, err = fsutil.ResolveUnderRoot(snapRoot, cleanBase)
		if err != nil {
			return err
		}
	}

	tw := tar.NewWriter(w)
	defer func() { _ = tw.Close() }()
	seen := make(map[string]bool)

	for _, rawRel := range relPaths {
		cleanRel := strings.TrimPrefix(filepath.Clean("/"+rawRel), "/")
		target := snapRoot
		if cleanRel != "" && cleanRel != "." {
			target, err = fsutil.ResolveUnderRoot(snapRoot, cleanRel)
			if err != nil {
				return err
			}
		}
		if werr := filepath.Walk(target, func(p string, info os.FileInfo, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			var rel string
			if preserveRelative {
				var rerr error
				rel, rerr = filepath.Rel(rootBase, p)
				if rerr != nil {
					return rerr
				}
				if rel == "." {
					if !info.IsDir() {
						rel = filepath.Base(target)
					} else {
						return nil
					}
				}
			} else {
				subRel, rerr := filepath.Rel(target, p)
				if rerr != nil {
					return rerr
				}
				if subRel == "." {
					rel = filepath.Base(target)
				} else {
					rel = filepath.Join(filepath.Base(target), subRel)
				}
			}
			tarName := filepath.ToSlash(rel)
			if tarName == "" || tarName == "." || seen[tarName] {
				return nil
			}
			seen[tarName] = true
			link := ""
			if info.Mode()&os.ModeSymlink != 0 {
				link, _ = os.Readlink(p)
			}
			hdr, herr := tar.FileInfoHeader(info, link)
			if herr != nil {
				return herr
			}
			hdr.Name = tarName
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			if info.Mode().IsRegular() {
				f, err := os.Open(p)
				if err != nil {
					return err
				}
				_, cerr := io.Copy(tw, f)
				_ = f.Close()
				return cerr
			}
			return nil
		}); werr != nil {
			return werr
		}
	}
	return nil
}

// VerifyBtrfsDestination runs btrfs scrub status / qemu-img check on VM images inside destRoot.
func VerifyBtrfsDestination(ctx context.Context, destRoot string) (string, error) {
	base, err := resolveBackupBaseDir(destRoot)
	if err != nil {
		return "", err
	}
	var report strings.Builder
	res, err := sysexec.Run(ctx, 2*time.Minute, "btrfs", "scrub", "status", base)
	if err != nil {
		report.WriteString("btrfs scrub status: unavailable; ")
	} else {
		report.WriteString(strings.TrimSpace(res.Stdout) + "; ")
	}
	checked := 0
	_ = filepath.Walk(filepath.Join(base, "jobs"), func(p string, info os.FileInfo, werr error) error {
		if werr != nil || info == nil || info.IsDir() {
			return nil
		}
		low := strings.ToLower(info.Name())
		if strings.HasSuffix(low, ".qcow2") || strings.HasSuffix(low, ".vma.zst") {
			if strings.HasSuffix(low, ".qcow2") {
				if _, qerr := sysexec.Run(ctx, 60*time.Second, "qemu-img", "check", p); qerr != nil {
					return fmt.Errorf("qemu-img check failed for %s: %w", p, qerr)
				}
			}
			checked++
		}
		return nil
	})
	report.WriteString(fmt.Sprintf("verified_images=%d", checked))
	return report.String(), nil
}

// FIDEDUPERANGE ioctl constants for Linux x86_64.
const ioctlFileDedupeRange = 0xC0189436

type fileDedupeRangeInfo struct {
	DestFD      int64
	DestOffset  uint64
	BytesDedup  uint64
	Status      int32
	Reserved    uint32
}

type fileDedupeRange struct {
	SrcOffset uint64
	SrcLength uint64
	DestCount uint16
	Reserved1 uint16
	Reserved2 uint32
	Info      fileDedupeRangeInfo
}

// DedupBtrfsDestination performs extent-level FIDEDUPERANGE deduplication across identical files in destRoot.
func DedupBtrfsDestination(ctx context.Context, destRoot string) (int64, error) {
	base, err := resolveBackupBaseDir(destRoot)
	if err != nil {
		return 0, err
	}
	type fileRef struct {
		path string
		size int64
	}
	bySize := make(map[int64][]fileRef)
	_ = filepath.Walk(filepath.Join(base, "jobs"), func(p string, info os.FileInfo, werr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if werr != nil || info == nil || !info.Mode().IsRegular() || info.Size() < 4096 {
			return nil
		}
		bySize[info.Size()] = append(bySize[info.Size()], fileRef{path: p, size: info.Size()})
		return nil
	})

	var savedBytes int64
	unlockedSnaps := make(map[string]bool)
	snapshotRootForFile := func(p string) string {
		jobsPrefix := filepath.Join(base, "jobs") + string(os.PathSeparator)
		if !strings.HasPrefix(p, jobsPrefix) {
			return ""
		}
		rel := strings.TrimPrefix(p, jobsPrefix)
		parts := strings.Split(rel, string(os.PathSeparator))
		if len(parts) >= 3 && parts[1] == "versions" {
			return filepath.Join(base, "jobs", parts[0], "versions", parts[2])
		}
		return ""
	}
	defer func() {
		for snapDir := range unlockedSnaps {
			_, _ = sysexec.Run(context.Background(), 15*time.Second, "btrfs", "property", "set", "-ts", snapDir, "ro", "true")
		}
		invalidateBtrfsStatsCache(base)
	}()

	for sz, refs := range bySize {
		if len(refs) < 2 {
			continue
		}
		srcFile, err := os.Open(refs[0].path)
		if err != nil {
			continue
		}
		for _, dstRef := range refs[1:] {
			if ctx.Err() != nil {
				_ = srcFile.Close()
				return savedBytes, ctx.Err()
			}
			if snapDir := snapshotRootForFile(dstRef.path); snapDir != "" && !unlockedSnaps[snapDir] {
				_, _ = sysexec.Run(ctx, 15*time.Second, "btrfs", "property", "set", "-ts", snapDir, "ro", "false")
				unlockedSnaps[snapDir] = true
			}
			dstFile, derr := os.OpenFile(dstRef.path, os.O_RDWR, 0)
			if derr != nil {
				dstFile, derr = os.Open(dstRef.path)
				if derr != nil {
					continue
				}
			}
			deduped := dedupePair(ctx, srcFile, dstFile, sz)
			savedBytes += deduped
			_ = dstFile.Close()
		}
		_ = srcFile.Close()
	}
	return savedBytes, nil
}

func dedupePair(ctx context.Context, src, dst *os.File, size int64) int64 {
	const chunk int64 = 16 << 20
	var total int64
	for off := int64(0); off < size; off += chunk {
		if ctx.Err() != nil {
			return total
		}
		ln := chunk
		if off+ln > size {
			ln = size - off
		}
		req := fileDedupeRange{
			SrcOffset: uint64(off),
			SrcLength: uint64(ln),
			DestCount: 1,
			Info: fileDedupeRangeInfo{
				DestFD:     int64(dst.Fd()),
				DestOffset: uint64(off),
			},
		}
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, src.Fd(), uintptr(ioctlFileDedupeRange), uintptr(unsafe.Pointer(&req)))
		if errno != 0 || req.Info.Status != 0 {
			return total
		}
		total += int64(req.Info.BytesDedup)
	}
	return total
}

// ListMountedBtrfsVolumes parses /proc/mounts for /mnt/volumes/* Btrfs mounts.
func ListMountedBtrfsVolumes() []BtrfsVolumeInfo {
	raw, err := os.ReadFile("/proc/mounts")
	if err != nil {
		return nil
	}
	var out []BtrfsVolumeInfo
	seen := make(map[string]bool)
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 4 {
			continue
		}
		mp := fields[1]
		fstype := fields[2]
		opts := fields[3]
		if fstype != "btrfs" || !strings.HasPrefix(mp, "/mnt/volumes/") {
			continue
		}
		volID := strings.TrimPrefix(mp, "/mnt/volumes/")
		if strings.Contains(volID, "/") || volID == "" || seen[volID] {
			continue
		}
		seen[volID] = true
		var st syscall.Statfs_t
		if syscall.Statfs(mp, &st) != nil {
			continue
		}
		total := st.Blocks * uint64(st.Bsize)
		free := st.Bavail * uint64(st.Bsize)
		var used uint64
		if total >= free {
			used = total - free
		}
		ro := false
		for _, o := range strings.Split(opts, ",") {
			if o == "ro" {
				ro = true
				break
			}
		}
		out = append(out, BtrfsVolumeInfo{
			VolumeID:   volID,
			Name:       volID,
			MountPath:  mp,
			TotalBytes: total,
			UsedBytes:  used,
			FreeBytes:  free,
			ReadOnly:   ro,
		})
	}
	return out
}

// BtrfsDestinationStats reports capacity and actual on-disk footprint of a backup destination.
type BtrfsDestinationStats struct {
	ResolvedPath      string `json:"resolved_path"`
	TotalBytes        uint64 `json:"total_bytes"`
	UsedBytes         uint64 `json:"used_bytes"`
	FreeBytes         uint64 `json:"free_bytes"`
	OnDiskBackupBytes int64  `json:"on_disk_backup_bytes"`
	IsBtrfs           bool   `json:"is_btrfs"`
}

type cachedBtrfsStats struct {
	stats     BtrfsDestinationStats
	expiresAt time.Time
}

var (
	btrfsStatsCacheMu    sync.Mutex
	btrfsStatsCache      = make(map[string]cachedBtrfsStats)
	btrfsStatsRefreshing = make(map[string]chan struct{})
)

func invalidateBtrfsStatsCache(base string) {
	btrfsStatsCacheMu.Lock()
	if c, ok := btrfsStatsCache[base]; ok {
		c.expiresAt = time.Time{}
		btrfsStatsCache[base] = c
	}
	btrfsStatsCacheMu.Unlock()
}

func queryBtrfsPhysicalUsageBytes(dir string) (int64, bool) {
	if _, err := os.Stat(dir); err != nil {
		return 0, true
	}
	res, err := sysexec.Run(context.Background(), 180*time.Second, "btrfs", "filesystem", "du", "-s", "--raw", dir)
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(res.Stdout, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 3 && fields[0] != "Total" {
			excl, e1 := strconv.ParseInt(fields[1], 10, 64)
			shared, e2 := strconv.ParseInt(fields[2], 10, 64)
			if e1 == nil && e2 == nil {
				return excl + shared, true
			}
		}
	}
	return 0, false
}

func triggerBtrfsStatsRefresh(base string) chan struct{} {
	btrfsStatsCacheMu.Lock()
	if ch, ok := btrfsStatsRefreshing[base]; ok {
		btrfsStatsCacheMu.Unlock()
		return ch
	}
	ch := make(chan struct{})
	btrfsStatsRefreshing[base] = ch
	btrfsStatsCacheMu.Unlock()

	go func() {
		defer func() {
			btrfsStatsCacheMu.Lock()
			delete(btrfsStatsRefreshing, base)
			close(ch)
			btrfsStatsCacheMu.Unlock()
		}()
		phys, ok := queryBtrfsPhysicalUsageBytes(filepath.Join(base, "jobs"))
		if !ok {
			return
		}
		btrfsStatsCacheMu.Lock()
		c := btrfsStatsCache[base]
		c.stats.OnDiskBackupBytes = phys
		c.stats.ResolvedPath = base
		c.stats.IsBtrfs = true
		c.expiresAt = time.Now().Add(60 * time.Second)
		btrfsStatsCache[base] = c
		btrfsStatsCacheMu.Unlock()
	}()
	return ch
}

// InspectBtrfsDestinationStats computes filesystem capacity and on-disk backup footprint for destRoot.
func InspectBtrfsDestinationStats(destRoot string) (BtrfsDestinationStats, error) {
	base, err := resolveBackupBaseDir(destRoot)
	if err != nil {
		return BtrfsDestinationStats{}, err
	}
	_ = os.MkdirAll(base, 0o755)
	var st syscall.Statfs_t
	if err := syscall.Statfs(base, &st); err != nil {
		return BtrfsDestinationStats{}, err
	}
	total := st.Blocks * uint64(st.Bsize)
	free := st.Bavail * uint64(st.Bsize)
	var used uint64
	if total >= free {
		used = total - free
	}
	isBtrfs := isBtrfsPath(base)

	btrfsStatsCacheMu.Lock()
	cached, hasCached := btrfsStatsCache[base]
	fresh := hasCached && time.Now().Before(cached.expiresAt)
	btrfsStatsCacheMu.Unlock()

	if fresh {
		out := cached.stats
		out.TotalBytes = total
		out.UsedBytes = used
		out.FreeBytes = free
		out.IsBtrfs = isBtrfs
		return out, nil
	}

	if hasCached && isBtrfs {
		_ = triggerBtrfsStatsRefresh(base)
		out := cached.stats
		out.TotalBytes = total
		out.UsedBytes = used
		out.FreeBytes = free
		out.IsBtrfs = isBtrfs
		return out, nil
	}

	var onDisk int64
	if isBtrfs {
		ch := triggerBtrfsStatsRefresh(base)
		select {
		case <-ch:
			btrfsStatsCacheMu.Lock()
			if c, ok := btrfsStatsCache[base]; ok && time.Now().Before(c.expiresAt) {
				onDisk = c.stats.OnDiskBackupBytes
				btrfsStatsCacheMu.Unlock()
				return BtrfsDestinationStats{
					ResolvedPath:      base,
					TotalBytes:        total,
					UsedBytes:         used,
					FreeBytes:         free,
					OnDiskBackupBytes: onDisk,
					IsBtrfs:           true,
				}, nil
			}
			btrfsStatsCacheMu.Unlock()
		case <-time.After(1500 * time.Millisecond):
		}
		_ = filepath.Walk(filepath.Join(base, "jobs"), func(_ string, info os.FileInfo, werr error) error {
			if werr == nil && info != nil && info.Mode().IsRegular() {
				onDisk += info.Size()
			}
			return nil
		})
		if used > 0 && onDisk > int64(used) {
			onDisk = int64(used)
		}
	} else {
		_ = filepath.Walk(base, func(_ string, info os.FileInfo, werr error) error {
			if werr == nil && info != nil && info.Mode().IsRegular() {
				onDisk += info.Size()
			}
			return nil
		})
	}
	out := BtrfsDestinationStats{
		ResolvedPath:      base,
		TotalBytes:        total,
		UsedBytes:         used,
		FreeBytes:         free,
		OnDiskBackupBytes: onDisk,
		IsBtrfs:           isBtrfs,
	}
	btrfsStatsCacheMu.Lock()
	btrfsStatsCache[base] = cachedBtrfsStats{
		stats:     out,
		expiresAt: time.Now().Add(15 * time.Second),
	}
	btrfsStatsCacheMu.Unlock()
	return out, nil
}

func resolveRunScope(destRoot, jobID, runID, subprefix string) (string, error) {
	base, err := resolveBackupBaseDir(destRoot)
	if err != nil {
		return "", err
	}
	jSeg, err := validateSafeSegment(jobID)
	if err != nil {
		return "", err
	}
	rSeg, err := validateSafeSegment(runID)
	if err != nil {
		return "", err
	}
	runPath := filepath.Join(base, ".in-progress", jSeg, rSeg)
	if _, err := os.Stat(runPath); err != nil {
		return "", err
	}
	cleanSub := strings.Trim(filepath.ToSlash(filepath.Clean("/"+subprefix)), "/")
	if cleanSub == "" || cleanSub == "." {
		return runPath, nil
	}
	return fsutil.ResolveUnderRoot(runPath, cleanSub)
}

func sameFileMtime(local time.Time, sec, nsec int64) bool {
	if sec == 0 {
		return false
	}
	if local.Unix() != sec {
		return false
	}
	if nsec == 0 || local.Nanosecond() == 0 {
		return true
	}
	diff := int64(local.Nanosecond()) - nsec
	if diff < 0 {
		diff = -diff
	}
	return diff < 1_000_000
}

func matchesExcludePattern(relSlash string, patterns []string) bool {
	if len(patterns) == 0 {
		return false
	}
	base := filepath.Base(relSlash)
	segs := strings.Split(relSlash, "/")
	for _, raw := range patterns {
		pat := strings.TrimSpace(raw)
		if pat == "" {
			continue
		}
		patClean := strings.TrimSuffix(filepath.ToSlash(pat), "/")
		if ok, _ := filepath.Match(patClean, base); ok {
			return true
		}
		if ok, _ := filepath.Match(patClean, relSlash); ok {
			return true
		}
		if relSlash == patClean || strings.HasPrefix(relSlash, patClean+"/") {
			return true
		}
		for _, seg := range segs {
			if ok, _ := filepath.Match(patClean, seg); ok {
				return true
			}
		}
	}
	return false
}

// BaselineBtrfsRun lists existing files and directories inside an .in-progress run scope.
func BaselineBtrfsRun(destRoot, jobID, runID, subprefix string) ([]BtrfsBaselineEntry, int64, error) {
	scopeRoot, err := resolveRunScope(destRoot, jobID, runID, subprefix)
	if err != nil {
		return nil, 0, err
	}
	if _, err := os.Stat(scopeRoot); os.IsNotExist(err) {
		return []BtrfsBaselineEntry{}, 0, nil
	}
	var out []BtrfsBaselineEntry
	var totalBytes int64
	err = filepath.WalkDir(scopeRoot, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		rel, rerr := filepath.Rel(scopeRoot, p)
		if rerr != nil || rel == "." {
			return rerr
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		if info.Mode().IsRegular() {
			totalBytes += info.Size()
		}
		out = append(out, BtrfsBaselineEntry{
			Path:      filepath.ToSlash(rel),
			IsDir:     info.IsDir(),
			Size:      info.Size(),
			MtimeSec:  info.ModTime().Unix(),
			MtimeNsec: int64(info.ModTime().Nanosecond()),
		})
		return nil
	})
	return out, totalBytes, err
}

// PruneMissingInRun removes files and directories in scopeRoot not listed in keepPaths.
func PruneMissingInRun(destRoot, jobID, runID, subprefix string, keepPaths []string) (int, error) {
	scopeRoot, err := resolveRunScope(destRoot, jobID, runID, subprefix)
	if err != nil {
		return 0, err
	}
	if _, err := os.Stat(scopeRoot); os.IsNotExist(err) {
		return 0, nil
	}
	keepSet := make(map[string]bool, len(keepPaths)*2)
	for _, raw := range keepPaths {
		rel := strings.Trim(filepath.ToSlash(filepath.Clean("/"+raw)), "/")
		if rel == "" || rel == "." {
			continue
		}
		keepSet[rel] = true
		for dir := filepath.Dir(rel); dir != "." && dir != "/" && dir != ""; dir = filepath.Dir(dir) {
			keepSet[filepath.ToSlash(dir)] = true
		}
	}
	var existing []string
	_ = filepath.WalkDir(scopeRoot, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		rel, rerr := filepath.Rel(scopeRoot, p)
		if rerr != nil || rel == "." {
			return nil
		}
		existing = append(existing, filepath.ToSlash(rel))
		return nil
	})
	sort.Slice(existing, func(i, j int) bool { return len(existing[i]) > len(existing[j]) })
	removed := 0
	for _, rel := range existing {
		if keepSet[rel] {
			continue
		}
		if full, rerr := fsutil.ResolveUnderRoot(scopeRoot, rel); rerr == nil {
			if os.RemoveAll(full) == nil {
				removed++
			}
		}
	}
	return removed, nil
}

func adaptiveDeltaChunkSize(fileSize int64) int64 {
	switch {
	case fileSize > 64<<30:
		return 8 << 20
	case fileSize >= 8<<30:
		return 4 << 20
	default:
		return defaultDeltaChunkSize
	}
}

func hashFileChunksBase64(path string, chunkSize int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	fileSize := st.Size()
	if fileSize <= 0 || chunkSize <= 0 {
		return "", nil
	}
	numChunks := int((fileSize + chunkSize - 1) / chunkSize)
	rawHashes := make([]byte, numChunks*32)
	if numChunks <= 2 {
		buf := make([]byte, chunkSize)
		for i := 0; i < numChunks; i++ {
			off := int64(i) * chunkSize
			want := int(min(chunkSize, fileSize-off))
			nr, rerr := io.ReadFull(io.NewSectionReader(f, off, int64(want)), buf[:want])
			if nr > 0 {
				sum := sha256.Sum256(buf[:nr])
				copy(rawHashes[i*32:(i+1)*32], sum[:])
			}
			if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
				return "", rerr
			}
		}
		return base64.StdEncoding.EncodeToString(rawHashes), nil
	}

	workers := runtime.NumCPU()
	if workers > 8 {
		workers = 8
	}
	if workers < 1 {
		workers = 1
	}
	if numChunks < workers {
		workers = numChunks
	}

	jobs := make(chan int, workers*2)
	var wg sync.WaitGroup
	var errOnce sync.Once
	var firstErr error

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := make([]byte, chunkSize)
			for idx := range jobs {
				off := int64(idx) * chunkSize
				want := int(min(chunkSize, fileSize-off))
				nr, rerr := f.ReadAt(buf[:want], off)
				if nr > 0 {
					sum := sha256.Sum256(buf[:nr])
					copy(rawHashes[idx*32:(idx+1)*32], sum[:])
				}
				if rerr != nil && !errors.Is(rerr, io.EOF) {
					errOnce.Do(func() { firstErr = rerr })
					return
				}
			}
		}()
	}
	for i := 0; i < numChunks; i++ {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	if firstErr != nil {
		return "", firstErr
	}
	return base64.StdEncoding.EncodeToString(rawHashes), nil
}

func migrateSingleVMRootToSubprefix(runRoot, subprefix, scopeRoot string) {
	if subprefix == "" || !strings.HasPrefix(subprefix, "vmm-") {
		return
	}
	if _, err := os.Stat(scopeRoot); err == nil {
		return
	}
	vmJSONPath := filepath.Join(runRoot, "vm.json")
	raw, err := os.ReadFile(vmJSONPath)
	if err != nil {
		return
	}
	var cfg struct {
		UUID string `json:"uuid"`
	}
	if json.Unmarshal(raw, &cfg) != nil || strings.TrimSpace(cfg.UUID) == "" {
		return
	}
	if !strings.EqualFold(cfg.UUID, strings.TrimPrefix(subprefix, "vmm-")) {
		return
	}
	if err := os.MkdirAll(scopeRoot, 0o755); err != nil {
		return
	}
	for _, name := range []string{"vm.json", "disks", "snapshots", "tpm"} {
		src := filepath.Join(runRoot, name)
		if _, serr := os.Lstat(src); serr == nil {
			_ = os.Rename(src, filepath.Join(scopeRoot, name))
		}
	}
}

// PlanBtrfsDelta compares source metadata entries against the .in-progress CoW snapshot
// and returns which files can be skipped, which need full transfer, and which need chunk delta.
func PlanBtrfsDelta(ctx context.Context, req BtrfsDeltaPlanRequest) (BtrfsDeltaPlanResponse, error) {
	scopeRoot, err := resolveRunScope(req.DestRoot, req.JobID, req.RunID, req.Subprefix)
	if err != nil {
		return BtrfsDeltaPlanResponse{}, err
	}
	if req.Subprefix != "" {
		if runRoot, rerr := resolveRunScope(req.DestRoot, req.JobID, req.RunID, ""); rerr == nil {
			migrateSingleVMRootToSubprefix(runRoot, req.Subprefix, scopeRoot)
		}
	}
	if err := os.MkdirAll(scopeRoot, 0o755); err != nil {
		return BtrfsDeltaPlanResponse{}, err
	}

	resp := BtrfsDeltaPlanResponse{
		NeedFullFiles:  []string{},
		NeedDeltaFiles: []DeltaFileRequest{},
	}
	keepPaths := make([]string, 0, len(req.Entries))

	for _, ent := range req.Entries {
		if ctx.Err() != nil {
			return resp, ctx.Err()
		}
		rel := strings.Trim(filepath.ToSlash(filepath.Clean("/"+ent.Path)), "/")
		if rel == "" || rel == "." {
			continue
		}
		if matchesExcludePattern(rel, req.ExcludePatterns) {
			continue
		}
		keepPaths = append(keepPaths, rel)
		dstPath, perr := fsutil.ResolveUnderRoot(scopeRoot, rel)
		if perr != nil {
			return resp, perr
		}

		switch ent.Type {
		case "dir":
			_ = os.MkdirAll(dstPath, os.FileMode(ent.Mode)&0o777|0o755)
		case "symlink":
			if cur, lerr := os.Readlink(dstPath); lerr == nil && cur == ent.Linkname {
				continue
			}
			_ = os.MkdirAll(filepath.Dir(dstPath), 0o755)
			_ = os.Remove(dstPath)
			_ = os.Symlink(ent.Linkname, dstPath)
		case "reg":
			resp.LogicalBytes += ent.Size
			st, lerr := os.Lstat(dstPath)
			if lerr == nil && st.Mode().IsRegular() && st.Size() == ent.Size && sameFileMtime(st.ModTime(), ent.MtimeSec, ent.MtimeNsec) {
				resp.UnchangedBytes += ent.Size
				resp.UnchangedFiles++
				continue
			}
			chunkSize := adaptiveDeltaChunkSize(max(ent.Size, func() int64 {
				if st != nil {
					return st.Size()
				}
				return 0
			}()))
			if lerr == nil && st.Mode().IsRegular() && st.Size() >= chunkSize && ent.Size >= chunkSize {
				if hb64, herr := hashFileChunksBase64(dstPath, chunkSize); herr == nil {
					resp.NeedDeltaFiles = append(resp.NeedDeltaFiles, DeltaFileRequest{
						Path:      rel,
						Size:      st.Size(),
						ChunkSize: chunkSize,
						HashesB64: hb64,
					})
					continue
				}
			}
			resp.NeedFullFiles = append(resp.NeedFullFiles, rel)
		}
	}

	if req.DeleteMissing {
		if removed, rerr := PruneMissingInRun(req.DestRoot, req.JobID, req.RunID, req.Subprefix, keepPaths); rerr == nil {
			resp.DeletedEntries = removed
		}
	}
	return resp, nil
}

// ApplyDeltaToRun reads a PUQDELTA1 stream and patches files in-place inside the .in-progress CoW snapshot.
func ApplyDeltaToRun(destRoot, jobID, runID, subprefix string, r io.Reader) (int64, error) {
	scopeRoot, err := resolveRunScope(destRoot, jobID, runID, subprefix)
	if err != nil {
		return 0, err
	}
	if err := os.MkdirAll(scopeRoot, 0o755); err != nil {
		return 0, err
	}

	br := bufio.NewReaderSize(r, 256*1024)
	var src io.Reader = br
	if magic, perr := br.Peek(2); perr == nil && len(magic) == 2 && magic[0] == 0x1f && magic[1] == 0x8b {
		gz, gerr := gzip.NewReader(br)
		if gerr != nil {
			return 0, gerr
		}
		defer func() { _ = gz.Close() }()
		src = bufio.NewReaderSize(gz, 256*1024)
	}

	hdrMagic := make([]byte, len(deltaMagicHeader))
	if _, err := io.ReadFull(src, hdrMagic); err != nil {
		return 0, fmt.Errorf("read delta header: %w", err)
	}
	if string(hdrMagic) != deltaMagicHeader {
		return 0, fmt.Errorf("invalid delta stream magic")
	}

	var (
		totalWritten int64
		curFile      *os.File
		curPath      string
		curOrigSize  int64
		curExisted   bool
		zeroBuf      = make([]byte, 64*1024)
	)
	closeCur := func() {
		if curFile != nil {
			_ = curFile.Close()
			curFile = nil
		}
	}
	defer closeCur()

	for {
		var hlenBuf [4]byte
		if _, err := io.ReadFull(src, hlenBuf[:]); err != nil {
			return totalWritten, fmt.Errorf("read delta frame len: %w", err)
		}
		hlen := binary.BigEndian.Uint32(hlenBuf[:])
		if hlen == 0 || hlen > 4*1024*1024 {
			return totalWritten, fmt.Errorf("invalid delta frame header len %d", hlen)
		}
		hraw := make([]byte, hlen)
		if _, err := io.ReadFull(src, hraw); err != nil {
			return totalWritten, fmt.Errorf("read delta frame header: %w", err)
		}
		var frame deltaFrameHeader
		if err := json.Unmarshal(hraw, &frame); err != nil {
			return totalWritten, fmt.Errorf("parse delta frame header: %w", err)
		}
		var plenBuf [8]byte
		if _, err := io.ReadFull(src, plenBuf[:]); err != nil {
			return totalWritten, fmt.Errorf("read delta payload len: %w", err)
		}
		plen := binary.BigEndian.Uint64(plenBuf[:])

		switch frame.Op {
		case "eof":
			closeCur()
			return totalWritten, nil

		case "file_full":
			closeCur()
			target, perr := fsutil.ResolveUnderRoot(scopeRoot, frame.Path)
			if perr != nil {
				return totalWritten, perr
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return totalWritten, err
			}
			n, werr := writeTarRegCoW(target, os.FileMode(frame.Mode)&0o777|0o644, io.LimitReader(src, int64(plen)))
			totalWritten += n
			if werr != nil {
				return totalWritten, werr
			}
			if frame.MtimeSec > 0 {
				mt := time.Unix(frame.MtimeSec, frame.MtimeNsec)
				_ = os.Chtimes(target, mt, mt)
			}

		case "file_begin":
			closeCur()
			target, perr := fsutil.ResolveUnderRoot(scopeRoot, frame.Path)
			if perr != nil {
				return totalWritten, perr
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return totalWritten, err
			}
			st, lerr := os.Lstat(target)
			curExisted = lerr == nil && st.Mode().IsRegular()
			if curExisted {
				curOrigSize = st.Size()
			} else {
				curOrigSize = 0
			}
			f, oerr := os.OpenFile(target, os.O_CREATE|os.O_RDWR, os.FileMode(frame.Mode)&0o777|0o644)
			if oerr != nil {
				return totalWritten, oerr
			}
			curFile = f
			curPath = target

		case "chunk_data":
			if curFile == nil {
				return totalWritten, errors.New("chunk_data without open file")
			}
			if plen > 0 {
				buf := make([]byte, plen)
				if _, err := io.ReadFull(src, buf); err != nil {
					return totalWritten, err
				}
				if _, err := curFile.WriteAt(buf, frame.Offset); err != nil {
					return totalWritten, err
				}
				totalWritten += int64(plen)
			}

		case "chunk_zero":
			if curFile == nil {
				return totalWritten, errors.New("chunk_zero without open file")
			}
			if curExisted && frame.Offset < curOrigSize {
				if err := punchZeroOrWrite(curFile, frame.Offset, frame.Length, zeroBuf, true); err != nil {
					return totalWritten, err
				}
			}

		case "file_end":
			if curFile != nil {
				if st, serr := curFile.Stat(); serr == nil && st.Size() != frame.Size {
					if terr := curFile.Truncate(frame.Size); terr != nil {
						return totalWritten, terr
					}
				}
				_ = curFile.Close()
				curFile = nil
			}
			if curPath != "" && frame.MtimeSec > 0 {
				mt := time.Unix(frame.MtimeSec, frame.MtimeNsec)
				_ = os.Chtimes(curPath, mt, mt)
			}
			curPath = ""

		default:
			if plen > 0 {
				if _, err := io.CopyN(io.Discard, src, int64(plen)); err != nil {
					return totalWritten, err
				}
			}
		}
	}
}

// InspectBtrfsInventory scans destRoot/jobs/*/versions/* and destRoot/.in-progress/*/*
// so the Backup Center consistency verifier and garbage collector can reconcile DB vs disk.
func InspectBtrfsInventory(destRoot string) (BtrfsInventory, error) {
	base, err := resolveBackupBaseDir(destRoot)
	if err != nil {
		return BtrfsInventory{}, err
	}
	inv := BtrfsInventory{
		DestRoot:   base,
		Jobs:       map[string][]string{},
		InProgress: []BtrfsInProgressItem{},
	}
	jobsDir := filepath.Join(base, "jobs")
	if jobEntries, rerr := os.ReadDir(jobsDir); rerr == nil {
		for _, jEnt := range jobEntries {
			if !jEnt.IsDir() {
				continue
			}
			jID := jEnt.Name()
			versDir := filepath.Join(jobsDir, jID, "versions")
			var versions []string
			if vEntries, verr := os.ReadDir(versDir); verr == nil {
				for _, vEnt := range vEntries {
					if vEnt.IsDir() {
						versions = append(versions, vEnt.Name())
					}
				}
			}
			sort.Strings(versions)
			inv.Jobs[jID] = versions
		}
	}
	inProgDir := filepath.Join(base, ".in-progress")
	now := time.Now()
	if ipJobs, rerr := os.ReadDir(inProgDir); rerr == nil {
		for _, jEnt := range ipJobs {
			if !jEnt.IsDir() {
				continue
			}
			jID := jEnt.Name()
			runsDir := filepath.Join(inProgDir, jID)
			if runEntries, rerr2 := os.ReadDir(runsDir); rerr2 == nil {
				for _, rEnt := range runEntries {
					if !rEnt.IsDir() {
						continue
					}
					info, ierr := rEnt.Info()
					var modTime string
					var ageSec int64
					if ierr == nil {
						modTime = info.ModTime().UTC().Format(time.RFC3339)
						ageSec = int64(now.Sub(info.ModTime()).Seconds())
						if ageSec < 0 {
							ageSec = 0
						}
					}
					inv.InProgress = append(inv.InProgress, BtrfsInProgressItem{
						JobID:   jID,
						RunID:   rEnt.Name(),
						ModTime: modTime,
						AgeSec:  ageSec,
					})
				}
			}
		}
	}
	return inv, nil
}

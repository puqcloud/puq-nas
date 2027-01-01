// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/puqcloud/puq-nas/internal/jobs"
)

const (
	TaskKindCopy     = "copy"
	TaskKindMove     = "move"
	TaskKindCompress = "compress"
	TaskKindExtract  = "extract"
	TaskKindDelete   = "delete"

	TaskStatusQueued    = "queued"
	TaskStatusRunning   = "running"
	TaskStatusCompleted = "completed"
	TaskStatusFailed    = "failed"
	TaskStatusCancelled = "cancelled"

	fileCopyBufferBytes  = 256 * 1024
	maxRetainedFileTasks = 50
)

// FileTask tracks one background File Manager job (copy, move, compress, extract, delete) with live speed/ETA.
type FileTask struct {
	ID             string   `json:"id"`
	Kind           string   `json:"kind"` // copy | move | compress | extract | delete
	Username       string   `json:"username"`
	Title          string   `json:"title"`
	Sources        []string `json:"sources"`
	Destination    string   `json:"destination,omitempty"`
	ArchiveFormat  string   `json:"archive_format,omitempty"` // zip | tar.gz
	ArchiveName    string   `json:"archive_name,omitempty"`
	ConflictPolicy string   `json:"conflict_policy,omitempty"` // overwrite | skip | keep_both
	Status         string   `json:"status"`                    // queued | running | completed | failed | cancelled
	Percent        float64  `json:"percent"`
	BytesDone      uint64   `json:"bytes_done"`
	BytesTotal     uint64   `json:"bytes_total"`
	FilesDone      int64    `json:"files_done"`
	FilesTotal     int64    `json:"files_total"`
	SpeedBytesSec  float64  `json:"speed_bytes_sec"`
	ETASeconds     int64    `json:"eta_seconds"`
	CurrentItem    string   `json:"current_item,omitempty"`
	Error          string   `json:"error,omitempty"`
	StartedAt      string   `json:"started_at"`
	FinishedAt     string   `json:"finished_at,omitempty"`
	CanCancel      bool     `json:"can_cancel"`
}

// StartFileTaskRequest defines parameters to enqueue a background file operation.
type StartFileTaskRequest struct {
	Kind           string   `json:"kind"` // copy | move | compress | extract | delete
	Sources        []string `json:"sources"`
	Destination    string   `json:"destination,omitempty"`
	ArchiveFormat  string   `json:"archive_format,omitempty"` // zip | tar.gz
	ArchiveName    string   `json:"archive_name,omitempty"`
	ConflictPolicy string   `json:"conflict_policy,omitempty"` // overwrite | skip | keep_both
	Permanent      bool     `json:"permanent,omitempty"`
}

// ListFileTasks returns background file tasks belonging to username (or all tasks for admins), newest first.
func (m *Manager) ListFileTasks(username string, includeAll bool) []FileTask {
	m.ftMu.Lock()
	defer m.ftMu.Unlock()
	out := make([]FileTask, 0, len(m.fileTasks))
	for _, t := range m.fileTasks {
		if !includeAll && t.Username != username {
			continue
		}
		out = append(out, cloneFileTask(*t))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].StartedAt > out[j].StartedAt
	})
	return out
}

// CancelFileTask cancels an active background file task.
func (m *Manager) CancelFileTask(username, id string, isAdmin bool) error {
	m.ftMu.Lock()
	task, ok := m.fileTasks[id]
	if !ok {
		m.ftMu.Unlock()
		return fmt.Errorf("file task %q not found", id)
	}
	if !isAdmin && task.Username != username {
		m.ftMu.Unlock()
		return ErrPermissionDenied
	}
	cancel := m.fileTaskCancels[id]
	m.ftMu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

// RemoveFileTask removes a finished/cancelled task entry from the monitor queue.
func (m *Manager) RemoveFileTask(username, id string, isAdmin bool) error {
	m.ftMu.Lock()
	defer m.ftMu.Unlock()
	task, ok := m.fileTasks[id]
	if !ok {
		return fmt.Errorf("file task %q not found", id)
	}
	if !isAdmin && task.Username != username {
		return ErrPermissionDenied
	}
	if task.Status == TaskStatusRunning || task.Status == TaskStatusQueued {
		return errors.New("cannot remove a running task; cancel it first")
	}
	delete(m.fileTasks, id)
	return nil
}

// ClearCompletedFileTasks removes all non-running tasks for username (or all if isAdmin).
func (m *Manager) ClearCompletedFileTasks(username string, isAdmin bool) int {
	m.ftMu.Lock()
	defer m.ftMu.Unlock()
	removed := 0
	for id, task := range m.fileTasks {
		if !isAdmin && task.Username != username {
			continue
		}
		if task.Status == TaskStatusCompleted || task.Status == TaskStatusFailed || task.Status == TaskStatusCancelled {
			delete(m.fileTasks, id)
			removed++
		}
	}
	return removed
}

// StartFileTask validates permissions, source/destination guards, and quotas, then launches the job asynchronously.
func (m *Manager) StartFileTask(username string, req StartFileTaskRequest) (FileTask, error) {
	if len(req.Sources) == 0 {
		return FileTask{}, errors.New("at least one source path is required")
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	conflict := strings.ToLower(strings.TrimSpace(req.ConflictPolicy))
	if conflict == "" {
		conflict = ConflictOverwrite
	}
	if conflict != ConflictOverwrite && conflict != ConflictSkip && conflict != ConflictKeepBoth {
		return FileTask{}, fmt.Errorf("invalid conflict policy %q", req.ConflictPolicy)
	}

	type srcItem struct {
		root     FileRoot
		realPath string
		vPath    string
	}
	sources := make([]srcItem, 0, len(req.Sources))
	var totalBytes uint64
	var totalFiles int64
	for _, s := range req.Sources {
		requireSrcWrite := kind == TaskKindMove || kind == TaskKindDelete
		r, rp, vp, err := m.resolveVirtualPath(username, s, requireSrcWrite)
		if err != nil {
			return FileTask{}, err
		}
		if (kind == TaskKindMove || kind == TaskKindDelete) && vp == r.VirtualPath {
			return FileTask{}, errors.New("cannot move or delete a top-level root folder from File Manager")
		}
		if (kind == TaskKindMove || kind == TaskKindDelete) && r.Kind == RootKindVolumeRoot &&
			filepath.Dir(filepath.Clean(rp)) == filepath.Clean(r.RealPath) && filepath.Base(rp) == "@puq-system" {
			return FileTask{}, errors.New("cannot move or delete active @puq-system root subvolume")
		}
		if _, statErr := os.Lstat(rp); statErr != nil {
			return FileTask{}, statErr
		}
		sources = append(sources, srcItem{root: r, realPath: rp, vPath: vp})
		sz, fc := measurePathUsage(rp)
		totalBytes += sz
		totalFiles += fc
	}

	var destRoot FileRoot
	var destReal, destV string
	switch kind {
	case TaskKindCopy, TaskKindMove:
		if strings.TrimSpace(req.Destination) == "" {
			return FileTask{}, errors.New("destination is required")
		}
		var err error
		destRoot, destReal, destV, err = m.resolveVirtualPath(username, req.Destination, true)
		if err != nil {
			return FileTask{}, err
		}
		for _, s := range sources {
			srcAbs := filepath.Clean(s.realPath)
			destAbs := filepath.Clean(destReal)
			if filepath.Dir(srcAbs) == destAbs || srcAbs == destAbs || strings.HasPrefix(destAbs, srcAbs+string(filepath.Separator)) {
				return FileTask{}, ErrSameSourceDest
			}
		}
		if kind == TaskKindCopy {
			if err := m.checkHybridUserQuota(username, destRoot, totalBytes); err != nil {
				return FileTask{}, err
			}
		}
	case TaskKindCompress:
		destTarget := strings.TrimSpace(req.Destination)
		if destTarget == "" {
			destTarget = filepath.ToSlash(filepath.Dir(sources[0].vPath))
		}
		var err error
		destRoot, destReal, destV, err = m.resolveVirtualPath(username, destTarget, true)
		if err != nil {
			return FileTask{}, err
		}
		fmtLow := strings.ToLower(strings.TrimSpace(req.ArchiveFormat))
		if fmtLow == "" {
			fmtLow = "zip"
		}
		if fmtLow != "zip" && fmtLow != "tar.gz" {
			return FileTask{}, fmt.Errorf("unsupported archive format %q", req.ArchiveFormat)
		}
		req.ArchiveFormat = fmtLow
		archName := strings.TrimSpace(req.ArchiveName)
		if archName == "" {
			stem := filepath.Base(sources[0].realPath)
			if len(sources) > 1 {
				stem = "Archive"
			}
			ext := ".zip"
			if fmtLow == "tar.gz" {
				ext = ".tar.gz"
			}
			archName = stem + ext
		}
		if err := validateEntryName(archName); err != nil {
			return FileTask{}, err
		}
		req.ArchiveName = archName
		if err := m.checkHybridUserQuota(username, destRoot, totalBytes); err != nil {
			return FileTask{}, err
		}
	case TaskKindExtract:
		if len(sources) != 1 {
			return FileTask{}, errors.New("extract expects exactly one archive source")
		}
		destTarget := strings.TrimSpace(req.Destination)
		if destTarget == "" {
			destTarget = filepath.ToSlash(filepath.Dir(sources[0].vPath))
		}
		var err error
		destRoot, destReal, destV, err = m.resolveVirtualPath(username, destTarget, true)
		if err != nil {
			return FileTask{}, err
		}
	case TaskKindDelete:
		// Delete sources to #recycle (if enabled) or remove permanently.
	default:
		return FileTask{}, fmt.Errorf("unsupported file task kind %q", req.Kind)
	}

	id := newFileTaskID()
	title := buildTaskTitle(kind, req.Sources, req.ArchiveName)
	task := &FileTask{
		ID:             id,
		Kind:           kind,
		Username:       username,
		Title:          title,
		Sources:        append([]string(nil), req.Sources...),
		Destination:    destV,
		ArchiveFormat:  req.ArchiveFormat,
		ArchiveName:    req.ArchiveName,
		ConflictPolicy: conflict,
		Status:         TaskStatusRunning,
		BytesTotal:     totalBytes,
		FilesTotal:     totalFiles,
		StartedAt:      time.Now().UTC().Format(time.RFC3339),
		CanCancel:      true,
	}

	ctx, cancel := context.WithCancel(context.Background())
	m.ftMu.Lock()
	if m.fileTasks == nil {
		m.fileTasks = make(map[string]*FileTask)
	}
	if m.fileTaskCancels == nil {
		m.fileTaskCancels = make(map[string]context.CancelFunc)
	}
	m.trimOldTasksLocked()
	m.fileTasks[id] = task
	m.fileTaskCancels[id] = cancel
	snapshot := cloneFileTask(*task)
	m.ftMu.Unlock()

	realSources := make([]string, len(sources))
	rootBySrc := make([]FileRoot, len(sources))
	for i, s := range sources {
		realSources[i] = s.realPath
		rootBySrc[i] = s.root
	}

	go m.executeFileTask(ctx, id, kind, username, realSources, rootBySrc, destRoot, destReal, req.ArchiveFormat, req.ArchiveName, conflict, req.Permanent)
	return snapshot, nil
}

func (m *Manager) executeFileTask(
	ctx context.Context,
	id, kind, username string,
	realSources []string,
	srcRoots []FileRoot,
	destRoot FileRoot,
	destReal, archiveFmt, archiveName, conflict string,
	permanent bool,
) {
	defer func() {
		m.ftMu.Lock()
		delete(m.fileTaskCancels, id)
		m.ftMu.Unlock()
	}()

	started := time.Now()
	lastEmit := time.Time{}

	updateProgress := func(bytesDone uint64, filesDone int64, currentItem string, force bool) {
		now := time.Now()
		m.ftMu.Lock()
		t, ok := m.fileTasks[id]
		if !ok {
			m.ftMu.Unlock()
			return
		}
		t.BytesDone = bytesDone
		t.FilesDone = filesDone
		if currentItem != "" {
			t.CurrentItem = currentItem
		}
		if t.BytesTotal > 0 {
			pct := float64(bytesDone) * 100.0 / float64(t.BytesTotal)
			if pct > 99.9 {
				pct = 99.9
			}
			t.Percent = pct
		} else if t.FilesTotal > 0 {
			pct := float64(filesDone) * 100.0 / float64(t.FilesTotal)
			if pct > 99.9 {
				pct = 99.9
			}
			t.Percent = pct
		}
		elapsed := now.Sub(started).Seconds()
		if elapsed > 0.2 && bytesDone > 0 {
			t.SpeedBytesSec = float64(bytesDone) / elapsed
			if t.BytesTotal > bytesDone && t.SpeedBytesSec > 0 {
				t.ETASeconds = int64(float64(t.BytesTotal-bytesDone) / t.SpeedBytesSec)
			} else {
				t.ETASeconds = 0
			}
		}
		hook := m.onChange
		snap := cloneFileTask(*t)
		m.ftMu.Unlock()
		if force || now.Sub(lastEmit) >= 350*time.Millisecond {
			lastEmit = now
			if hook != nil {
				hook("job_progress", "info", "", id)
			}
			mirrorFileTaskToJobs(snap)
		}
	}

	var bytesDone uint64
	var filesDone int64
	var runErr error

	switch kind {
	case TaskKindCopy:
		for _, src := range realSources {
			runErr = m.copyPathRecursive(ctx, src, destReal, conflict, &bytesDone, &filesDone, updateProgress)
			if runErr != nil {
				break
			}
		}
	case TaskKindMove:
		for _, src := range realSources {
			runErr = m.movePath(ctx, src, destReal, conflict, &bytesDone, &filesDone, updateProgress)
			if runErr != nil {
				break
			}
		}
	case TaskKindCompress:
		outArchive := filepath.Join(destReal, archiveName)
		if err := checkSafeTargetPath(destRoot.RealPath, outArchive); err != nil {
			runErr = err
		} else {
			outArchive = resolveDestinationCollision(outArchive, conflict)
			if outArchive == "" {
				runErr = nil
			} else {
				tmpArchive := outArchive + ".puqtmp.part"
				_ = os.Remove(tmpArchive)
				if archiveFmt == "tar.gz" {
					runErr = m.compressTarGz(ctx, realSources, tmpArchive, &bytesDone, &filesDone, updateProgress)
				} else {
					runErr = m.compressZip(ctx, realSources, tmpArchive, &bytesDone, &filesDone, updateProgress)
				}
				if runErr == nil {
					runErr = os.Rename(tmpArchive, outArchive)
				}
				if runErr != nil {
					_ = os.Remove(tmpArchive)
				}
			}
		}
	case TaskKindExtract:
		runErr = m.extractArchive(ctx, realSources[0], destRoot.RealPath, destReal, conflict, &bytesDone, &filesDone, updateProgress)
	case TaskKindDelete:
		for idx, src := range realSources {
			runErr = m.deletePath(ctx, src, srcRoots[idx], permanent, &filesDone, updateProgress)
			if runErr != nil {
				break
			}
		}
	}

	for _, r := range srcRoots {
		m.invalidateUsageCache(r.RealPath)
	}
	if destRoot.RealPath != "" {
		m.invalidateUsageCache(destRoot.RealPath)
	}

	m.ftMu.Lock()
	t, ok := m.fileTasks[id]
	if ok {
		t.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		t.CanCancel = false
		t.ETASeconds = 0
		if errors.Is(runErr, context.Canceled) {
			t.Status = TaskStatusCancelled
			t.Error = "Cancelled by user"
		} else if runErr != nil {
			t.Status = TaskStatusFailed
			t.Error = runErr.Error()
		} else {
			t.Status = TaskStatusCompleted
			t.Percent = 100
			t.BytesDone = t.BytesTotal
			if t.FilesTotal > t.FilesDone {
				t.FilesDone = t.FilesTotal
			}
			t.CurrentItem = "Completed"
		}
	}
	var finalSnap FileTask
	if ok {
		finalSnap = cloneFileTask(*t)
	}
	hook := m.onChange
	m.ftMu.Unlock()

	if finalSnap.ID != "" {
		mirrorFileTaskToJobs(finalSnap)
	}
	if hook != nil {
		hook("file_tasks_changed", "info", "", id)
	}
	_ = username
}

func mirrorFileTaskToJobs(t FileTask) {
	status := jobs.StatusRunning
	switch t.Status {
	case TaskStatusQueued:
		status = jobs.StatusQueued
	case TaskStatusCompleted:
		status = jobs.StatusCompleted
	case TaskStatusFailed:
		status = jobs.StatusFailed
	case TaskStatusCancelled:
		status = jobs.StatusCancelled
	}
	target := t.Destination
	if target == "" && len(t.Sources) > 0 {
		target = t.Sources[0]
	}
	jobs.MirrorJob(jobs.Job{
		ID:          t.ID,
		Zone:        jobs.ZoneFiles,
		Title:       t.Title,
		Phase:       t.CurrentItem,
		Owner:       t.Username,
		Type:        "file_" + t.Kind,
		Service:     "files",
		Target:      target,
		Status:      status,
		Progress:    int(t.Percent),
		SpeedBps:    int64(t.SpeedBytesSec),
		EtaSec:      t.ETASeconds,
		Cancellable: t.CanCancel,
		Error:       t.Error,
		CreatedAt:   t.StartedAt,
		StartedAt:   t.StartedAt,
		FinishedAt:  t.FinishedAt,
	})
}

func (m *Manager) copyPathRecursive(
	ctx context.Context,
	srcPath, destDir, conflict string,
	bytesDone *uint64,
	filesDone *int64,
	progress func(uint64, int64, string, bool),
) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	srcInfo, err := os.Lstat(srcPath)
	if err != nil {
		return err
	}
	dstPath := resolveDestinationCollision(filepath.Join(destDir, filepath.Base(srcPath)), conflict)
	if dstPath == "" {
		return nil
	}

	if srcInfo.IsDir() {
		if err := os.MkdirAll(dstPath, srcInfo.Mode().Perm()|0o700); err != nil {
			return err
		}
		entries, rErr := os.ReadDir(srcPath)
		if rErr != nil {
			return rErr
		}
		for _, de := range entries {
			if err := m.copyPathRecursive(ctx, filepath.Join(srcPath, de.Name()), dstPath, conflict, bytesDone, filesDone, progress); err != nil {
				return err
			}
		}
		return nil
	}

	if srcInfo.Mode()&os.ModeSymlink != 0 {
		linkTarget, lErr := os.Readlink(srcPath)
		if lErr != nil {
			return lErr
		}
		_ = os.Remove(dstPath)
		return os.Symlink(linkTarget, dstPath)
	}

	return copySingleFileBuffered(ctx, srcPath, dstPath, srcInfo.Mode().Perm(), bytesDone, filesDone, progress)
}

func (m *Manager) movePath(
	ctx context.Context,
	srcPath, destDir, conflict string,
	bytesDone *uint64,
	filesDone *int64,
	progress func(uint64, int64, string, bool),
) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	base := filepath.Base(srcPath)
	rawDst := filepath.Join(destDir, base)
	dstInfo, statErr := os.Lstat(rawDst)

	if statErr == nil {
		if conflict == ConflictSkip {
			return nil
		}
		if conflict == ConflictKeepBoth {
			rawDst = uniqueCopyPath(rawDst)
		} else if !dstInfo.IsDir() {
			_ = os.Remove(rawDst)
		} else {
			// Merging into an existing destination folder requires recursive move.
			if err := m.copyPathRecursive(ctx, srcPath, destDir, conflict, bytesDone, filesDone, progress); err != nil {
				return err
			}
			return removePathOrBtrfsSubvolumes(srcPath)
		}
	}

	if err := os.Rename(srcPath, rawDst); err == nil {
		sz, fc := measurePathUsage(rawDst)
		*bytesDone += sz
		*filesDone += fc
		progress(*bytesDone, *filesDone, rawDst, true)
		return nil
	}

	// Cross-filesystem move fallback: copy then remove source.
	srcInfo, err := os.Lstat(srcPath)
	if err != nil {
		return err
	}
	if srcInfo.IsDir() {
		if err := os.MkdirAll(rawDst, srcInfo.Mode().Perm()|0o700); err != nil {
			return err
		}
		entries, _ := os.ReadDir(srcPath)
		for _, de := range entries {
			if err := m.movePath(ctx, filepath.Join(srcPath, de.Name()), rawDst, conflict, bytesDone, filesDone, progress); err != nil {
				return err
			}
		}
		return os.Remove(srcPath)
	}
	if err := copySingleFileBuffered(ctx, srcPath, rawDst, srcInfo.Mode().Perm(), bytesDone, filesDone, progress); err != nil {
		return err
	}
	return os.Remove(srcPath)
}

func (m *Manager) compressZip(
	ctx context.Context,
	sources []string,
	outArchive string,
	bytesDone *uint64,
	filesDone *int64,
	progress func(uint64, int64, string, bool),
) error {
	tmpOut := outArchive + ".puqtmp"
	f, err := os.OpenFile(tmpOut, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o664)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(f)
	buf := make([]byte, fileCopyBufferBytes)

	cleanup := func(e error) error {
		_ = zw.Close()
		_ = f.Close()
		_ = os.Remove(tmpOut)
		return e
	}

	for _, src := range sources {
		baseParent := filepath.Dir(src)
		wErr := filepath.WalkDir(src, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			rel, relErr := filepath.Rel(baseParent, p)
			if relErr != nil {
				return relErr
			}
			zipRel := filepath.ToSlash(rel)
			if d.IsDir() {
				if !strings.HasSuffix(zipRel, "/") {
					zipRel += "/"
				}
				_, err := zw.Create(zipRel)
				return err
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			fi, iErr := d.Info()
			if iErr != nil {
				return iErr
			}
			hdr, hErr := zip.FileInfoHeader(fi)
			if hErr != nil {
				return hErr
			}
			hdr.Name = zipRel
			hdr.Method = zip.Deflate
			wr, cErr := zw.CreateHeader(hdr)
			if cErr != nil {
				return cErr
			}
			inF, oErr := os.Open(p)
			if oErr != nil {
				return oErr
			}
			errCopy := copyWithProgress(ctx, wr, inF, buf, bytesDone, zipRel, progress)
			_ = inF.Close()
			if errCopy != nil {
				return errCopy
			}
			*filesDone++
			progress(*bytesDone, *filesDone, zipRel, false)
			return nil
		})
		if wErr != nil {
			return cleanup(wErr)
		}
	}
	if err := zw.Close(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpOut)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpOut)
		return err
	}
	return os.Rename(tmpOut, outArchive)
}

func (m *Manager) compressTarGz(
	ctx context.Context,
	sources []string,
	outArchive string,
	bytesDone *uint64,
	filesDone *int64,
	progress func(uint64, int64, string, bool),
) error {
	tmpOut := outArchive + ".puqtmp"
	f, err := os.OpenFile(tmpOut, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o664)
	if err != nil {
		return err
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	buf := make([]byte, fileCopyBufferBytes)

	cleanup := func(e error) error {
		_ = tw.Close()
		_ = gw.Close()
		_ = f.Close()
		_ = os.Remove(tmpOut)
		return e
	}

	for _, src := range sources {
		baseParent := filepath.Dir(src)
		wErr := filepath.WalkDir(src, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			rel, relErr := filepath.Rel(baseParent, p)
			if relErr != nil {
				return relErr
			}
			tarRel := filepath.ToSlash(rel)
			fi, iErr := d.Info()
			if iErr != nil {
				return iErr
			}
			linkTarget := ""
			if fi.Mode()&os.ModeSymlink != 0 {
				linkTarget, _ = os.Readlink(p)
			}
			hdr, hErr := tar.FileInfoHeader(fi, linkTarget)
			if hErr != nil {
				return hErr
			}
			hdr.Name = tarRel
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			if d.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
				return nil
			}
			inF, oErr := os.Open(p)
			if oErr != nil {
				return oErr
			}
			errCopy := copyWithProgress(ctx, tw, inF, buf, bytesDone, tarRel, progress)
			_ = inF.Close()
			if errCopy != nil {
				return errCopy
			}
			*filesDone++
			progress(*bytesDone, *filesDone, tarRel, false)
			return nil
		})
		if wErr != nil {
			return cleanup(wErr)
		}
	}
	if err := tw.Close(); err != nil {
		return cleanup(err)
	}
	if err := gw.Close(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmpOut)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpOut)
		return err
	}
	return os.Rename(tmpOut, outArchive)
}

func (m *Manager) extractArchive(
	ctx context.Context,
	archivePath, destRootReal, destReal, conflict string,
	bytesDone *uint64,
	filesDone *int64,
	progress func(uint64, int64, string, bool),
) error {
	low := strings.ToLower(archivePath)
	switch {
	case strings.HasSuffix(low, ".zip"):
		return m.extractZip(ctx, archivePath, destRootReal, destReal, conflict, bytesDone, filesDone, progress)
	case strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz"):
		return m.extractTarGz(ctx, archivePath, destRootReal, destReal, conflict, true, bytesDone, filesDone, progress)
	case strings.HasSuffix(low, ".tar"):
		return m.extractTarGz(ctx, archivePath, destRootReal, destReal, conflict, false, bytesDone, filesDone, progress)
	default:
		return fmt.Errorf("unsupported archive format for %q (supported: .zip, .tar.gz, .tgz, .tar)", filepath.Base(archivePath))
	}
}

func (m *Manager) extractZip(
	ctx context.Context,
	archivePath, destRootReal, destReal, conflict string,
	bytesDone *uint64,
	filesDone *int64,
	progress func(uint64, int64, string, bool),
) error {
	zr, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()

	// Update BytesTotal to uncompressed sum for accurate extraction progress.
	var uncompressedTotal uint64
	for _, zf := range zr.File {
		if !zf.FileInfo().IsDir() {
			uncompressedTotal += zf.UncompressedSize64
		}
	}
	if uncompressedTotal > 0 {
		m.ftMu.Lock()
		for _, t := range m.fileTasks {
			if len(t.Sources) > 0 && t.Kind == TaskKindExtract && t.Status == TaskStatusRunning {
				t.BytesTotal = uncompressedTotal
				t.FilesTotal = int64(len(zr.File))
			}
		}
		m.ftMu.Unlock()
	}

	buf := make([]byte, fileCopyBufferBytes)
	for _, zf := range zr.File {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		targetPath, zipErr := safeExtractJoin(destRootReal, destReal, zf.Name)
		if zipErr != nil {
			return zipErr
		}
		if zf.FileInfo().IsDir() {
			if err := os.MkdirAll(targetPath, 0o755); err != nil {
				return err
			}
			continue
		}
		if zf.Mode()&os.ModeSymlink != 0 {
			continue
		}
		targetPath = resolveDestinationCollision(targetPath, conflict)
		if targetPath == "" {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return err
		}
		rc, oErr := zf.Open()
		if oErr != nil {
			return oErr
		}
		outF, cErr := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, zf.Mode().Perm()|0o644)
		if cErr != nil {
			_ = rc.Close()
			return cErr
		}
		errCopy := copyWithProgress(ctx, outF, rc, buf, bytesDone, zf.Name, progress)
		_ = rc.Close()
		closeErr := outF.Close()
		if errCopy != nil {
			return errCopy
		}
		if closeErr != nil {
			return closeErr
		}
		*filesDone++
		progress(*bytesDone, *filesDone, zf.Name, false)
	}
	return nil
}

func (m *Manager) extractTarGz(
	ctx context.Context,
	archivePath, destRootReal, destReal, conflict string,
	gzipped bool,
	bytesDone *uint64,
	filesDone *int64,
	progress func(uint64, int64, string, bool),
) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	var r io.Reader = f
	if gzipped {
		gr, gErr := gzip.NewReader(f)
		if gErr != nil {
			return gErr
		}
		defer func() { _ = gr.Close() }()
		r = gr
	}

	tr := tar.NewReader(r)
	buf := make([]byte, fileCopyBufferBytes)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		hdr, nextErr := tr.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			return nextErr
		}
		targetPath, safeErr := safeExtractJoin(destRootReal, destReal, hdr.Name)
		if safeErr != nil {
			return safeErr
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(targetPath, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			targetPath = resolveDestinationCollision(targetPath, conflict)
			if targetPath == "" {
				continue
			}
			if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
				return err
			}
			outF, cErr := os.OpenFile(targetPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(hdr.Mode).Perm()|0o644)
			if cErr != nil {
				return cErr
			}
			errCopy := copyWithProgress(ctx, outF, tr, buf, bytesDone, hdr.Name, progress)
			closeErr := outF.Close()
			if errCopy != nil {
				return errCopy
			}
			if closeErr != nil {
				return closeErr
			}
			*filesDone++
			progress(*bytesDone, *filesDone, hdr.Name, false)
		}
	}
	return nil
}

func (m *Manager) deletePath(
	ctx context.Context,
	srcPath string,
	root FileRoot,
	permanent bool,
	filesDone *int64,
	progress func(uint64, int64, string, bool),
) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	recycleDir := filepath.Join(filepath.Clean(root.RealPath), recycleDirName)
	inRecycle := srcPath == recycleDir || strings.HasPrefix(srcPath, recycleDir+string(filepath.Separator))

	if !permanent && root.RecycleBinEnabled && !inRecycle {
		_ = os.MkdirAll(recycleDir, 0o770)
		dst := filepath.Join(recycleDir, filepath.Base(srcPath))
		if _, err := os.Lstat(dst); err == nil {
			dst = uniqueCopyPath(dst)
		}
		if err := os.Rename(srcPath, dst); err == nil {
			*filesDone++
			progress(0, *filesDone, srcPath, true)
			return nil
		}
	}
	if err := removePathOrBtrfsSubvolumes(srcPath); err != nil {
		return err
	}
	*filesDone++
	progress(0, *filesDone, srcPath, true)
	return nil
}

func removePathOrBtrfsSubvolumes(path string) error {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil
	}
	if btrfsBin, err := exec.LookPath("btrfs"); err == nil {
		var subvols []string
		_ = filepath.WalkDir(path, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil || !d.IsDir() {
				return nil
			}
			info, err := os.Lstat(p)
			if err != nil {
				return nil
			}
			if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Ino == 256 {
				subvols = append(subvols, p)
			}
			return nil
		})
		sort.Slice(subvols, func(i, j int) bool {
			di := strings.Count(subvols[i], string(os.PathSeparator))
			dj := strings.Count(subvols[j], string(os.PathSeparator))
			if di != dj {
				return di > dj
			}
			return len(subvols[i]) > len(subvols[j])
		})
		for _, sv := range subvols {
			ctx1, cancel1 := context.WithTimeout(context.Background(), 15*time.Second)
			_ = exec.CommandContext(ctx1, btrfsBin, "property", "set", "-ts", sv, "ro", "false").Run()
			cancel1()
			ctx2, cancel2 := context.WithTimeout(context.Background(), 30*time.Second)
			_ = exec.CommandContext(ctx2, btrfsBin, "subvolume", "delete", "--", sv).Run()
			cancel2()
		}
	}
	return os.RemoveAll(path)
}

func safeExtractJoin(rootReal, destDir, archiveEntry string) (string, error) {
	if strings.ContainsRune(archiveEntry, 0) || strings.Contains(archiveEntry, "\\") {
		return "", fmt.Errorf("unsafe archive entry path %q", archiveEntry)
	}
	cleanEntry := filepath.Clean(strings.TrimLeft(filepath.FromSlash(archiveEntry), "/"))
	if cleanEntry == "." || cleanEntry == ".." || strings.HasPrefix(cleanEntry, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("archive entry escapes destination directory: %q", archiveEntry)
	}
	joined := filepath.Join(destDir, cleanEntry)
	cleanDest := filepath.Clean(destDir)
	if joined != cleanDest && !strings.HasPrefix(joined, cleanDest+string(filepath.Separator)) {
		return "", fmt.Errorf("archive entry escapes destination directory: %q", archiveEntry)
	}
	if err := checkSafeTargetPath(rootReal, joined); err != nil {
		return "", err
	}
	return joined, nil
}

func resolveDestinationCollision(dstPath, conflict string) string {
	if _, err := os.Lstat(dstPath); os.IsNotExist(err) {
		return dstPath
	}
	switch conflict {
	case ConflictSkip:
		return ""
	case ConflictKeepBoth:
		return uniqueCopyPath(dstPath)
	default:
		return dstPath
	}
}

func copySingleFileBuffered(
	ctx context.Context,
	srcPath, dstPath string,
	perm os.FileMode,
	bytesDone *uint64,
	filesDone *int64,
	progress func(uint64, int64, string, bool),
) error {
	inF, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer func() { _ = inF.Close() }()

	tmpDst := fmt.Sprintf("%s.puqtmp.%s", dstPath, newFileTaskID())
	outF, err := os.OpenFile(tmpDst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm|0o644)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		_ = outF.Close()
		_ = os.Remove(tmpDst)
		return err
	}
	if fi, stErr := inF.Stat(); stErr == nil && fi.Size() > 0 {
		if TryReflinkClone(outF, inF) == nil {
			if closeErr := outF.Close(); closeErr != nil {
				_ = os.Remove(tmpDst)
				return closeErr
			}
			if err := os.Rename(tmpDst, dstPath); err != nil {
				_ = os.Remove(tmpDst)
				return err
			}
			*bytesDone += uint64(fi.Size())
			*filesDone++
			progress(*bytesDone, *filesDone, filepath.Base(srcPath), false)
			return nil
		}
	}
	buf := make([]byte, fileCopyBufferBytes)
	errCopy := copyWithProgress(ctx, outF, inF, buf, bytesDone, filepath.Base(srcPath), progress)
	closeErr := outF.Close()
	if errCopy != nil || closeErr != nil {
		_ = os.Remove(tmpDst)
		if errCopy != nil {
			return errCopy
		}
		return closeErr
	}
	if err := os.Rename(tmpDst, dstPath); err != nil {
		_ = os.Remove(tmpDst)
		return err
	}
	*filesDone++
	progress(*bytesDone, *filesDone, filepath.Base(srcPath), false)
	return nil
}

func copyWithProgress(
	ctx context.Context,
	dst io.Writer,
	src io.Reader,
	buf []byte,
	bytesDone *uint64,
	item string,
	progress func(uint64, int64, string, bool),
) error {
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		nr, rErr := src.Read(buf)
		if nr > 0 {
			nw, wErr := dst.Write(buf[:nr])
			if wErr != nil {
				return wErr
			}
			if nw != nr {
				return io.ErrShortWrite
			}
			*bytesDone += uint64(nw)
			progress(*bytesDone, 0, item, false)
		}
		if rErr != nil {
			if errors.Is(rErr, io.EOF) {
				return nil
			}
			return rErr
		}
	}
}

func measurePathUsage(root string) (totalBytes uint64, totalFiles int64) {
	info, err := os.Lstat(root)
	if err != nil {
		return 0, 0
	}
	if !info.IsDir() {
		return uint64(max(int64(0), info.Size())), 1
	}
	_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, wErr error) error {
		if wErr != nil || d.IsDir() {
			return nil
		}
		totalFiles++
		if fi, err := d.Info(); err == nil {
			totalBytes += uint64(max(int64(0), fi.Size()))
		}
		return nil
	})
	return totalBytes, totalFiles
}

func buildTaskTitle(kind string, sources []string, archiveName string) string {
	base := "items"
	if len(sources) == 1 {
		base = filepath.Base(sources[0])
	} else if len(sources) > 1 {
		base = fmt.Sprintf("%d items", len(sources))
	}
	switch kind {
	case TaskKindCopy:
		return "Copy " + base
	case TaskKindMove:
		return "Move " + base
	case TaskKindCompress:
		return "Compress to " + archiveName
	case TaskKindExtract:
		return "Extract " + base
	case TaskKindDelete:
		return "Delete " + base
	default:
		return kind + " " + base
	}
}

func cloneFileTask(t FileTask) FileTask {
	t.Sources = append([]string(nil), t.Sources...)
	return t
}

func (m *Manager) trimOldTasksLocked() {
	if len(m.fileTasks) < maxRetainedFileTasks {
		return
	}
	var doneIDs []string
	for id, t := range m.fileTasks {
		if t.Status != TaskStatusRunning && t.Status != TaskStatusQueued {
			doneIDs = append(doneIDs, id)
		}
	}
	sort.Slice(doneIDs, func(i, j int) bool {
		return m.fileTasks[doneIDs[i]].StartedAt < m.fileTasks[doneIDs[j]].StartedAt
	})
	for len(m.fileTasks) >= maxRetainedFileTasks && len(doneIDs) > 0 {
		delete(m.fileTasks, doneIDs[0])
		doneIDs = doneIDs[1:]
	}
}

func newFileTaskID() string {
	buf := make([]byte, 6)
	_, _ = rand.Read(buf)
	return "ft-" + hex.EncodeToString(buf)
}

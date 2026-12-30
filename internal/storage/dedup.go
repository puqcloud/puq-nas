// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/puqcloud/puq-nas/internal/jobs"
	"github.com/puqcloud/puq-nas/internal/supervisor"
)

const (
	volumeDedupVaultFile = "volume-dedup.json"

	// Linux include/uapi/linux/fs.h:
	// FIDEDUPERANGE = _IOWR(0x94, 54, struct file_dedupe_range) = 0xC0189436 on 64-bit Linux.
	linuxFIDEDUPERANGE        = 0xC0189436
	fileDedupeRangeSame int32 = 0

	// Linux include/uapi/linux/fiemap.h:
	// FS_IOC_FIEMAP = _IOWR('f', 11, struct fiemap) = 0xC020660B.
	linuxFSIOCFIEMAP         = 0xC020660B
	fiemapExtentUnknown      = 0x00000002
	fiemapExtentDelalloc     = 0x00000004
	fiemapExtentShared       = 0x00002000

	// Linux include/uapi/linux/fs.h:
	// FS_IOC_GETFLAGS = _IOR('f', 1, long) = 0x80086601 on 64-bit Linux; FS_NOCOW_FL = 0x00800000.
	linuxFSIOCGETFLAGS = 0x80086601
	linuxFSNOCOWFL     = 0x00800000

	dedupChunkBytes      = 1 << 20  // 1 MiB extent hashing unit
	dedupMinChunkBytes   = 64 << 10 // 64 KiB minimum deduplicable file/tail size
	dedupBlockAlign      = 4096     // 4 KiB Btrfs sector size
	maxDedupIndexEntries = 262144   // Bounded RAM hash table (~256 GiB unique 1 MiB chunks)
)

type linuxFileDedupeRangeInfo struct {
	DestFD       int64
	DestOffset   uint64
	BytesDeduped uint64
	Status       int32
	Reserved     uint32
}

type linuxFileDedupeRange1 struct {
	SrcOffset uint64
	SrcLength uint64
	DestCount uint16
	Reserved1 uint16
	Reserved2 uint32
	Info      linuxFileDedupeRangeInfo
}

type linuxFiemapExtent struct {
	Logical    uint64
	Physical   uint64
	Length     uint64
	Reserved64 [2]uint64
	Flags      uint32
	Reserved   [3]uint32
}

type linuxFiemap1 struct {
	Start         uint64
	Length        uint64
	Flags         uint32
	MappedExtents uint32
	ExtentCount   uint32
	Reserved      uint32
	Extent        linuxFiemapExtent
}

// VolumeDedupReport tracks live progress and persisted completion metrics for Btrfs block-level deduplication.
type VolumeDedupReport struct {
	VolumeID           string `json:"volume_id"`
	VolumeName         string `json:"volume_name"`
	State              string `json:"state"` // "idle" | "running" | "completed" | "cancelled" | "failed"
	Phase              string `json:"phase,omitempty"`
	Percent            int    `json:"percent"`
	CurrentFile        string `json:"current_file,omitempty"`
	FilesTotal         int64  `json:"files_total"`
	FilesScanned       int64  `json:"files_scanned"`
	BytesTotal         uint64 `json:"bytes_total"`
	BytesScanned       uint64 `json:"bytes_scanned"`
	DuplicateExtents   int64  `json:"duplicate_extents"`
	BytesSaved         uint64 `json:"bytes_saved"`
	AlreadySharedBytes uint64 `json:"already_shared_bytes"`
	CumulativeSaved    uint64 `json:"cumulative_saved_bytes"`
	StartedAt          string `json:"started_at,omitempty"`
	FinishedAt         string `json:"finished_at,omitempty"`
	DurationMs         int64  `json:"duration_ms,omitempty"`
	Note               string `json:"note,omitempty"`
	Error              string `json:"error,omitempty"`
}

type dedupChunkKey struct {
	sum    [32]byte
	length uint64
}

type dedupCanonExtent struct {
	path     string
	offset   uint64
	length   uint64
	physAddr uint64
	hasPhys  bool
	isEOF    bool
}

type dedupRangeFunc func(srcPath string, srcOff uint64, dstPath string, dstOff uint64, length uint64) (uint64, error)

func kernelDedupeFileRange(srcPath string, srcOff uint64, dstPath string, dstOff uint64, length uint64) (uint64, error) {
	if length == 0 {
		return 0, nil
	}
	srcF, err := os.Open(srcPath)
	if err != nil {
		return 0, err
	}
	defer func() { _ = srcF.Close() }()

	// Under CAP_SYS_ADMIN (root), Linux vfs_dedupe_file_range accepts O_RDONLY destination descriptors,
	// avoiding mtime/ctime mutation or write-lock contention on read-only ISO/VM templates.
	dstF, err := os.Open(dstPath)
	if err != nil {
		return 0, err
	}
	defer func() { _ = dstF.Close() }()

	req := linuxFileDedupeRange1{
		SrcOffset: srcOff,
		SrcLength: length,
		DestCount: 1,
		Info: linuxFileDedupeRangeInfo{
			DestFD:     int64(dstF.Fd()),
			DestOffset: dstOff,
		},
	}
	_, _, errno := syscall.Syscall(
		syscall.SYS_IOCTL,
		srcF.Fd(),
		uintptr(linuxFIDEDUPERANGE),
		uintptr(unsafe.Pointer(&req)),
	)
	if errno == syscall.EBADF || errno == syscall.EACCES {
		// Non-root fallback: re-open destination O_RDWR if O_RDONLY was rejected without CAP_SYS_ADMIN.
		if rwF, rwErr := os.OpenFile(dstPath, os.O_RDWR, 0); rwErr == nil {
			req.Info.DestFD = int64(rwF.Fd())
			req.Info.BytesDeduped = 0
			req.Info.Status = 0
			_, _, errno = syscall.Syscall(
				syscall.SYS_IOCTL,
				srcF.Fd(),
				uintptr(linuxFIDEDUPERANGE),
				uintptr(unsafe.Pointer(&req)),
			)
			_ = rwF.Close()
		}
	}
	if errno != 0 {
		return 0, errno
	}
	if req.Info.Status < 0 {
		return 0, syscall.Errno(-req.Info.Status)
	}
	if req.Info.Status != fileDedupeRangeSame {
		return 0, nil
	}
	return req.Info.BytesDeduped, nil
}

func queryFirstExtentPhysical(f *os.File, logicalOffset, length uint64) (uint64, bool) {
	if f == nil || length == 0 {
		return 0, false
	}
	fm := linuxFiemap1{
		Start:       logicalOffset,
		Length:      length,
		ExtentCount: 1,
	}
	_, _, errno := syscall.Syscall(
		syscall.SYS_IOCTL,
		f.Fd(),
		uintptr(linuxFSIOCFIEMAP),
		uintptr(unsafe.Pointer(&fm)),
	)
	if errno != 0 || fm.MappedExtents == 0 || fm.Extent.Physical == 0 {
		return 0, false
	}
	if (fm.Extent.Flags & (fiemapExtentUnknown | fiemapExtentDelalloc)) != 0 {
		return 0, false
	}
	if (fm.Extent.Flags & fiemapExtentShared) == 0 {
		// Only report physical address equality for extents the filesystem marks as shared (reflinked/deduped).
		return fm.Extent.Physical, false
	}
	// Translate extent start if logicalOffset starts inside a larger contiguous extent.
	delta := uint64(0)
	if logicalOffset > fm.Extent.Logical {
		delta = logicalOffset - fm.Extent.Logical
	}
	return fm.Extent.Physical + delta, true
}

func fileHasNOCOWFlag(f *os.File) bool {
	if f == nil {
		return false
	}
	var flags uint64
	_, _, errno := syscall.Syscall(
		syscall.SYS_IOCTL,
		f.Fd(),
		uintptr(linuxFSIOCGETFLAGS),
		uintptr(unsafe.Pointer(&flags)),
	)
	if errno != 0 {
		return false
	}
	return (flags & linuxFSNOCOWFL) != 0
}

func (m *Manager) ensureDedupRecordsLoadedLocked() {
	if m.dedupLoaded {
		return
	}
	if m.dedupReports == nil {
		m.dedupReports = make(map[string]*VolumeDedupReport)
	}
	m.dedupLoaded = true
	if m.rt == nil || m.rt.IsLocked() {
		return
	}
	raw, err := m.rt.ReadVaultFile(volumeDedupVaultFile)
	if err != nil || len(raw) == 0 {
		return
	}
	var saved map[string]VolumeDedupReport
	if json.Unmarshal(raw, &saved) != nil {
		return
	}
	for id, rep := range saved {
		cp := rep
		if cp.State == "running" {
			cp.State = "idle"
			cp.Phase = ""
		}
		m.dedupReports[id] = &cp
	}
}

func (m *Manager) persistDedupRecords() {
	if m.rt == nil || m.rt.IsLocked() {
		return
	}
	m.dedupMu.Lock()
	m.ensureDedupRecordsLoadedLocked()
	snapshot := make(map[string]VolumeDedupReport, len(m.dedupReports))
	for id, rep := range m.dedupReports {
		if rep != nil {
			snapshot[id] = *rep
		}
	}
	m.dedupMu.Unlock()

	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return
	}
	_ = m.rt.WriteVaultFile(volumeDedupVaultFile, append(data, '\n'))
}

// GetVolumeDedupReport returns the live or last completed Btrfs deduplication report for volID.
func (m *Manager) GetVolumeDedupReport(volID string) (VolumeDedupReport, error) {
	cfg, err := m.loadConfig()
	if err != nil {
		return VolumeDedupReport{}, err
	}
	var vol *VolumeRecord
	for i := range cfg.Volumes {
		if cfg.Volumes[i].ID == volID {
			vol = &cfg.Volumes[i]
			break
		}
	}
	if vol == nil {
		return VolumeDedupReport{}, fmt.Errorf("volume %q not found", volID)
	}

	m.dedupMu.Lock()
	defer m.dedupMu.Unlock()
	m.ensureDedupRecordsLoadedLocked()
	if rep, ok := m.dedupReports[volID]; ok && rep != nil {
		cp := *rep
		cp.VolumeName = vol.Name
		return cp, nil
	}
	return VolumeDedupReport{
		VolumeID:   vol.ID,
		VolumeName: vol.Name,
		State:      "idle",
	}, nil
}

func (m *Manager) snapshotDedupStates() map[string]VolumeDedupReport {
	m.dedupMu.Lock()
	defer m.dedupMu.Unlock()
	m.ensureDedupRecordsLoadedLocked()
	out := make(map[string]VolumeDedupReport, len(m.dedupReports))
	for k, v := range m.dedupReports {
		if v != nil {
			out[k] = *v
		}
	}
	return out
}

// StartVolumeDedup launches asynchronous block-level Btrfs deduplication (FIDEDUPERANGE) on a mounted volume.
func (m *Manager) StartVolumeDedup(volID string) (VolumeDedupReport, error) {
	vols, err := m.availableVolumeViews()
	if err != nil {
		return VolumeDedupReport{}, err
	}
	var target *VolumeView
	for i := range vols {
		if vols[i].ID == volID {
			target = &vols[i]
			break
		}
	}
	if target == nil {
		return VolumeDedupReport{}, fmt.Errorf("volume %q not found", volID)
	}
	if !target.Mounted {
		return VolumeDedupReport{}, fmt.Errorf("volume %q is locked or not mounted", target.Name)
	}
	if target.PoolHealthStatus == "degraded" || target.PoolHealthStatus == "crashed" {
		return VolumeDedupReport{}, fmt.Errorf("cannot deduplicate volume %q while parent pool is %s", target.Name, target.PoolHealthStatus)
	}
	if target.Expanding || target.ScrubState == "running" || target.DefragState == "running" || target.BalanceState == "running" {
		return VolumeDedupReport{}, fmt.Errorf("volume %q already has an active maintenance operation", target.Name)
	}

	m.dedupMu.Lock()
	m.ensureDedupRecordsLoadedLocked()
	if m.dedupCancels == nil {
		m.dedupCancels = make(map[string]context.CancelFunc)
	}
	if cur, ok := m.dedupReports[volID]; ok && cur != nil && cur.State == "running" {
		cp := *cur
		m.dedupMu.Unlock()
		return cp, nil
	}
	prevCumulative := uint64(0)
	if cur, ok := m.dedupReports[volID]; ok && cur != nil {
		prevCumulative = cur.CumulativeSaved
	}

	ctx, cancel := context.WithCancel(context.Background())
	rep := &VolumeDedupReport{
		VolumeID:        target.ID,
		VolumeName:      target.Name,
		State:           "running",
		Phase:           "Scanning Btrfs extents...",
		Percent:         0,
		CumulativeSaved: prevCumulative,
		StartedAt:       time.Now().UTC().Format(time.RFC3339),
		Note:            "Scanning files for duplicate 1 MiB extents...",
	}
	m.dedupReports[volID] = rep
	m.dedupCancels[volID] = cancel
	cp := *rep
	m.dedupMu.Unlock()

	m.emitChange("dedup_started", "info", "Btrfs data deduplication started on "+target.Name, rep.Note)
	jobs.MirrorJob(jobs.Job{
		ID:        "storage-dedup-" + volID,
		Zone:      jobs.ZoneStorage,
		Title:     "Data Deduplication (" + target.Name + ")",
		Phase:     rep.Phase,
		Type:      "storage_dedup",
		Service:   "storage",
		Target:    target.Name,
		Status:    jobs.StatusRunning,
		Progress:  0,
		CreatedAt: rep.StartedAt,
		StartedAt: rep.StartedAt,
	})

	go m.runVolumeDedupJob(ctx, target.VolumeRecord)
	return cp, nil
}

// CancelVolumeDedup cancels an in-progress deduplication scan on volID.
func (m *Manager) CancelVolumeDedup(volID string) (VolumeDedupReport, error) {
	m.dedupMu.Lock()
	m.ensureDedupRecordsLoadedLocked()
	cancel := m.dedupCancels[volID]
	rep := m.dedupReports[volID]
	if cancel == nil || rep == nil || rep.State != "running" {
		m.dedupMu.Unlock()
		return VolumeDedupReport{}, fmt.Errorf("no running deduplication job on volume %q", volID)
	}
	cancel()
	cp := *rep
	m.dedupMu.Unlock()
	return cp, nil
}

func (m *Manager) runVolumeDedupJob(ctx context.Context, vol VolumeRecord) {
	startTime := time.Now()
	defer func() {
		m.dedupMu.Lock()
		delete(m.dedupCancels, vol.ID)
		m.dedupMu.Unlock()
	}()

	dedupFn := m.dedupRangeHook
	lastEmit := time.Now()
	onProg := func(upd VolumeDedupReport) {
		m.dedupMu.Lock()
		if cur, ok := m.dedupReports[vol.ID]; ok && cur != nil {
			cur.Phase = upd.Phase
			cur.Percent = upd.Percent
			cur.CurrentFile = upd.CurrentFile
			cur.FilesTotal = upd.FilesTotal
			cur.FilesScanned = upd.FilesScanned
			cur.BytesTotal = upd.BytesTotal
			cur.BytesScanned = upd.BytesScanned
			cur.DuplicateExtents = upd.DuplicateExtents
			cur.BytesSaved = upd.BytesSaved
			cur.AlreadySharedBytes = upd.AlreadySharedBytes
			cur.Note = fmt.Sprintf("Deduplicating... %d%% (%s reclaimed)", upd.Percent, formatHumanBytes(upd.BytesSaved))
		}
		m.dedupMu.Unlock()

		if time.Since(lastEmit) >= 600*time.Millisecond {
			lastEmit = time.Now()
			m.emitChange("dedup_progress", "", "", "")
			jobs.MirrorJob(jobs.Job{
				ID:       "storage-dedup-" + vol.ID,
				Zone:     jobs.ZoneStorage,
				Title:    "Data Deduplication (" + vol.Name + ")",
				Phase:    upd.Phase,
				Type:     "storage_dedup",
				Service:  "storage",
				Target:   vol.Name,
				Status:   jobs.StatusRunning,
				Progress: upd.Percent,
			})
		}
	}

	var stats VolumeDedupReport
	var err error
	if dedupFn == nil && !strings.HasSuffix(os.Args[0], ".test") {
		stats, err = runDedupChildWorker(ctx, vol.MountPath, onProg)
	} else {
		if dedupFn == nil {
			dedupFn = kernelDedupeFileRange
		}
		stats, err = executeDirectoryDeduplication(ctx, vol.MountPath, dedupFn, onProg)
	}

	durMs := time.Since(startTime).Milliseconds()
	finishedAt := time.Now().UTC().Format(time.RFC3339)

	m.dedupMu.Lock()
	cur := m.dedupReports[vol.ID]
	if cur == nil {
		cur = &VolumeDedupReport{VolumeID: vol.ID, VolumeName: vol.Name}
		m.dedupReports[vol.ID] = cur
	}
	cur.FilesTotal = stats.FilesTotal
	cur.FilesScanned = stats.FilesScanned
	cur.BytesTotal = stats.BytesTotal
	cur.BytesScanned = stats.BytesScanned
	cur.DuplicateExtents = stats.DuplicateExtents
	cur.BytesSaved = stats.BytesSaved
	cur.AlreadySharedBytes = stats.AlreadySharedBytes
	cur.CumulativeSaved += stats.BytesSaved
	cur.DurationMs = durMs
	cur.FinishedAt = finishedAt
	cur.CurrentFile = ""

	switch {
	case errors.Is(err, context.Canceled):
		cur.State = "cancelled"
		cur.Phase = "Cancelled"
		cur.Note = fmt.Sprintf("Cancelled (%s reclaimed before stop)", formatHumanBytes(stats.BytesSaved))
		startedAt, noteCopy := cur.StartedAt, cur.Note
		m.dedupMu.Unlock()
		m.persistDedupRecords()
		m.recordVolumeOp(vol.ID, "dedup", "cancelled", startedAt, finishedAt, noteCopy,
			fmt.Sprintf("%d/%d files scanned · %d duplicate extents", stats.FilesScanned, stats.FilesTotal, stats.DuplicateExtents), "")
		m.emitChange("dedup_cancelled", "warning", "Data deduplication cancelled on "+vol.Name, noteCopy)
		jobs.MirrorJob(jobs.Job{
			ID:      "storage-dedup-" + vol.ID,
			Zone:    jobs.ZoneStorage,
			Title:   "Data Deduplication (" + vol.Name + ")",
			Phase:   "Cancelled",
			Type:    "storage_dedup",
			Service: "storage",
			Target:  vol.Name,
			Status:  jobs.StatusCancelled,
		})
		return
	case err != nil:
		cur.State = "failed"
		cur.Phase = "Failed"
		cur.Error = err.Error()
		cur.Note = "Deduplication failed: " + err.Error()
		startedAt, noteCopy := cur.StartedAt, cur.Note
		m.dedupMu.Unlock()
		m.persistDedupRecords()
		m.recordVolumeOp(vol.ID, "dedup", "failed", startedAt, finishedAt, "Deduplication failed", "", err.Error())
		m.emitChange("dedup_failed", "error", "Data deduplication failed on "+vol.Name, noteCopy)
		jobs.MirrorJob(jobs.Job{
			ID:      "storage-dedup-" + vol.ID,
			Zone:    jobs.ZoneStorage,
			Title:   "Data Deduplication (" + vol.Name + ")",
			Phase:   "Failed",
			Type:    "storage_dedup",
			Service: "storage",
			Target:  vol.Name,
			Status:  jobs.StatusFailed,
			Error:   err.Error(),
		})
		return
	default:
		cur.State = "completed"
		cur.Phase = "Completed"
		cur.Percent = 100
		if stats.BytesSaved > 0 {
			cur.Note = fmt.Sprintf("Reclaimed %s across %d duplicate extents (total saved: %s)",
				formatHumanBytes(stats.BytesSaved), stats.DuplicateExtents, formatHumanBytes(cur.CumulativeSaved))
		} else if stats.AlreadySharedBytes > 0 {
			cur.Note = fmt.Sprintf("Completed (%s already shared via Fast Clone / prior dedup)",
				formatHumanBytes(stats.AlreadySharedBytes))
		} else {
			cur.Note = fmt.Sprintf("Completed (%d files scanned, no duplicate extents found)", stats.FilesScanned)
		}
		startedAt, noteCopy := cur.StartedAt, cur.Note
		details := fmt.Sprintf("%d files scanned · %s processed · %d duplicate extents · %s reclaimed",
			stats.FilesScanned, formatHumanBytes(stats.BytesScanned), stats.DuplicateExtents, formatHumanBytes(stats.BytesSaved))
		m.dedupMu.Unlock()
		m.persistDedupRecords()
		m.recordVolumeOp(vol.ID, "dedup", "completed", startedAt, finishedAt, noteCopy, details, "")
		m.emitChange("dedup_completed", "info", "Btrfs data deduplication completed on "+vol.Name, noteCopy)
		jobs.MirrorJob(jobs.Job{
			ID:       "storage-dedup-" + vol.ID,
			Zone:     jobs.ZoneStorage,
			Title:    "Data Deduplication (" + vol.Name + ")",
			Phase:    noteCopy,
			Type:     "storage_dedup",
			Service:  "storage",
			Target:   vol.Name,
			Status:   jobs.StatusCompleted,
			Progress: 100,
		})
	}
}

type dedupCandidateFile struct {
	path string
	rel  string
	size int64
}

func shouldSkipDedupDirName(name string) bool {
	switch name {
	case "#recycle", "@puq-docker", "@puq-system", "@puq-logs", "@puq-temp", "@puq-apps", ".snapshots":
		return true
	}
	return strings.HasPrefix(name, ".puq")
}

func executeDirectoryDeduplication(
	ctx context.Context,
	mountPath string,
	dedupFn dedupRangeFunc,
	onProgress func(VolumeDedupReport),
) (VolumeDedupReport, error) {
	var out VolumeDedupReport
	cleanRoot := filepath.Clean(mountPath)

	// Prefer @shares and @homes subvolume roots when present; otherwise walk cleanRoot excluding system dirs.
	var scanRoots []string
	for _, sub := range []string{"@shares", "@homes"} {
		cand := filepath.Join(cleanRoot, sub)
		if st, err := os.Stat(cand); err == nil && st.IsDir() {
			scanRoots = append(scanRoots, cand)
		}
	}
	if len(scanRoots) == 0 {
		scanRoots = []string{cleanRoot}
	}

	var files []dedupCandidateFile
	for _, root := range scanRoots {
		walkErr := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			name := d.Name()
			if d.IsDir() {
				if p != root && shouldSkipDedupDirName(name) {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() || strings.Contains(name, ".puqtmp") {
				return nil
			}
			info, iErr := d.Info()
			if iErr != nil || info.Size() < dedupMinChunkBytes {
				return nil
			}
			rel, rErr := filepath.Rel(cleanRoot, p)
			if rErr != nil {
				rel = name
			}
			files = append(files, dedupCandidateFile{
				path: p,
				rel:  rel,
				size: info.Size(),
			})
			out.FilesTotal++
			out.BytesTotal += uint64(info.Size())
			return nil
		})
		if walkErr != nil {
			return out, walkErr
		}
	}

	out.Phase = "Deduplicating identical Btrfs extents..."
	if onProgress != nil {
		onProgress(out)
	}
	if len(files) == 0 {
		out.Percent = 100
		return out, nil
	}

	_, maxEntries := AdaptiveDedupLimits(supervisor.ReadHostMemTotalBytes())
	index := make(map[dedupChunkKey]dedupCanonExtent)
	buf := make([]byte, dedupChunkBytes)

	for _, cf := range files {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		out.CurrentFile = cf.rel
		f, err := os.Open(cf.path)
		if err != nil {
			out.FilesScanned++
			out.BytesScanned += uint64(cf.size)
			continue
		}
		if fileHasNOCOWFlag(f) {
			_ = f.Close()
			out.FilesScanned++
			out.BytesScanned += uint64(cf.size)
			continue
		}

		var offset uint64
		fileSize := uint64(cf.size)
		for offset < fileSize {
			if err := ctx.Err(); err != nil {
				_ = f.Close()
				return out, err
			}
			want := uint64(dedupChunkBytes)
			if rem := fileSize - offset; rem < want {
				want = rem
			}
			if want < dedupMinChunkBytes {
				out.BytesScanned += want
				break
			}
			n, rErr := io.ReadFull(f, buf[:want])
			if rErr != nil && !errors.Is(rErr, io.ErrUnexpectedEOF) && !errors.Is(rErr, io.EOF) {
				out.BytesScanned += uint64(n)
				break
			}
			chunkLen := uint64(n)
			if chunkLen < dedupMinChunkBytes {
				out.BytesScanned += chunkLen
				break
			}
			isEOF := (offset + chunkLen) >= fileSize

			// Prefer exact chunk match (including exact-size EOF tails); also index 4 KiB-aligned prefix when unaligned.
			evalLen := chunkLen
			if !isEOF && (evalLen%dedupBlockAlign != 0) {
				evalLen = evalLen &^ (dedupBlockAlign - 1)
			}
			if evalLen >= dedupMinChunkBytes {
				physAddr, hasPhys := queryFirstExtentPhysical(f, offset, evalLen)
				key := dedupChunkKey{
					sum:    sha256.Sum256(buf[:evalLen]),
					length: evalLen,
				}
				if canon, ok := index[key]; ok {
					if hasPhys && canon.hasPhys && physAddr != 0 && physAddr == canon.physAddr {
						out.AlreadySharedBytes += evalLen
					} else {
						dedupeLen := evalLen
						if evalLen%dedupBlockAlign != 0 && (!isEOF || !canon.isEOF) {
							dedupeLen = evalLen &^ (dedupBlockAlign - 1)
						}
						if dedupeLen >= dedupMinChunkBytes {
							if saved, dErr := dedupFn(canon.path, canon.offset, cf.path, offset, dedupeLen); dErr == nil && saved > 0 {
								out.BytesSaved += saved
								out.DuplicateExtents++
							}
						}
					}
				} else if len(index) < maxEntries {
					index[key] = dedupCanonExtent{
						path:     cf.path,
						offset:   offset,
						length:   evalLen,
						physAddr: physAddr,
						hasPhys:  hasPhys,
						isEOF:    isEOF,
					}
				}
			}

			offset += chunkLen
			out.BytesScanned += chunkLen
			if out.BytesTotal > 0 {
				pct := int((out.BytesScanned * 100) / out.BytesTotal)
				if pct > 99 {
					pct = 99
				}
				out.Percent = pct
			}
			if onProgress != nil {
				onProgress(out)
			}
		}

		_ = f.Close()
		out.FilesScanned++
		if out.BytesTotal > 0 {
			pct := int((out.BytesScanned * 100) / out.BytesTotal)
			if pct > 99 {
				pct = 99
			}
			out.Percent = pct
		}
		if onProgress != nil {
			onProgress(out)
		}
	}

	out.Percent = 100
	return out, nil
}

func formatHumanBytes(b uint64) string {
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
		tib = 1024 * gib
	)
	switch {
	case b >= tib:
		return fmt.Sprintf("%.2f TiB", float64(b)/float64(tib))
	case b >= gib:
		return fmt.Sprintf("%.2f GiB", float64(b)/float64(gib))
	case b >= mib:
		return fmt.Sprintf("%.1f MiB", float64(b)/float64(mib))
	case b >= kib:
		return fmt.Sprintf("%.1f KiB", float64(b)/float64(kib))
	default:
		return fmt.Sprintf("%d B", b)
	}
}

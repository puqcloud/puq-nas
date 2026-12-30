// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"bufio"
	"compress/gzip"
	"io"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

const (
	activeLogWindowBytes = 512 * 1024
	cachedTailMaxEntries = 600
	maxCompressedReadCap = 8 * 1024 * 1024
)

type cachedParsedLogFile struct {
	size        int64
	modTimeNano int64
	windowStart int64
	endOffset   int64
	levelCounts [5]int // indexed by logLevelRank: 1=DEBUG, 2=INFO, 3=WARN, 4=ERROR
	tail        []LogCenterEntry
}

func (c *cachedParsedLogFile) countFromRank(minRank int) int {
	if minRank <= 0 {
		return c.levelCounts[1] + c.levelCounts[2] + c.levelCounts[3] + c.levelCounts[4]
	}
	total := 0
	for r := minRank; r <= 4; r++ {
		total += c.levelCounts[r]
	}
	return total
}

func (m *Manager) invalidateLogCaches() {
	m.logCacheMu.Lock()
	m.logDiscoveredAt = time.Time{}
	m.logDiscoveredCache = nil
	m.logDiscoveredBase = ""
	m.logParsedFiles = make(map[string]*cachedParsedLogFile)
	m.logStateCacheAt = time.Time{}
	m.logCacheMu.Unlock()
}

type cachedLogStorageState struct {
	configured    bool
	status        string
	warning       string
	volID         string
	volName       string
	baseDir       string
	rawSourceDirs []string
}

func (m *Manager) resolveLogStorageStateCached() (configured bool, status, warning, volID, volName, baseDir string, rawSourceDirs []string) {
	if atomic.LoadInt32(&m.logWorkerActive) == 1 {
		m.logCacheMu.Lock()
		if !m.logStateCacheAt.IsZero() && time.Since(m.logStateCacheAt) < 5*time.Second {
			st := m.logStateCache
			m.logCacheMu.Unlock()
			return st.configured, st.status, st.warning, st.volID, st.volName, st.baseDir, st.rawSourceDirs
		}
		m.logCacheMu.Unlock()
	}

	configured, status, warning, volID, volName, baseDir, rawSourceDirs = m.resolveLogStorageState()
	if atomic.LoadInt32(&m.logWorkerActive) == 1 && configured && status == "ready" {
		m.logCacheMu.Lock()
		m.logStateCache = cachedLogStorageState{
			configured:    configured,
			status:        status,
			warning:       warning,
			volID:         volID,
			volName:       volName,
			baseDir:       baseDir,
			rawSourceDirs: rawSourceDirs,
		}
		m.logStateCacheAt = time.Now()
		m.logCacheMu.Unlock()
	}
	return configured, status, warning, volID, volName, baseDir, rawSourceDirs
}

func (m *Manager) warmupLogCache() {
	configured, _, _, _, _, baseDir, _ := m.resolveLogStorageStateCached()
	discovered := m.discoverLogFilesCached(baseDir, configured)
	for _, df := range discovered {
		if df.info.Compressed {
			continue
		}
		_, _ = m.getOrLoadParsedLogFile(df)
	}
}

func (m *Manager) invalidateLogDiscoveryOnly() {
	m.logCacheMu.Lock()
	m.logDiscoveredAt = time.Time{}
	m.logStateCacheAt = time.Time{}
	m.logCacheMu.Unlock()
}

func (m *Manager) discoverLogFilesCached(baseDir string, configured bool) []discoveredLogFile {
	if atomic.LoadInt32(&m.logWorkerActive) == 1 {
		ttl := 3 * time.Second
		if len(readMDStatProgress()) > 0 {
			ttl = 8 * time.Second
		}
		m.logCacheMu.Lock()
		if m.logDiscoveredCache != nil && m.logDiscoveredBase == baseDir && time.Since(m.logDiscoveredAt) < ttl {
			cp := make([]discoveredLogFile, len(m.logDiscoveredCache))
			copy(cp, m.logDiscoveredCache)
			m.logCacheMu.Unlock()
			return cp
		}
		m.logCacheMu.Unlock()
	}

	fresh := m.discoverLogFiles(baseDir, configured)
	m.logCacheMu.Lock()
	cp := make([]discoveredLogFile, len(fresh))
	copy(cp, fresh)
	m.logDiscoveredCache = cp
	m.logDiscoveredBase = baseDir
	m.logDiscoveredAt = time.Now()
	m.logCacheMu.Unlock()
	return fresh
}

func fastDetectRawLineRank(raw string) int {
	if strings.HasPrefix(raw, "{") {
		low := strings.ToLower(raw)
		switch {
		case strings.Contains(low, `"level":"error"`), strings.Contains(low, `"level":"err"`), strings.Contains(low, `"level":"fatal"`), strings.Contains(low, `"level":"crit"`):
			return 4
		case strings.Contains(low, `"level":"warn"`):
			return 3
		case strings.Contains(low, `"level":"debug"`):
			return 1
		case strings.Contains(low, `"level":"info"`):
			return 2
		}
	}
	return logLevelRank(detectEntryLevel(raw))
}

func (m *Manager) getOrLoadParsedLogFile(df discoveredLogFile) (*cachedParsedLogFile, error) {
	modNano := df.modTime.UnixNano()
	sz := df.info.SizeBytes

	m.logCacheMu.Lock()
	if m.logParsedFiles == nil {
		m.logParsedFiles = make(map[string]*cachedParsedLogFile)
	}
	prev := m.logParsedFiles[df.absPath]
	if prev != nil && prev.size == sz && prev.modTimeNano == modNano {
		m.logCacheMu.Unlock()
		return prev, nil
	}
	var appendBase *cachedParsedLogFile
	if prev != nil && sz > prev.endOffset && prev.endOffset > 0 && sz-prev.endOffset <= 4*1024*1024 {
		cp := *prev
		cp.tail = append([]LogCenterEntry(nil), prev.tail...)
		appendBase = &cp
	}
	m.logCacheMu.Unlock()

	if appendBase != nil {
		f, err := os.Open(df.absPath)
		if err == nil {
			_, seekErr := f.Seek(appendBase.endOffset, io.SeekStart)
			if seekErr == nil {
				scanner := bufio.NewScanner(f)
				scanner.Buffer(make([]byte, 64*1024), 512*1024)
				for scanner.Scan() {
					line := strings.TrimSpace(scanner.Text())
					if line == "" {
						continue
					}
					e := parseNormalizedLogLine(line, df.info.RelPath, df.info.Category, df.info.Source)
					rank := logLevelRank(e.Level)
					if rank >= 1 && rank <= 4 {
						appendBase.levelCounts[rank]++
					}
					appendBase.tail = append(appendBase.tail, e)
				}
				if len(appendBase.tail) > cachedTailMaxEntries {
					appendBase.tail = appendBase.tail[len(appendBase.tail)-cachedTailMaxEntries:]
				}
				if st, sErr := f.Stat(); sErr == nil {
					appendBase.size = st.Size()
					appendBase.endOffset = st.Size()
					appendBase.modTimeNano = st.ModTime().UnixNano()
				} else {
					appendBase.size = sz
					appendBase.endOffset = sz
					appendBase.modTimeNano = modNano
				}
				_ = f.Close()
				m.logCacheMu.Lock()
				if m.logParsedFiles == nil {
					m.logParsedFiles = make(map[string]*cachedParsedLogFile)
				}
				m.logParsedFiles[df.absPath] = appendBase
				m.logCacheMu.Unlock()
				return appendBase, nil
			}
			_ = f.Close()
		}
	}

	// Cold load or truncated/rotated file: read up to activeLogWindowBytes from tail.
	f, err := os.Open(df.absPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	actualSize := sz
	actualModNano := modNano
	if st, sErr := f.Stat(); sErr == nil {
		actualSize = st.Size()
		actualModNano = st.ModTime().UnixNano()
	}

	var windowStart int64
	var r io.Reader = f
	if actualSize > activeLogWindowBytes {
		windowStart = actualSize - activeLogWindowBytes
		if _, err := f.Seek(windowStart, io.SeekStart); err == nil {
			br := bufio.NewReader(f)
			_, _ = br.ReadString('\n') // discard partial first line
			r = br
		}
	}

	var rawLines []string
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 512*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		rawLines = append(rawLines, line)
	}

	parsed := &cachedParsedLogFile{
		size:        actualSize,
		modTimeNano: actualModNano,
		windowStart: windowStart,
		endOffset:   actualSize,
	}
	tailStart := 0
	if len(rawLines) > cachedTailMaxEntries {
		tailStart = len(rawLines) - cachedTailMaxEntries
	}
	for i := 0; i < tailStart; i++ {
		rank := fastDetectRawLineRank(rawLines[i])
		if rank >= 1 && rank <= 4 {
			parsed.levelCounts[rank]++
		}
	}
	parsed.tail = make([]LogCenterEntry, 0, len(rawLines)-tailStart)
	for i := tailStart; i < len(rawLines); i++ {
		e := parseNormalizedLogLine(rawLines[i], df.info.RelPath, df.info.Category, df.info.Source)
		rank := logLevelRank(e.Level)
		if rank >= 1 && rank <= 4 {
			parsed.levelCounts[rank]++
		}
		parsed.tail = append(parsed.tail, e)
	}

	m.logCacheMu.Lock()
	if m.logParsedFiles == nil {
		m.logParsedFiles = make(map[string]*cachedParsedLogFile)
	}
	m.logParsedFiles[df.absPath] = parsed
	m.logCacheMu.Unlock()
	return parsed, nil
}

// QueryLogs filters log lines across active (and optionally archived .gz) files and returns newest first.
func (m *Manager) QueryLogs(req LogQueryRequest) (LogQueryResponse, error) {
	if atomic.LoadInt32(&m.logWorkerActive) == 0 {
		m.SyncSystemLogs()
	}
	configured, _, _, _, _, baseDir, _ := m.resolveLogStorageStateCached()
	discovered := m.discoverLogFilesCached(baseDir, configured)

	limit := req.Limit
	if limit <= 0 || limit > 2000 {
		limit = 300
	}
	minLevel := strings.ToUpper(strings.TrimSpace(req.Level))
	minRank := 0
	if minLevel != "" && minLevel != "ALL" {
		minRank = logLevelRank(minLevel)
	}
	qLower := strings.ToLower(strings.TrimSpace(req.Query))
	if len(qLower) > 8192 {
		qLower = qLower[:8192]
	}
	catFilter := strings.TrimSpace(req.Category)
	if catFilter == "all" {
		catFilter = ""
	}
	srcFilter := strings.TrimSpace(req.Source)

	sort.Slice(discovered, func(i, j int) bool {
		return discovered[i].modTime.After(discovered[j].modTime)
	})

	sourceSet := make(map[string]LogSourceMeta, len(discovered))
	for _, df := range discovered {
		if _, exists := sourceSet[df.info.Source]; !exists {
			sourceSet[df.info.Source] = classifyLogSourceMeta(df.info.Category, df.info.Source)
		}
	}
	sources := make([]string, 0, len(sourceSet))
	sourceGroups := make([]LogSourceMeta, 0, len(sourceSet))
	for s := range sourceSet {
		sources = append(sources, s)
	}
	sort.Strings(sources)
	for _, s := range sources {
		sourceGroups = append(sourceGroups, sourceSet[s])
	}

	isMirrorVMFile := func(df discoveredLogFile) bool {
		if srcFilter != "" {
			return false
		}
		if df.info.Category != LogCategoryVMs {
			return false
		}
		s := df.info.Source
		return strings.HasPrefix(s, "vm-") && s != "vm-manager" && s != "vm-tasks"
	}

	matched := make([]LogCenterEntry, 0)
	total := 0

	// Fast cached path: active files without substring search and within cached tail window.
	if qLower == "" && !req.IncludeArchived && limit <= cachedTailMaxEntries {
		for _, df := range discovered {
			if df.info.Compressed || isMirrorVMFile(df) {
				continue
			}
			if !matchesLogCategory(catFilter, df.info.Category) {
				continue
			}
			if srcFilter != "" && df.info.Source != srcFilter {
				continue
			}
			cf, err := m.getOrLoadParsedLogFile(df)
			if err != nil {
				continue
			}
			total += cf.countFromRank(minRank)
			collected := 0
			for i := len(cf.tail) - 1; i >= 0 && collected < limit; i-- {
				e := cf.tail[i]
				if minRank > 0 && logLevelRank(e.Level) < minRank {
					continue
				}
				matched = append(matched, e)
				collected++
			}
		}

		sort.SliceStable(matched, func(i, j int) bool {
			return matched[i].Timestamp > matched[j].Timestamp
		})
		if len(matched) > limit {
			matched = matched[:limit]
		}
		return LogQueryResponse{
			Entries:      matched,
			Total:        total,
			Sources:      sources,
			SourceGroups: sourceGroups,
		}, nil
	}

	// Full / archive / substring search path with pre-filtering before redaction.
	for _, df := range discovered {
		if df.info.Compressed && !req.IncludeArchived {
			continue
		}
		if isMirrorVMFile(df) {
			continue
		}
		if !matchesLogCategory(catFilter, df.info.Category) {
			continue
		}
		if srcFilter != "" && df.info.Source != srcFilter {
			continue
		}
		entries, fileTotal, err := querySingleLogFileFiltered(df.absPath, df.info.RelPath, df.info.Category, df.info.Source, df.info.Compressed, minRank, qLower, limit)
		if err != nil {
			continue
		}
		total += fileTotal
		matched = append(matched, entries...)
	}

	sort.SliceStable(matched, func(i, j int) bool {
		return matched[i].Timestamp > matched[j].Timestamp
	})
	if len(matched) > limit {
		matched = matched[:limit]
	}

	return LogQueryResponse{
		Entries:      matched,
		Total:        total,
		Sources:      sources,
		SourceGroups: sourceGroups,
	}, nil
}

func matchesLogCategory(catFilter, fileCat string) bool {
	if catFilter == "" {
		return true
	}
	if catFilter == LogCategoryServices {
		return fileCat == LogCategoryServices || fileCat == LogCategorySystem || fileCat == LogCategoryStorage
	}
	return fileCat == catFilter
}

func classifyLogSourceMeta(category, source string) LogSourceMeta {
	meta := LogSourceMeta{
		Source:   source,
		Category: category,
		Group:    category,
	}
	switch category {
	case LogCategoryVMs:
		if source == "vm" || source == "puqnas-vm" || source == "vm-manager" || source == "vm-tasks" {
			meta.Group = "vmm_core"
		} else {
			meta.Group = "vmm_guests"
		}
	case LogCategoryDocker:
		if source == "container-manager" || source == "dockerd" || source == "containerd" {
			meta.Group = "cm_core"
		} else {
			meta.Group = "cm_containers"
		}
	case LogCategoryApps:
		if source == "apps" || source == "app-center" {
			meta.Group = "apps_core"
		} else {
			meta.Group = "apps_packages"
		}
	case LogCategoryStorage:
		meta.Group = "storage"
	case LogCategoryAudit:
		meta.Group = "audit"
	default:
		meta.Group = "system"
	}
	return meta
}

func querySingleLogFileFiltered(absPath, relPath, category, source string, compressed bool, minRank int, qLower string, maxKeep int) ([]LogCenterEntry, int, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = f.Close() }()

	var r io.Reader = f
	if compressed {
		gzr, gErr := gzip.NewReader(f)
		if gErr != nil {
			return nil, 0, gErr
		}
		defer func() { _ = gzr.Close() }()
		r = io.LimitReader(gzr, maxCompressedReadCap)
	} else {
		if st, sErr := f.Stat(); sErr == nil && st.Size() > activeLogWindowBytes {
			_, _ = f.Seek(st.Size()-activeLogWindowBytes, io.SeekStart)
			br := bufio.NewReader(f)
			_, _ = br.ReadString('\n') // discard partial first line
			r = br
		}
	}

	catLower := strings.ToLower(category)
	srcLower := strings.ToLower(source)
	sourceOrCatMatches := qLower != "" && (strings.Contains(srcLower, qLower) || strings.Contains(catLower, qLower))

	var allMatched []LogCenterEntry
	total := 0
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 512*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if qLower != "" && !sourceOrCatMatches && !strings.Contains(strings.ToLower(line), qLower) {
			continue
		}
		e := parseNormalizedLogLine(line, relPath, category, source)
		if minRank > 0 && logLevelRank(e.Level) < minRank {
			continue
		}
		if qLower != "" {
			hay := strings.ToLower(e.Message + " " + e.Source + " " + e.Category)
			if !strings.Contains(hay, qLower) {
				continue
			}
		}
		total++
		allMatched = append(allMatched, e)
	}

	if maxKeep > 0 && len(allMatched) > maxKeep {
		allMatched = allMatched[len(allMatched)-maxKeep:]
	}
	// Reverse so newest lines in this file come first.
	for i, j := 0, len(allMatched)-1; i < j; i, j = i+1, j-1 {
		allMatched[i], allMatched[j] = allMatched[j], allMatched[i]
	}
	return allMatched, total, nil
}

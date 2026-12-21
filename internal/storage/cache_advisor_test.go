// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCacheAdvisorBucketAggregationAndPruning(t *testing.T) {
	now := time.Date(2026, 12, 21, 14, 30, 0, 0, time.UTC)
	st := CacheAdvisorStore{
		WindowDays: 7,
		Buckets: []CacheAdvisorBucket{
			{HourUnix: now.Add(-35 * 24 * time.Hour).Truncate(time.Hour).Unix(), ReadBytes: 123},
		},
	}
	appendAdvisorSample(&st, now, advisorIOSample{ReadBytes: 1024, WriteBytes: 512, ReadIOs: 2, WriteIOs: 1})
	appendAdvisorSample(&st, now.Add(10*time.Minute), advisorIOSample{ReadBytes: 2048, WriteBytes: 256, ReadIOs: 3, WriteIOs: 1})

	pruned := pruneAdvisorBuckets(st.Buckets, now)
	if len(pruned) != 1 {
		t.Fatalf("expected 1 pruned bucket, got %d", len(pruned))
	}
	if pruned[0].ReadBytes != 3072 || pruned[0].WriteBytes != 768 || pruned[0].Samples != 2 {
		t.Fatalf("unexpected aggregated bucket: %+v", pruned[0])
	}
}

func TestCacheAdvisorReportStatesAndRecommendations(t *testing.T) {
	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	vol := VolumeRecord{ID: "vol-1", Name: "Volume 1", SizeBytes: 100 << 30}

	// 1. Empty store -> no_details
	emptyRep := buildAdvisorReportFromStore(vol, CacheAdvisorStore{}, 50<<30, 2, 7, now)
	if emptyRep.Status != "no_details" || emptyRep.Confidence != "none" {
		t.Fatalf("expected no_details/none, got %s/%s", emptyRep.Status, emptyRep.Confidence)
	}

	// 2. 8 days of write-heavy buckets -> ready + readwrite + raid5 (3 SSDs)
	var buckets []CacheAdvisorBucket
	for h := 0; h < 24*8; h++ {
		buckets = append(buckets, CacheAdvisorBucket{
			HourUnix:   now.Add(-time.Duration(h) * time.Hour).Unix(),
			ReadBytes:  100 << 20,
			WriteBytes: 200 << 20,
			ReadIOs:    100,
			WriteIOs:   200,
			Samples:    12,
		})
	}
	readyRep := buildAdvisorReportFromStore(vol, CacheAdvisorStore{Buckets: buckets}, 50<<30, 3, 14, now)
	if readyRep.Status != "ready" || readyRep.RecommendedMode != "readwrite" || readyRep.RecommendedRAID != "raid5" {
		t.Fatalf("unexpected ready recommendation: %+v", readyRep)
	}
	if len(readyRep.DailySeries) == 0 {
		t.Fatal("expected non-empty DailySeries")
	}

	csv := ExportCacheAdvisorCSV(&readyRep)
	if !strings.Contains(csv, "vol-1") || !strings.Contains(csv, "date,read_bytes,write_bytes") {
		t.Fatalf("unexpected CSV output:\n%s", csv)
	}
}

func TestCacheAdvisorStorePersistenceOnDataVolume(t *testing.T) {
	volDir := t.TempDir()
	st := CacheAdvisorStore{WindowDays: 14}
	appendAdvisorSample(&st, time.Now().UTC(), advisorIOSample{ReadBytes: 4096, WriteBytes: 1024, ReadIOs: 1, WriteIOs: 1})
	if err := saveCacheAdvisorStore(volDir, st); err != nil {
		t.Fatalf("saveCacheAdvisorStore: %v", err)
	}
	if _, err := os.Stat(filepath.Join(volDir, cacheAdvisorDirName, cacheAdvisorFileName)); err != nil {
		t.Fatalf("expected stats.json on data volume: %v", err)
	}
	loaded := loadCacheAdvisorStore(volDir)
	if loaded.WindowDays != 14 || len(loaded.Buckets) != 1 || loaded.Buckets[0].ReadBytes != 4096 {
		t.Fatalf("unexpected loaded store: %+v", loaded)
	}
}

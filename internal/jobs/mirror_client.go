// SPDX-License-Identifier: GPL-3.0-or-later

package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/puqcloud/puq-nas/internal/svc"
)

var (
	mirrorSocketMu     sync.RWMutex
	customMirrorSocket string
)

// SetMirrorSocketForTest overrides the target jobs UDS path during unit tests.
func SetMirrorSocketForTest(sock string) {
	mirrorSocketMu.Lock()
	customMirrorSocket = strings.TrimSpace(sock)
	mirrorSocketMu.Unlock()
}

func effectiveMirrorSocket() string {
	mirrorSocketMu.RLock()
	s := customMirrorSocket
	mirrorSocketMu.RUnlock()
	if s != "" {
		return s
	}
	return DefaultJobsSocket
}

type mirrorAction struct {
	deleteID string
	job      Job
}

var (
	mirrorWorkerOnce sync.Once
	mirrorCh         chan mirrorAction
)

func ensureMirrorWorker() {
	mirrorWorkerOnce.Do(func() {
		mirrorCh = make(chan mirrorAction, 512)
		go func() {
			for act := range mirrorCh {
				sock := effectiveMirrorSocket()
				if _, err := os.Stat(sock); err != nil {
					continue
				}
				client := svc.SharedUnixHTTPClient(sock, 2*time.Second)
				if act.deleteID != "" {
					req, err := http.NewRequestWithContext(context.Background(), http.MethodDelete, "http://unix/internal/v1/jobs/mirror/"+act.deleteID, nil)
					if err != nil {
						continue
					}
					if res, derr := client.Do(req); derr == nil && res != nil {
						_ = res.Body.Close()
					}
					continue
				}
				raw, err := json.Marshal(act.job)
				if err != nil {
					continue
				}
				req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://unix/internal/v1/jobs/mirror", bytes.NewReader(raw))
				if err != nil {
					continue
				}
				req.Header.Set("Content-Type", "application/json")
				if res, derr := client.Do(req); derr == nil && res != nil {
					_ = res.Body.Close()
				}
			}
		}()
	})
}

// MirrorJob asynchronously mirrors a background task snapshot to puqnas-jobs over UDS
// using a single ordered worker so terminal states are never overwritten by stale progress updates.
func MirrorJob(job Job) {
	job.ID = strings.TrimSpace(job.ID)
	if job.ID == "" {
		return
	}
	sock := effectiveMirrorSocket()
	if _, err := os.Stat(sock); err != nil {
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if job.CreatedAt == "" {
		job.CreatedAt = now
	}
	if job.UpdatedAt == "" {
		job.UpdatedAt = now
	}
	if (job.Status == StatusCompleted || job.Status == StatusFailed || job.Status == StatusCancelled) && job.FinishedAt == "" {
		job.FinishedAt = now
	}
	ensureMirrorWorker()
	isTerminal := job.Status == StatusCompleted || job.Status == StatusFailed || job.Status == StatusCancelled
	if isTerminal {
		mirrorCh <- mirrorAction{job: job}
		return
	}
	select {
	case mirrorCh <- mirrorAction{job: job}:
	default:
	}
}

// DeleteMirroredJob removes a mirrored job from puqnas-jobs using the same ordered worker.
func DeleteMirroredJob(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	if _, err := os.Stat(effectiveMirrorSocket()); err != nil {
		return
	}
	ensureMirrorWorker()
	mirrorCh <- mirrorAction{deleteID: id}
}

// SPDX-License-Identifier: GPL-3.0-or-later

package jobs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Job lifecycle statuses tracked by the queue engine.
const (
	StatusQueued    = "queued"
	StatusRunning   = "running"
	StatusCompleted = "completed"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
)

// Priority levels used to schedule queued background operations.
const (
	PriorityLow    = 1
	PriorityNormal = 5
	PriorityHigh   = 10
)

// Job describes one queued, active, or completed background task across PUQ-NAS services.
type Job struct {
	ID          string         `json:"id"`
	Type        string         `json:"type"`
	Service     string         `json:"service"`
	Target      string         `json:"target"`
	Priority    int            `json:"priority"`
	Status      string         `json:"status"`
	Progress    int            `json:"progress"`
	SpeedBps    int64          `json:"speed_bps"`
	EtaSec      int64          `json:"eta_sec"`
	Cancellable bool           `json:"cancellable"`
	Payload     map[string]any `json:"payload,omitempty"`
	Error       string         `json:"error,omitempty"`
	CreatedAt   string         `json:"created_at"`
	StartedAt   string         `json:"started_at,omitempty"`
	FinishedAt  string         `json:"finished_at,omitempty"`
	UpdatedAt   string         `json:"updated_at"`
}

// EnqueueRequest captures parameters to enqueue a background job.
type EnqueueRequest struct {
	Type        string         `json:"type"`
	Service     string         `json:"service,omitempty"`
	Target      string         `json:"target,omitempty"`
	Priority    int            `json:"priority,omitempty"`
	Cancellable *bool          `json:"cancellable,omitempty"`
	Payload     map[string]any `json:"payload,omitempty"`
}

// ProgressFunc reports live completion percentage, throughput, and ETA while a job executes.
type ProgressFunc func(progress int, speedBps, etaSec int64)

// RunnerFunc executes a single job until completion, error, or context cancellation.
type RunnerFunc func(ctx context.Context, job Job, update ProgressFunc) error

// ErrJobNotFound indicates a missing job identifier.
var ErrJobNotFound = errors.New("job not found")

// ErrNotCancellable indicates an attempt to cancel a non-cancellable active job.
var ErrNotCancellable = errors.New("job is not cancellable")

type jobEntry struct {
	seq             uint64
	job             Job
	cancelRequested bool
	cancel          context.CancelFunc
}

// Queue manages prioritized background execution with per-target mutual exclusion and deduplication.
type Queue struct {
	mu            sync.Mutex
	maxConcurrent int
	maxHistory    int
	runner        RunnerFunc
	onEvent       func(eventType string, payload any)

	seq           uint64
	queued        []*jobEntry
	running       map[string]*jobEntry
	activeTargets map[string]string
	byID          map[string]*jobEntry
	history       []Job

	closed bool
	wakeCh chan struct{}
	stopCh chan struct{}
	wg     sync.WaitGroup
}

// NewQueue starts a background Queue scheduler with bounded concurrency and per-target locks.
func NewQueue(maxConcurrent int, runner RunnerFunc, onEvent func(eventType string, payload any)) *Queue {
	if maxConcurrent <= 0 {
		maxConcurrent = 4
	}
	q := &Queue{
		maxConcurrent: maxConcurrent,
		maxHistory:    200,
		runner:        runner,
		onEvent:       onEvent,
		running:       make(map[string]*jobEntry),
		activeTargets: make(map[string]string),
		byID:          make(map[string]*jobEntry),
		wakeCh:        make(chan struct{}, 1),
		stopCh:        make(chan struct{}),
	}
	q.wg.Add(1)
	go q.schedulerLoop()
	return q
}

func cloneJob(j Job) Job {
	if j.Payload != nil {
		j.Payload = maps.Clone(j.Payload)
	}
	return j
}

// Enqueue adds a job or returns an existing active (queued/running) job with the same (type, target).
func (q *Queue) Enqueue(req EnqueueRequest) (Job, bool, error) {
	reqType := strings.TrimSpace(req.Type)
	if reqType == "" {
		return Job{}, false, errors.New("job type is required")
	}
	service := strings.TrimSpace(req.Service)
	if service == "" {
		service = "storage"
	}
	target := strings.TrimSpace(req.Target)
	if target == "" {
		target = "global"
	}
	priority := req.Priority
	if priority <= 0 {
		priority = PriorityNormal
	}
	cancellable := true
	if req.Cancellable != nil {
		cancellable = *req.Cancellable
	}

	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return Job{}, false, errors.New("job queue is shutting down")
	}

	for _, ent := range q.running {
		if ent.job.Type == reqType && ent.job.Target == target {
			existing := cloneJob(ent.job)
			q.mu.Unlock()
			return existing, true, nil
		}
	}
	for _, ent := range q.queued {
		if ent.job.Type == reqType && ent.job.Target == target {
			existing := cloneJob(ent.job)
			q.mu.Unlock()
			return existing, true, nil
		}
	}

	q.seq++
	now := time.Now().UTC().Format(time.RFC3339)
	j := Job{
		ID:          fmt.Sprintf("job-%06d", q.seq),
		Type:        reqType,
		Service:     service,
		Target:      target,
		Priority:    priority,
		Status:      StatusQueued,
		Progress:    0,
		Cancellable: cancellable,
		Payload:     maps.Clone(req.Payload),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	ent := &jobEntry{seq: q.seq, job: j}
	q.queued = append(q.queued, ent)
	sort.SliceStable(q.queued, func(i, j int) bool {
		if q.queued[i].job.Priority == q.queued[j].job.Priority {
			return q.queued[i].seq < q.queued[j].seq
		}
		return q.queued[i].job.Priority > q.queued[j].job.Priority
	})
	q.byID[j.ID] = ent
	snap := cloneJob(j)
	onEvent := q.onEvent
	q.mu.Unlock()

	if onEvent != nil {
		onEvent("job.updated", snap)
	}
	q.signalWake()
	return snap, false, nil
}

// Cancel cancels a queued or running job when cancellable.
func (q *Queue) Cancel(id string) (Job, error) {
	id = strings.TrimSpace(id)
	q.mu.Lock()
	ent, ok := q.byID[id]
	if !ok {
		q.mu.Unlock()
		return Job{}, fmt.Errorf("%w: %s", ErrJobNotFound, id)
	}

	if ent.job.Status == StatusQueued {
		idx := slices.Index(q.queued, ent)
		if idx >= 0 {
			q.queued = append(q.queued[:idx], q.queued[idx+1:]...)
		}
		now := time.Now().UTC().Format(time.RFC3339)
		ent.job.Status = StatusCancelled
		ent.job.FinishedAt = now
		ent.job.UpdatedAt = now
		snap := cloneJob(ent.job)
		q.appendHistoryLocked(snap)
		onEvent := q.onEvent
		q.mu.Unlock()
		if onEvent != nil {
			onEvent("job.updated", snap)
		}
		return snap, nil
	}

	if ent.job.Status == StatusRunning {
		if !ent.job.Cancellable {
			snap := cloneJob(ent.job)
			q.mu.Unlock()
			return snap, fmt.Errorf("%w: %s", ErrNotCancellable, id)
		}
		ent.cancelRequested = true
		cancelFn := ent.cancel
		snap := cloneJob(ent.job)
		q.mu.Unlock()
		if cancelFn != nil {
			cancelFn()
		}
		return snap, nil
	}

	snap := cloneJob(ent.job)
	q.mu.Unlock()
	return snap, nil
}

// List returns jobs ordered with running first, then queued, then recent finished history.
func (q *Queue) List(statusFilter string) []Job {
	filter := strings.ToLower(strings.TrimSpace(statusFilter))
	q.mu.Lock()
	defer q.mu.Unlock()

	out := make([]Job, 0, len(q.running)+len(q.queued)+len(q.history))
	for _, ent := range q.running {
		if filter == "" || ent.job.Status == filter {
			out = append(out, cloneJob(ent.job))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })

	for _, ent := range q.queued {
		if filter == "" || ent.job.Status == filter {
			out = append(out, cloneJob(ent.job))
		}
	}
	for i := len(q.history) - 1; i >= 0; i-- {
		h := q.history[i]
		if filter == "" || h.Status == filter {
			out = append(out, cloneJob(h))
		}
	}
	return out
}

// Get returns a snapshot of a single job by identifier.
func (q *Queue) Get(id string) (Job, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	ent, ok := q.byID[id]
	if ok {
		return cloneJob(ent.job), true
	}
	for _, h := range q.history {
		if h.ID == id {
			return cloneJob(h), true
		}
	}
	return Job{}, false
}

// Active returns all currently queued and running jobs.
func (q *Queue) Active() []Job {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]Job, 0, len(q.running)+len(q.queued))
	for _, ent := range q.running {
		out = append(out, cloneJob(ent.job))
	}
	for _, ent := range q.queued {
		out = append(out, cloneJob(ent.job))
	}
	return out
}

// Counts returns current (queued, running) counts for health telemetry.
func (q *Queue) Counts() (queued int, running int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.queued), len(q.running)
}

// Close cancels queued/running jobs and waits for active workers to exit.
func (q *Queue) Close() {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	q.closed = true
	now := time.Now().UTC().Format(time.RFC3339)
	for _, ent := range q.queued {
		ent.job.Status = StatusCancelled
		ent.job.FinishedAt = now
		ent.job.UpdatedAt = now
		q.appendHistoryLocked(cloneJob(ent.job))
	}
	q.queued = nil
	cancels := make([]context.CancelFunc, 0, len(q.running))
	for _, ent := range q.running {
		ent.cancelRequested = true
		if ent.cancel != nil {
			cancels = append(cancels, ent.cancel)
		}
	}
	close(q.stopCh)
	q.mu.Unlock()

	for _, fn := range cancels {
		fn()
	}
	q.wg.Wait()
}

func (q *Queue) appendHistoryLocked(j Job) {
	q.history = append(q.history, j)
	if len(q.history) > q.maxHistory {
		evicted := q.history[0]
		q.history = q.history[1:]
		if ent, ok := q.byID[evicted.ID]; ok && (ent.job.Status == StatusCompleted || ent.job.Status == StatusFailed || ent.job.Status == StatusCancelled) {
			delete(q.byID, evicted.ID)
		}
	}
}

func (q *Queue) signalWake() {
	select {
	case q.wakeCh <- struct{}{}:
	default:
	}
}

func (q *Queue) schedulerLoop() {
	defer q.wg.Done()
	for {
		q.dispatchReady()
		select {
		case <-q.stopCh:
			return
		case <-q.wakeCh:
		}
	}
}

func (q *Queue) dispatchReady() {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}

	type launched struct {
		ent *jobEntry
		ctx context.Context
		job Job
	}
	var batch []launched

	for len(q.running)+len(batch) < q.maxConcurrent {
		pickedIdx := -1
		for idx, ent := range q.queued {
			if _, busy := q.activeTargets[ent.job.Target]; !busy {
				pickedIdx = idx
				break
			}
		}
		if pickedIdx < 0 {
			break
		}
		ent := q.queued[pickedIdx]
		q.queued = append(q.queued[:pickedIdx], q.queued[pickedIdx+1:]...)

		ctx, cancel := context.WithCancel(context.Background())
		now := time.Now().UTC().Format(time.RFC3339)
		ent.cancel = cancel
		ent.job.Status = StatusRunning
		ent.job.StartedAt = now
		ent.job.UpdatedAt = now
		q.running[ent.job.ID] = ent
		q.activeTargets[ent.job.Target] = ent.job.ID
		batch = append(batch, launched{ent: ent, ctx: ctx, job: cloneJob(ent.job)})
	}

	onEvent := q.onEvent
	runner := q.runner
	q.mu.Unlock()

	for _, item := range batch {
		if onEvent != nil {
			onEvent("job.updated", item.job)
		}
		q.wg.Add(1)
		go q.executeJob(item.ctx, item.ent, runner)
	}
}

func (q *Queue) executeJob(ctx context.Context, ent *jobEntry, runner RunnerFunc) {
	defer q.wg.Done()

	progressFn := func(progress int, speedBps, etaSec int64) {
		if progress < 0 {
			progress = 0
		}
		if progress > 100 {
			progress = 100
		}
		q.mu.Lock()
		ent.job.Progress = progress
		ent.job.SpeedBps = speedBps
		ent.job.EtaSec = etaSec
		ent.job.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		snap := cloneJob(ent.job)
		onEvent := q.onEvent
		q.mu.Unlock()
		if onEvent != nil {
			onEvent("job.progress", snap)
		}
	}

	var runErr error
	if runner != nil {
		q.mu.Lock()
		jobSnap := cloneJob(ent.job)
		q.mu.Unlock()
		runErr = runner(ctx, jobSnap, progressFn)
	}

	q.mu.Lock()
	if ent.cancel != nil {
		ent.cancel()
	}
	delete(q.running, ent.job.ID)
	delete(q.activeTargets, ent.job.Target)

	now := time.Now().UTC().Format(time.RFC3339)
	ent.job.FinishedAt = now
	ent.job.UpdatedAt = now

	switch {
	case ent.cancelRequested || errors.Is(runErr, context.Canceled):
		ent.job.Status = StatusCancelled
		if runErr != nil && !errors.Is(runErr, context.Canceled) {
			ent.job.Error = runErr.Error()
		}
	case runErr != nil:
		ent.job.Status = StatusFailed
		ent.job.Error = runErr.Error()
	default:
		ent.job.Status = StatusCompleted
		ent.job.Progress = 100
		ent.job.EtaSec = 0
	}
	snap := cloneJob(ent.job)
	q.appendHistoryLocked(snap)
	onEvent := q.onEvent
	q.mu.Unlock()

	if onEvent != nil {
		onEvent("job.updated", snap)
	}
	q.signalWake()
}

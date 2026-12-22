package httpengine

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	defaultQueueBuffer = 128
	maxQueueWorkers    = 16
)

func (e *Engine) ensureQueue(name string, workers int) *queue {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "default"
	}
	if workers <= 0 {
		workers = 1
	}
	if workers > maxQueueWorkers {
		workers = maxQueueWorkers
	}
	e.queuesMu.Lock()
	defer e.queuesMu.Unlock()
	if q, ok := e.queues[name]; ok {
		return q
	}
	q := &queue{
		name:    name,
		ch:      make(chan *Job, defaultQueueBuffer),
		workers: workers,
		engine:  e,
	}
	e.queues[name] = q
	q.started = true
	for i := 0; i < workers; i++ {
		go q.worker()
	}
	return q
}

// EnsureQueue creates a named queue with the requested worker count. Existing
// queues keep their worker count.
func (e *Engine) EnsureQueue(name string, workers int) QueueStats {
	if e == nil {
		e = Default
	}
	q := e.ensureQueue(name, workers)
	return q.stats()
}

func (q *queue) worker() {
	for job := range q.ch {
		q.mu.Lock()
		q.active++
		q.mu.Unlock()

		q.engine.jobsMu.Lock()
		job.Status = "running"
		job.StartedAt = time.Now().UnixMilli()
		q.engine.jobsMu.Unlock()

		resp := q.engine.Do(context.Background(), job.Request)

		q.engine.jobsMu.Lock()
		job.Response = &resp
		job.FinishedAt = time.Now().UnixMilli()
		if resp.OK {
			job.Status = "done"
		} else {
			job.Status = "failed"
		}
		q.engine.jobsMu.Unlock()

		q.mu.Lock()
		q.active--
		if resp.OK {
			q.completed++
		} else {
			q.failed++
		}
		q.mu.Unlock()
	}
}

func (q *queue) stats() QueueStats {
	q.mu.Lock()
	defer q.mu.Unlock()
	return QueueStats{
		Name:      q.name,
		Depth:     len(q.ch),
		Active:    q.active,
		Workers:   q.workers,
		Completed: q.completed,
		Failed:    q.failed,
	}
}

// Enqueue validates a request and submits it to a named queue asynchronously.
func (e *Engine) Enqueue(queueName string, req Request) (Job, error) {
	if e == nil {
		e = Default
	}
	if err := Validate(&req); err != nil {
		return Job{}, err
	}
	q := e.ensureQueue(queueName, 1)
	e.jobsMu.Lock()
	e.nextJob++
	id := fmt.Sprintf("job-%d", e.nextJob)
	job := &Job{
		ID:        id,
		Queue:     q.name,
		Status:    "queued",
		CreatedAt: time.Now().UnixMilli(),
		Request:   req,
	}
	e.jobs[id] = job
	e.jobOrder = append(e.jobOrder, id)
	if len(e.jobOrder) > maxJobHistory {
		old := e.jobOrder[0]
		e.jobOrder = e.jobOrder[1:]
		delete(e.jobs, old)
	}
	out := cloneJob(job)
	e.jobsMu.Unlock()

	select {
	case q.ch <- job:
	default:
		e.jobsMu.Lock()
		job.Status = "failed"
		job.Error = "queue is full"
		job.FinishedAt = time.Now().UnixMilli()
		e.jobsMu.Unlock()
		return cloneJob(job), fmt.Errorf("queue %q is full", q.name)
	}
	return out, nil
}

func cloneJob(j *Job) Job {
	out := *j
	if j.Response != nil {
		resp := *j.Response
		out.Response = &resp
	}
	return out
}

// Job returns a snapshot of a queued job.
func (e *Engine) Job(id string) (Job, bool) {
	if e == nil {
		e = Default
	}
	e.jobsMu.Lock()
	defer e.jobsMu.Unlock()
	j, ok := e.jobs[id]
	if !ok {
		return Job{}, false
	}
	return cloneJob(j), true
}

// Jobs returns up to limit jobs, newest first. limit <= 0 returns all (max 200).
func (e *Engine) Jobs(limit int) []Job {
	if e == nil {
		e = Default
	}
	e.jobsMu.Lock()
	defer e.jobsMu.Unlock()
	if limit <= 0 || limit > len(e.jobOrder) {
		limit = len(e.jobOrder)
	}
	out := make([]Job, 0, limit)
	for i := len(e.jobOrder) - 1; i >= 0 && len(out) < limit; i-- {
		if j, ok := e.jobs[e.jobOrder[i]]; ok {
			out = append(out, cloneJob(j))
		}
	}
	return out
}

// QueueStats returns statistics for all queues sorted by name.
func (e *Engine) QueueStats() []QueueStats {
	if e == nil {
		e = Default
	}
	e.queuesMu.Lock()
	qs := make([]*queue, 0, len(e.queues))
	for _, q := range e.queues {
		qs = append(qs, q)
	}
	e.queuesMu.Unlock()
	out := make([]QueueStats, 0, len(qs))
	for _, q := range qs {
		out = append(out, q.stats())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (e *Engine) jobOrderSnapshot() []string {
	e.jobsMu.Lock()
	defer e.jobsMu.Unlock()
	out := make([]string, len(e.jobOrder))
	copy(out, e.jobOrder)
	return out
}

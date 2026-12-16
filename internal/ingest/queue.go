package ingest

import (
	"context"
	"log/slog"
	"sync"
)

// Job is one unit of work (usually an investigation).
type Job func(ctx context.Context)

// Queue is a bounded job queue with a fixed-size worker pool. When the
// queue is full, Enqueue returns false — the caller decides whether to
// log, drop, or retry.
type Queue struct {
	jobs    chan Job
	workers int
	wg      sync.WaitGroup
	mu      sync.Mutex
	closed  bool
}

func NewQueue(workers, capacity int) *Queue {
	if workers <= 0 {
		workers = 3
	}
	if capacity <= 0 {
		capacity = 100
	}
	q := &Queue{
		jobs:    make(chan Job, capacity),
		workers: workers,
	}
	for i := 0; i < workers; i++ {
		q.wg.Add(1)
		go q.worker(i)
	}
	return q
}

// Enqueue adds a job. Non-blocking: returns false if the queue is full
// or closed.
func (q *Queue) Enqueue(job Job) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return false
	}
	select {
	case q.jobs <- job:
		return true
	default:
		return false
	}
}

func (q *Queue) worker(id int) {
	defer q.wg.Done()
	for job := range q.jobs {
		func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("ingest: worker panic recovered",
						"worker", id, "panic", r)
				}
			}()
			job(context.Background())
		}()
	}
}

// Close stops accepting jobs, waits for in-flight jobs to finish, and
// returns when done or when ctx is cancelled.
func (q *Queue) Close(ctx context.Context) error {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return nil
	}
	q.closed = true
	q.mu.Unlock()

	close(q.jobs)

	done := make(chan struct{})
	go func() {
		q.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
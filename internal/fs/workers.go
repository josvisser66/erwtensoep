package fs

import (
	"context"
	"fmt"
)

// A worker can hold a full input block plus its compressed representation.
const MaxWorkers = 64

func ValidateWorkers(n int) error {
	if n < 1 || n > MaxWorkers {
		return fmt.Errorf("workers must be between 1 and %d", MaxWorkers)
	}
	return nil
}

// Only run executes on a worker. The submitting goroutine applies results in
// input order, so index changes and progress callbacks never run concurrently.
// A full window waits for the oldest job before the producer reads more data.
type workQueue struct {
	ctx     context.Context
	pending chan workResult
}

type workResult struct {
	done  chan error
	apply func() error
}

func newWorkQueue(o *Options) *workQueue {
	q := &workQueue{ctx: o.ctx()}
	if o.Workers > 1 {
		q.pending = make(chan workResult, o.Workers)
	}
	return q
}

func (q *workQueue) submit(run, apply func() error) error {
	if q.pending == nil {
		if err := run(); err != nil {
			return err
		}
		if err := q.ctx.Err(); err != nil {
			return err
		}
		return apply()
	}
	job := workResult{make(chan error, 1), apply}
	q.pending <- job
	go func() { job.done <- run() }()
	if len(q.pending) == cap(q.pending) {
		return q.next()
	}
	return nil
}

func (q *workQueue) next() error {
	job := <-q.pending
	if err := <-job.done; err != nil {
		return err
	}
	if err := q.ctx.Err(); err != nil {
		return err
	}
	return job.apply()
}

func (q *workQueue) flush() error {
	for len(q.pending) > 0 {
		if err := q.next(); err != nil {
			return err
		}
	}
	return q.ctx.Err()
}

// Always defer wait before submitting work. On early exit, storage must be
// quiescent before rollback can delete keys or release the writer lock.
func (q *workQueue) wait() {
	for len(q.pending) > 0 {
		job := <-q.pending
		<-job.done
	}
}

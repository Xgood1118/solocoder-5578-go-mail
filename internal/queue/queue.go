package queue

import (
	"fmt"
	"sort"
	"sync"
	"time"

	"go-mail/internal/metrics"
	"go-mail/internal/models"
)

type Queue struct {
	pending []*models.SendTask
	dlq     []*models.SendTask
	mu      sync.Mutex
	cond    *sync.Cond
	metrics *metrics.Store
}

func NewQueue(ms *metrics.Store) *Queue {
	q := &Queue{
		pending: make([]*models.SendTask, 0),
		dlq:     make([]*models.SendTask, 0),
		metrics: ms,
	}
	q.cond = sync.NewCond(&q.mu)
	return q
}

func (q *Queue) updateMetrics() {
	if q.metrics != nil {
		q.metrics.SetQueueLength(len(q.pending))
		q.metrics.SetDLQLength(len(q.dlq))
	}
}

func (q *Queue) Enqueue(task *models.SendTask) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pending = append(q.pending, task)
	q.updateMetrics()
	q.cond.Broadcast()
}

func (q *Queue) Dequeue(timeout time.Duration) (*models.SendTask, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()

	if len(q.pending) == 0 {
		if timeout <= 0 {
			return nil, false
		}
		timer := time.AfterFunc(timeout, func() {
			q.mu.Lock()
			q.cond.Broadcast()
			q.mu.Unlock()
		})
		for len(q.pending) == 0 {
			q.cond.Wait()
			if !timer.Stop() {
				return nil, false
			}
		}
	}

	task := q.pending[0]
	q.pending = q.pending[1:]
	q.updateMetrics()
	return task, true
}

func (q *Queue) PeekAll() []*models.SendTask {
	q.mu.Lock()
	defer q.mu.Unlock()
	result := make([]*models.SendTask, len(q.pending))
	copy(result, q.pending)
	return result
}

func (q *Queue) FindByID(id string) (*models.SendTask, int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i, task := range q.pending {
		if task.ID == id {
			return task, i
		}
	}
	return nil, -1
}

func (q *Queue) Cancel(id string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i, task := range q.pending {
		if task.ID == id {
			q.pending = append(q.pending[:i], q.pending[i+1:]...)
			q.updateMetrics()
			return nil
		}
	}
	return fmt.Errorf("task %s not found", id)
}

func (q *Queue) MoveToDLQ(task *models.SendTask) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i, t := range q.pending {
		if t.ID == task.ID {
			q.pending = append(q.pending[:i], q.pending[i+1:]...)
			break
		}
	}
	q.dlq = append(q.dlq, task)
	q.updateMetrics()
}

func (q *Queue) DLQ() []*models.SendTask {
	q.mu.Lock()
	defer q.mu.Unlock()
	result := make([]*models.SendTask, len(q.dlq))
	copy(result, q.dlq)
	return result
}

func (q *Queue) UpdateStatus(task *models.SendTask, status, errMsg string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, t := range q.pending {
		if t.ID == task.ID {
			t.Status = status
			t.LastError = errMsg
			t.UpdatedAt = time.Now()
			return
		}
	}
	for _, t := range q.dlq {
		if t.ID == task.ID {
			t.Status = status
			t.LastError = errMsg
			t.UpdatedAt = time.Now()
			return
		}
	}
	task.Status = status
	task.LastError = errMsg
	task.UpdatedAt = time.Now()
}

func (q *Queue) Reschedule(task *models.SendTask, nextAt time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()

	for i, t := range q.pending {
		if t.ID == task.ID {
			q.pending = append(q.pending[:i], q.pending[i+1:]...)
			break
		}
	}

	nextAtCopy := nextAt
	task.NextRetryAt = &nextAtCopy
	task.UpdatedAt = time.Now()

	idx := sort.Search(len(q.pending), func(i int) bool {
		other := q.pending[i].NextRetryAt
		if other == nil {
			return true
		}
		return other.After(nextAt)
	})

	q.pending = append(q.pending, nil)
	copy(q.pending[idx+1:], q.pending[idx:])
	q.pending[idx] = task

	q.updateMetrics()
	q.cond.Broadcast()
}

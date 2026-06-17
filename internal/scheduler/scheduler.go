package scheduler

import (
	"fmt"
	"sync"
	"time"

	"github.com/go-co-op/gocron/v2"
)

type Scheduler struct {
	sched gocron.Scheduler
	jobs  map[string]gocron.Job
	mu    sync.Mutex
}

func NewScheduler() *Scheduler {
	s, err := gocron.NewScheduler()
	if err != nil {
		panic(fmt.Sprintf("failed to create scheduler: %v", err))
	}
	return &Scheduler{
		sched: s,
		jobs:  make(map[string]gocron.Job),
	}
}

func (sc *Scheduler) Start() error {
	sc.sched.Start()
	return nil
}

func (sc *Scheduler) Stop() error {
	return sc.sched.Shutdown()
}

func (sc *Scheduler) AddJob(name string, intervalSec int, task func()) error {
	sc.mu.Lock()
	defer sc.mu.Unlock()

	if _, exists := sc.jobs[name]; exists {
		return fmt.Errorf("job %s already exists", name)
	}

	job, err := sc.sched.NewJob(
		gocron.DurationJob(time.Duration(intervalSec)*time.Second),
		gocron.NewTask(task),
	)
	if err != nil {
		return fmt.Errorf("failed to create job %s: %w", name, err)
	}

	sc.jobs[name] = job
	return nil
}

func (sc *Scheduler) RemoveJob(name string) error {
	sc.mu.Lock()
	defer sc.mu.Unlock()

	job, exists := sc.jobs[name]
	if !exists {
		return fmt.Errorf("job %s not found", name)
	}

	if err := sc.sched.RemoveJob(job.ID()); err != nil {
		return fmt.Errorf("failed to remove job %s: %w", name, err)
	}

	delete(sc.jobs, name)
	return nil
}

func (sc *Scheduler) AddOneShot(delay time.Duration, task func()) error {
	_, err := sc.sched.NewJob(
		gocron.OneTimeJob(gocron.OneTimeJobStartDateTime(time.Now().Add(delay))),
		gocron.NewTask(task),
	)
	if err != nil {
		return fmt.Errorf("failed to create one-shot job: %w", err)
	}
	return nil
}

func (sc *Scheduler) ExponentialBackoffDelay(retryCount int) time.Duration {
	switch retryCount {
	case 0:
		return 1 * time.Minute
	case 1:
		return 5 * time.Minute
	case 2:
		return 15 * time.Minute
	default:
		return 15 * time.Minute
	}
}

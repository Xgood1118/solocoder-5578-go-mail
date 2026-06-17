package workers

import (
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"go-mail/internal/cache"
	"go-mail/internal/config"
	"go-mail/internal/metrics"
	"go-mail/internal/models"
	"go-mail/internal/queue"
	"go-mail/internal/scheduler"
	"go-mail/internal/smtpclient"
)

type SenderPool struct {
	q           *queue.Queue
	sched       *scheduler.Scheduler
	metrics     *metrics.Store
	cache       *cache.Manager
	smtpClients map[string]*smtpclient.Client
	mu          sync.RWMutex
	stopChan    chan struct{}
	wg          sync.WaitGroup
	workerCount int
}

func NewSenderPool(q *queue.Queue, s *scheduler.Scheduler, ms *metrics.Store, cacheMgr *cache.Manager, workerCount int) *SenderPool {
	if workerCount <= 0 {
		workerCount = 1
	}
	return &SenderPool{
		q:           q,
		sched:       s,
		metrics:     ms,
		cache:       cacheMgr,
		smtpClients: make(map[string]*smtpclient.Client),
		stopChan:    make(chan struct{}),
		workerCount: workerCount,
	}
}

func (p *SenderPool) Start() {
	slog.Info("[sender-pool] starting workers", "count", p.workerCount)
	for i := 0; i < p.workerCount; i++ {
		p.wg.Add(1)
		go p.sendWorker(i)
	}
}

func (p *SenderPool) Stop() {
	slog.Info("[sender-pool] stopping workers")
	close(p.stopChan)
	p.wg.Wait()

	p.mu.Lock()
	for id, cli := range p.smtpClients {
		if err := cli.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "[sender-pool] close smtp client %s: %v\n", id, err)
		}
		delete(p.smtpClients, id)
	}
	p.mu.Unlock()

	slog.Info("[sender-pool] all workers stopped")
}

func (p *SenderPool) getSmtpClient(accountID string) (*smtpclient.Client, error) {
	p.mu.RLock()
	cli, ok := p.smtpClients[accountID]
	p.mu.RUnlock()
	if ok {
		return cli, nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if cli, ok = p.smtpClients[accountID]; ok {
		return cli, nil
	}

	appCfg := config.GetConfig()
	accCfg, exists := appCfg.Accounts[accountID]
	if !exists {
		return nil, fmt.Errorf("account %s not found in config", accountID)
	}

	password := config.GetAccountPassword(accountID, "smtp")

	cli = smtpclient.NewClient(accCfg, password)
	p.smtpClients[accountID] = cli

	slog.Info("[sender-pool] created smtp client", "account_id", accountID, "host", accCfg.SMTPHost, "port", accCfg.SMTPPort)
	return cli, nil
}

func (p *SenderPool) InvalidateClient(accountID string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if cli, ok := p.smtpClients[accountID]; ok {
		if err := cli.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "[sender-pool] close invalidated smtp client %s: %v\n", accountID, err)
		}
		delete(p.smtpClients, accountID)
		slog.Info("[sender-pool] invalidated smtp client", "account_id", accountID)
	}
}

func (p *SenderPool) sendWorker(id int) {
	defer p.wg.Done()
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[sender-worker-%d] panic recovered: %v\n", id, r)
		}
		slog.Info("[sender-worker] exited", "worker_id", id)
	}()

	slog.Info("[sender-worker] started", "worker_id", id)

	for {
		select {
		case <-p.stopChan:
			return
		default:
		}

		task, ok := p.q.Dequeue(500 * time.Millisecond)
		if !ok {
			continue
		}

		if task.NextRetryAt != nil && task.NextRetryAt.After(time.Now()) {
			delay := time.Until(*task.NextRetryAt)
			slog.Debug("[sender-worker] task not ready, reschedule", "worker_id", id, "task_id", task.ID, "delay", delay)
			p.q.Reschedule(task, *task.NextRetryAt)
			continue
		}

		p.processTask(task)
	}
}

func (p *SenderPool) processTask(task *models.SendTask) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "[sender-pool] processTask panic task=%s: %v\n", task.ID, r)
			task.RetryCount++
			p.metrics.RecordFailure(task.AccountID)
			if task.RetryCount <= 3 {
				delay := p.sched.ExponentialBackoffDelay(task.RetryCount - 1)
				now := time.Now()
				next := now.Add(delay)
				task.NextRetryAt = &next
				task.LastError = fmt.Sprintf("panic: %v", r)
				p.q.UpdateStatus(task, "pending", task.LastError)
				_ = p.sched.AddOneShot(delay, func() { p.q.Reschedule(task, next) })
			} else {
				task.LastError = fmt.Sprintf("panic: %v", r)
				p.q.UpdateStatus(task, "failed", task.LastError)
				p.q.MoveToDLQ(task)
			}
		}
	}()

	p.q.UpdateStatus(task, "sending", "")

	smtpCli, err := p.getSmtpClient(task.AccountID)
	if err != nil {
		slog.Error("[sender-pool] get smtp client failed", "task_id", task.ID, "account_id", task.AccountID, "error", err)
		task.RetryCount++
		p.metrics.RecordFailure(task.AccountID)
		if task.RetryCount <= 3 {
			delay := p.sched.ExponentialBackoffDelay(task.RetryCount - 1)
			now := time.Now()
			next := now.Add(delay)
			task.NextRetryAt = &next
			task.LastError = err.Error()
			p.q.UpdateStatus(task, "pending", err.Error())
			_ = p.sched.AddOneShot(delay, func() { p.q.Reschedule(task, next) })
			slog.Warn("[sender-pool] scheduled retry", "task_id", task.ID, "account_id", task.AccountID, "retry", task.RetryCount, "delay", delay)
		} else {
			task.LastError = err.Error()
			p.q.UpdateStatus(task, "failed", err.Error())
			p.q.MoveToDLQ(task)
			slog.Error("[sender-pool] task moved to DLQ", "task_id", task.ID, "account_id", task.AccountID, "error", err)
		}
		return
	}

	appCfg := config.GetConfig()
	maxSizeMB := appCfg.Server.MaxAttachmentSizeMB

	err = smtpCli.SendMail(task, maxSizeMB)
	if err != nil {
		slog.Error("[sender-pool] send mail failed", "task_id", task.ID, "account_id", task.AccountID, "error", err)
		task.RetryCount++
		p.metrics.RecordFailure(task.AccountID)
		if task.RetryCount <= 3 {
			delay := p.sched.ExponentialBackoffDelay(task.RetryCount - 1)
			now := time.Now()
			next := now.Add(delay)
			task.NextRetryAt = &next
			task.LastError = err.Error()
			p.q.UpdateStatus(task, "pending", err.Error())
			_ = p.sched.AddOneShot(delay, func() { p.q.Reschedule(task, next) })
			slog.Warn("[sender-pool] scheduled retry", "task_id", task.ID, "account_id", task.AccountID, "retry", task.RetryCount, "delay", delay)
		} else {
			task.LastError = err.Error()
			p.q.UpdateStatus(task, "failed", err.Error())
			p.q.MoveToDLQ(task)
			slog.Error("[sender-pool] task moved to DLQ", "task_id", task.ID, "account_id", task.AccountID, "error", err)
		}
		return
	}

	now := time.Now()
	task.SentAt = &now
	p.q.UpdateStatus(task, "sent", "")
	p.metrics.IncSent(task.AccountID)
	p.metrics.ResetFailures(task.AccountID)
	slog.Info("[sender-pool] mail sent successfully", "task_id", task.ID, "account_id", task.AccountID)
}

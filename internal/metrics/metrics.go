package metrics

import (
	"sync"
	"time"

	"go-mail/internal/models"
)

type Store struct {
	data        map[string]*models.AccountMetric
	queueLength int
	dqlLength   int
	mu          sync.RWMutex
}

func NewStore() *Store {
	return &Store{
		data: make(map[string]*models.AccountMetric),
	}
}

func (s *Store) SetAccount(accountID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.data[accountID]; !exists {
		s.data[accountID] = &models.AccountMetric{}
	}
}

func (s *Store) RemoveAccount(accountID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, accountID)
}

func (s *Store) IncSent(accountID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.data[accountID]; ok {
		m.SentCount++
	}
}

func (s *Store) IncReceived(accountID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.data[accountID]; ok {
		m.ReceivedCount++
	}
}

func (s *Store) RecordFailure(accountID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.data[accountID]; ok {
		m.ConsecutiveFailures++
		now := time.Now()
		m.LastFailedAt = &now
	}
}

func (s *Store) ResetFailures(accountID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.data[accountID]; ok {
		m.ConsecutiveFailures = 0
	}
}

func (s *Store) SetQueueLength(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queueLength = n
}

func (s *Store) SetDLQLength(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dqlLength = n
}

func (s *Store) Snapshot() *models.Metrics {
	s.mu.RLock()
	defer s.mu.RUnlock()

	accountMetrics := make(map[string]models.AccountMetric, len(s.data))
	for k, v := range s.data {
		am := models.AccountMetric{
			SentCount:           v.SentCount,
			ReceivedCount:       v.ReceivedCount,
			ConsecutiveFailures: v.ConsecutiveFailures,
		}
		if v.LastFailedAt != nil {
			t := *v.LastFailedAt
			am.LastFailedAt = &t
		}
		accountMetrics[k] = am
	}

	return &models.Metrics{
		AccountMetrics: accountMetrics,
		QueueLength:    s.queueLength,
		DLQLength:      s.dqlLength,
	}
}

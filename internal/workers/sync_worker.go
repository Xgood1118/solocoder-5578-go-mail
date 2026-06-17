package workers

import (
	"bytes"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jhillyerd/enmime"

	"go-mail/internal/cache"
	"go-mail/internal/config"
	"go-mail/internal/imapclient"
	"go-mail/internal/metrics"
	"go-mail/internal/models"
	"go-mail/internal/scheduler"
)

type SyncPool struct {
	clients         map[string]*accountSyncWorker
	mu              sync.RWMutex
	cache           *cache.Manager
	metrics         *metrics.Store
	sched           *scheduler.Scheduler
	downloadBaseURL string
}

type accountSyncWorker struct {
	accountID  string
	imapCli    *imapclient.Client
	stopChan   chan struct{}
	wg         sync.WaitGroup
	pool       *SyncPool
	lastSeenUID map[string]uint32
}

func NewSyncPool(cacheMgr *cache.Manager, ms *metrics.Store, s *scheduler.Scheduler, downloadBaseURL string) *SyncPool {
	return &SyncPool{
		clients:         make(map[string]*accountSyncWorker),
		cache:           cacheMgr,
		metrics:         ms,
		sched:           s,
		downloadBaseURL: strings.TrimRight(downloadBaseURL, "/"),
	}
}

func (p *SyncPool) StartAll() error {
	cfg := config.GetConfig()
	for id, acc := range cfg.Accounts {
		if acc.Enabled {
			if err := p.StartAccount(id); err != nil {
				log.Printf("[sync_pool] start account %s failed: %v", id, err)
			}
		}
	}
	return nil
}

func (p *SyncPool) StopAll() {
	p.mu.RLock()
	ids := make([]string, 0, len(p.clients))
	for id := range p.clients {
		ids = append(ids, id)
	}
	p.mu.RUnlock()

	for _, id := range ids {
		p.StopAccount(id)
	}
}

func (p *SyncPool) StartAccount(accountID string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if w, ok := p.clients[accountID]; ok {
		select {
		case <-w.stopChan:
		default:
			return fmt.Errorf("account %s worker already running", accountID)
		}
	}

	cfg := config.GetConfig()
	accCfg, ok := cfg.Accounts[accountID]
	if !ok {
		return fmt.Errorf("account %s not found in config", accountID)
	}
	if !accCfg.Enabled {
		return fmt.Errorf("account %s is disabled", accountID)
	}

	password := config.GetAccountPassword(accountID, "imap")
	imapCli := imapclient.NewClient(accCfg, password)

	w := &accountSyncWorker{
		accountID:   accountID,
		imapCli:     imapCli,
		stopChan:    make(chan struct{}),
		pool:        p,
		lastSeenUID: make(map[string]uint32),
	}

	p.clients[accountID] = w
	p.metrics.SetAccount(accountID)

	w.wg.Add(1)
	go w.run()

	return nil
}

func (p *SyncPool) StopAccount(accountID string) {
	p.mu.Lock()
	w, ok := p.clients[accountID]
	if !ok {
		p.mu.Unlock()
		return
	}
	delete(p.clients, accountID)
	p.mu.Unlock()

	select {
	case <-w.stopChan:
	default:
		close(w.stopChan)
	}

	w.wg.Wait()

	if w.imapCli != nil {
		_ = w.imapCli.Logout()
	}
}

func (p *SyncPool) RestartAccount(accountID string) {
	p.StopAccount(accountID)
	_ = p.StartAccount(accountID)
}

func (p *SyncPool) Reload() {
	cfg := config.GetConfig()
	shouldRun := make(map[string]bool)
	for id, acc := range cfg.Accounts {
		if acc.Enabled {
			shouldRun[id] = true
		}
	}

	p.mu.RLock()
	running := make(map[string]bool)
	for id := range p.clients {
		running[id] = true
	}
	p.mu.RUnlock()

	for id := range shouldRun {
		if !running[id] {
			if err := p.StartAccount(id); err != nil {
				log.Printf("[sync_pool] reload start account %s failed: %v", id, err)
			}
		}
	}

	for id := range running {
		if !shouldRun[id] {
			p.StopAccount(id)
		}
	}
}

func (w *accountSyncWorker) run() {
	defer w.wg.Done()

	if err := w.imapCli.Connect(); err != nil {
		log.Printf("[sync_worker] account=%s connect failed: %v", w.accountID, err)
		w.pool.metrics.RecordFailure(w.accountID)
		return
	}

	_, err := w.imapCli.ListFolders()
	if err != nil {
		log.Printf("[sync_worker] account=%s list folders failed: %v", w.accountID, err)
	}

	folder := "INBOX"

	onNewMail := func(newUids []uint32) {
		if err := w.syncFolderByUIDs(folder, newUids); err != nil {
			log.Printf("[sync_worker] account=%s folder=%s sync by uids failed: %v", w.accountID, folder, err)
		}
	}

	idleStopChan := make(chan struct{})
	idleDone := make(chan error, 1)
	go func() {
		idleDone <- w.imapCli.Idle(idleStopChan, onNewMail)
	}()

	syncCfg := config.GetConfig()
	intervalSec := syncCfg.Server.SyncIntervalSec
	if intervalSec <= 0 {
		intervalSec = 60
	}
	ticker := time.NewTicker(time.Duration(intervalSec) * time.Second)
	defer ticker.Stop()

	defer func() {
		close(idleStopChan)
		<-idleDone
	}()

	if err := w.syncFolder(folder); err != nil {
		log.Printf("[sync_worker] account=%s folder=%s initial sync failed: %v", w.accountID, folder, err)
	}

	for {
		select {
		case <-w.stopChan:
			return
		case err := <-idleDone:
			if err != nil && strings.Contains(err.Error(), "does not support IDLE") {
				log.Printf("[sync_worker] account=%s IDLE not supported, fallback to poll mode", w.accountID)
				w.runPollLoop(folder)
				return
			}
			if err != nil {
				log.Printf("[sync_worker] account=%s IDLE error: %v, fallback to poll mode", w.accountID, err)
				w.runPollLoop(folder)
				return
			}
			return
		case <-ticker.C:
			if err := w.syncFolder(folder); err != nil {
				log.Printf("[sync_worker] account=%s folder=%s periodic sync failed: %v", w.accountID, folder, err)
			}
		}
	}
}

func (w *accountSyncWorker) runPollLoop(folder string) {
	syncCfg := config.GetConfig()
	intervalSec := syncCfg.Server.SyncIntervalSec
	if intervalSec <= 0 {
		intervalSec = 60
	}
	ticker := time.NewTicker(time.Duration(intervalSec) * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-w.stopChan:
			return
		case <-ticker.C:
			if err := w.syncFolder(folder); err != nil {
				log.Printf("[sync_worker] account=%s folder=%s poll sync failed: %v", w.accountID, folder, err)
			}
		}
	}
}

func (w *accountSyncWorker) syncFolderByUIDs(folder string, uids []uint32) error {
	lastSeen, hasLastSeen := w.lastSeenUID[folder]
	toSync := make([]uint32, 0, len(uids))
	for _, uid := range uids {
		if !hasLastSeen || uid > lastSeen {
			toSync = append(toSync, uid)
		}
	}
	if len(toSync) == 0 {
		return nil
	}
	return w.fetchAndSave(folder, toSync)
}

func (w *accountSyncWorker) syncFolder(folder string) error {
	if err := w.imapCli.SelectFolder(folder, false); err != nil {
		return fmt.Errorf("select folder: %w", err)
	}

	_, total, err := w.imapCli.SearchEmails(nil, nil, false, "", 0, 0)
	if err != nil {
		return fmt.Errorf("search emails: %w", err)
	}

	var allUIDs []uint32
	if total > 0 {
		allUIDs, _, err = w.imapCli.SearchEmails(nil, nil, false, "", int(total), 0)
		if err != nil {
			return fmt.Errorf("search all uids: %w", err)
		}
	}

	var toSync []uint32
	lastSeen, hasLastSeen := w.lastSeenUID[folder]
	if !hasLastSeen {
		if len(allUIDs) > 50 {
			toSync = allUIDs[len(allUIDs)-50:]
		} else {
			toSync = allUIDs
		}
	} else {
		idx := sort.Search(len(allUIDs), func(i int) bool { return allUIDs[i] > lastSeen })
		if idx < len(allUIDs) {
			toSync = allUIDs[idx:]
		}
	}

	if len(toSync) == 0 {
		return nil
	}

	return w.fetchAndSave(folder, toSync)
}

func (w *accountSyncWorker) fetchAndSave(folder string, uids []uint32) error {
	maxUID := w.lastSeenUID[folder]
	hasAny := false

	for _, uid := range uids {
		eml, detail, err := w.imapCli.FetchEmail(uid)
		if err != nil {
			log.Printf("[sync_worker] account=%s folder=%s uid=%d fetch email failed: %v", w.accountID, folder, uid, err)
			continue
		}

		uidStr := strconv.FormatUint(uint64(uid), 10)
		if len(detail.Attachments) > 0 && len(eml) > 0 {
			reader := bytes.NewReader(eml)
			env, parseErr := enmime.ReadEnvelope(reader)
			if parseErr == nil {
				attMap := make(map[string][]byte)
				for _, att := range env.Attachments {
					attMap[att.ContentID] = att.Content
				}
				for _, att := range env.Inlines {
					if _, ok := attMap[att.ContentID]; !ok {
						attMap[att.ContentID] = att.Content
					}
				}

				for i := range detail.Attachments {
					att := &detail.Attachments[i]
					content, ok := attMap[att.ID]
					if !ok {
						continue
					}

					localPath, _, saveErr := w.pool.cache.SaveAttachment(
						w.accountID, uidStr, att.ID, att.Filename, bytes.NewReader(content),
					)
					if saveErr != nil {
						log.Printf("[sync_worker] account=%s folder=%s uid=%d save attachment %s failed: %v",
							w.accountID, folder, uid, att.Filename, saveErr)
						continue
					}

					att.LocalPath = localPath
					att.DownloadURL = fmt.Sprintf("%s/api/v1/accounts/%s/emails/%s/attachments/%s",
						w.pool.downloadBaseURL, w.accountID, uidStr, att.ID)
				}
			}
		}

		if saveErr := w.pool.cache.SaveEmail(w.accountID, folder, uid, eml, detail); saveErr != nil {
			log.Printf("[sync_worker] account=%s folder=%s uid=%d save email failed: %v", w.accountID, folder, uid, saveErr)
			continue
		}

		if uid > maxUID {
			maxUID = uid
		}
		hasAny = true
		w.pool.metrics.IncReceived(w.accountID)
	}

	if hasAny {
		w.lastSeenUID[folder] = maxUID
	}

	w.pool.metrics.ResetFailures(w.accountID)
	return nil
}

func (p *SyncPool) GetAttachment(accountID, mailUID, attachID string) (string, bool) {
	path := p.cache.GetAttachmentPath(accountID, mailUID, attachID)
	if path == "" {
		return "", false
	}
	return path, true
}

func (p *SyncPool) GetEmailMeta(accountID, folder string, uid uint32) (*models.EmailDetail, error) {
	meta, err := p.cache.LoadEmailMeta(accountID, folder, uid)
	if err == nil {
		return meta, nil
	}

	p.mu.RLock()
	w, ok := p.clients[accountID]
	p.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("account %s worker not found", accountID)
	}

	if selErr := w.imapCli.SelectFolder(folder, false); selErr != nil {
		return nil, fmt.Errorf("select folder: %w", selErr)
	}
	_, detail, fetchErr := w.imapCli.FetchEmail(uid)
	if fetchErr != nil {
		return nil, fmt.Errorf("fetch email: %w", fetchErr)
	}
	return detail, nil
}

func (p *SyncPool) ListFolders(accountID string) ([]*models.Folder, error) {
	p.mu.RLock()
	w, ok := p.clients[accountID]
	p.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("account %s worker not found", accountID)
	}

	return w.imapCli.ListFolders()
}

func (p *SyncPool) ListEmailHeaders(accountID, folder string, fromDate, toDate *time.Time, unreadOnly bool, fromAddr string, page, pageSize int) ([]*models.EmailHeader, int, error) {
	localUIDs, err := p.cache.ListEmails(accountID, folder)
	if err != nil {
		return nil, 0, err
	}

	headers := make([]*models.EmailHeader, 0, len(localUIDs))
	for _, uid := range localUIDs {
		meta, loadErr := p.cache.LoadEmailMeta(accountID, folder, uid)
		if loadErr != nil {
			continue
		}
		h := &models.EmailHeader{
			UID:       meta.UID,
			MessageID: meta.MessageID,
			Subject:   meta.Subject,
			From:      meta.From,
			To:        meta.To,
			Cc:        meta.Cc,
			Bcc:       meta.Bcc,
			Date:      meta.Date,
			Size:      uint32(meta.Size),
			Unread:    !meta.Seen,
		}
		if meta.Seen {
			h.Flags = append(h.Flags, "\\Seen")
		}
		if meta.Flagged {
			h.Flags = append(h.Flags, "\\Flagged")
		}
		if meta.Answered {
			h.Flags = append(h.Flags, "\\Answered")
		}
		if meta.Deleted {
			h.Flags = append(h.Flags, "\\Deleted")
		}
		if meta.Draft {
			h.Flags = append(h.Flags, "\\Draft")
		}
		headers = append(headers, h)
	}

	filtered := filterHeaders(headers, fromDate, toDate, unreadOnly, fromAddr)
	sort.Slice(filtered, func(i, j int) bool {
		return filtered[i].Date.After(filtered[j].Date)
	})

	total := len(filtered)

	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}

	start := (page - 1) * pageSize
	end := start + pageSize

	if start >= total {
		return []*models.EmailHeader{}, total, nil
	}
	if end > total {
		end = total
	}

	paged := filtered[start:end]
	if len(paged) >= pageSize {
		return paged, total, nil
	}

	p.mu.RLock()
	w, ok := p.clients[accountID]
	p.mu.RUnlock()
	if !ok {
		return paged, total, nil
	}

	if selErr := w.imapCli.SelectFolder(folder, false); selErr != nil {
		return paged, total, nil
	}

	remoteUIDs, remoteTotal, searchErr := w.imapCli.SearchEmails(fromDate, toDate, unreadOnly, fromAddr, 0, 0)
	if searchErr != nil {
		return paged, total, nil
	}

	if int(remoteTotal) > total {
		total = int(remoteTotal)
	}

	needCount := pageSize - len(paged)
	if needCount <= 0 {
		return paged, total, nil
	}

	existingUIDs := make(map[uint32]bool)
	for _, h := range filtered {
		existingUIDs[h.UID] = true
	}

	missingUIDs := make([]uint32, 0)
	for i := len(remoteUIDs) - 1; i >= 0 && len(missingUIDs) < needCount; i-- {
		if !existingUIDs[remoteUIDs[i]] {
			missingUIDs = append(missingUIDs, remoteUIDs[i])
		}
	}

	if len(missingUIDs) > 0 {
		sort.Slice(missingUIDs, func(i, j int) bool { return missingUIDs[i] < missingUIDs[j] })
		remoteHeaders, fetchErr := w.imapCli.FetchHeaders(missingUIDs)
		if fetchErr == nil {
			combined := append(paged, remoteHeaders...)
			sort.Slice(combined, func(i, j int) bool {
				return combined[i].Date.After(combined[j].Date)
			})
			if len(combined) > pageSize {
				combined = combined[:pageSize]
			}
			return combined, total, nil
		}
	}

	return paged, total, nil
}

func filterHeaders(headers []*models.EmailHeader, fromDate, toDate *time.Time, unreadOnly bool, fromAddr string) []*models.EmailHeader {
	result := make([]*models.EmailHeader, 0, len(headers))
	for _, h := range headers {
		if fromDate != nil && h.Date.Before(*fromDate) {
			continue
		}
		if toDate != nil && h.Date.After(toDate.AddDate(0, 0, 1)) {
			continue
		}
		if unreadOnly && !h.Unread {
			continue
		}
		if fromAddr != "" {
			lowerFrom := strings.ToLower(h.From)
			lowerTarget := strings.ToLower(fromAddr)
			if !strings.Contains(lowerFrom, lowerTarget) {
				continue
			}
		}
		result = append(result, h)
	}
	return result
}

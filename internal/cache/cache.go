package cache

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"go-mail/internal/models"
)

type Manager struct {
	baseDir string
	mu      sync.RWMutex
}

func NewManager(baseDir string) *Manager {
	return &Manager{
		baseDir: baseDir,
	}
}

func (m *Manager) ensureDir(dir string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return os.MkdirAll(dir, 0755)
}

func (m *Manager) AccountDir(accountID string) string {
	return filepath.Join(m.baseDir, "data", "accounts", accountID)
}

func (m *Manager) MailboxDir(accountID, folder string) string {
	return filepath.Join(m.AccountDir(accountID), "mailbox", folder)
}

func (m *Manager) AttachmentsDir(accountID, uid string) string {
	return filepath.Join(m.AccountDir(accountID), "attachments", uid)
}

func (m *Manager) SaveEmail(accountID, folder string, uid uint32, eml []byte, meta *models.EmailDetail) error {
	mailboxDir := m.MailboxDir(accountID, folder)
	if err := m.ensureDir(mailboxDir); err != nil {
		return fmt.Errorf("create mailbox dir: %w", err)
	}

	uidStr := strconv.FormatUint(uint64(uid), 10)
	emlPath := filepath.Join(mailboxDir, uidStr+".eml")
	metaPath := filepath.Join(mailboxDir, uidStr+".meta.json")

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := os.WriteFile(emlPath, eml, 0644); err != nil {
		return fmt.Errorf("write eml: %w", err)
	}

	metaData, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal meta: %w", err)
	}

	if err := os.WriteFile(metaPath, metaData, 0644); err != nil {
		return fmt.Errorf("write meta: %w", err)
	}

	return nil
}

func (m *Manager) LoadEmailMeta(accountID, folder string, uid uint32) (*models.EmailDetail, error) {
	mailboxDir := m.MailboxDir(accountID, folder)
	uidStr := strconv.FormatUint(uint64(uid), 10)
	metaPath := filepath.Join(mailboxDir, uidStr+".meta.json")

	m.mu.RLock()
	defer m.mu.RUnlock()

	data, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, fmt.Errorf("read meta: %w", err)
	}

	var meta models.EmailDetail
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil, fmt.Errorf("unmarshal meta: %w", err)
	}

	return &meta, nil
}

func (m *Manager) ListEmails(accountID, folder string) ([]uint32, error) {
	mailboxDir := m.MailboxDir(accountID, folder)

	m.mu.RLock()
	defer m.mu.RUnlock()

	entries, err := os.ReadDir(mailboxDir)
	if err != nil {
		if os.IsNotExist(err) {
			return []uint32{}, nil
		}
		return nil, fmt.Errorf("read dir: %w", err)
	}

	var uids []uint32
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".eml") {
			continue
		}
		uidStr := strings.TrimSuffix(name, ".eml")
		uid, err := strconv.ParseUint(uidStr, 10, 32)
		if err != nil {
			continue
		}
		uids = append(uids, uint32(uid))
	}

	sort.Slice(uids, func(i, j int) bool {
		return uids[i] < uids[j]
	})

	return uids, nil
}

func (m *Manager) DeleteAccountCache(accountID string) error {
	accountDir := m.AccountDir(accountID)

	m.mu.Lock()
	defer m.mu.Unlock()

	if err := os.RemoveAll(accountDir); err != nil {
		return fmt.Errorf("remove account dir: %w", err)
	}

	return nil
}

func (m *Manager) SaveAttachment(accountID, mailUID, attachID, filename string, data io.Reader) (string, int64, error) {
	attachDir := m.AttachmentsDir(accountID, mailUID)
	if err := m.ensureDir(attachDir); err != nil {
		return "", 0, fmt.Errorf("create attachments dir: %w", err)
	}

	safeName := filepath.Base(filename)
	if safeName == "" || safeName == "." || safeName == string(os.PathSeparator) {
		safeName = attachID
	}
	localPath := filepath.Join(attachDir, attachID+"_"+safeName)

	m.mu.Lock()
	defer m.mu.Unlock()

	f, err := os.Create(localPath)
	if err != nil {
		return "", 0, fmt.Errorf("create attachment file: %w", err)
	}
	defer f.Close()

	size, err := io.Copy(f, data)
	if err != nil {
		return "", 0, fmt.Errorf("write attachment data: %w", err)
	}

	return localPath, size, nil
}

func (m *Manager) GetAttachmentPath(accountID, mailUID, attachID string) string {
	attachDir := m.AttachmentsDir(accountID, mailUID)

	entries, err := os.ReadDir(attachDir)
	if err != nil {
		return ""
	}

	prefix := attachID + "_"
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.HasPrefix(entry.Name(), prefix) {
			return filepath.Join(attachDir, entry.Name())
		}
	}

	return ""
}

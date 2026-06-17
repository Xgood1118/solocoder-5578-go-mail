package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type ServerConfig struct {
	Port                int    `json:"port"`
	SyncIntervalSec     int    `json:"sync_interval_sec"`
	MaxAttachmentSizeMB int    `json:"max_attachment_size_mb"`
	DataDir             string `json:"data_dir"`
	SenderWorkerCount   int    `json:"sender_worker_count"`
}

type AccountConfig struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	SMTPHost         string `json:"smtp_host"`
	SMTPPort         int    `json:"smtp_port"`
	IMAPHost         string `json:"imap_host"`
	IMAPPort         int    `json:"imap_port"`
	Username         string `json:"username"`
	SMTPPasswordEnv  string `json:"smtp_password_env"`
	IMAPPasswordEnv  string `json:"imap_password_env"`
	SMTPTLS          string `json:"smtp_tls"`
	IMAPTLS          string `json:"imap_tls"`
	Enabled          bool   `json:"enabled"`
	SMTPAuthMech     string `json:"smtp_auth_mech"`
}

type AppConfig struct {
	Server   ServerConfig             `json:"server"`
	Accounts map[string]*AccountConfig `json:"accounts"`
}

var (
	appConfig AppConfig
	rwMutex   sync.RWMutex
)

func defaultServerConfig() ServerConfig {
	return ServerConfig{
		Port:                8080,
		SyncIntervalSec:     60,
		MaxAttachmentSizeMB: 10,
		DataDir:             "data",
		SenderWorkerCount:   4,
	}
}

func mergeDefaults(cfg *AppConfig) {
	def := defaultServerConfig()
	if cfg.Server.Port == 0 {
		cfg.Server.Port = def.Port
	}
	if cfg.Server.SyncIntervalSec == 0 {
		cfg.Server.SyncIntervalSec = def.SyncIntervalSec
	}
	if cfg.Server.MaxAttachmentSizeMB == 0 {
		cfg.Server.MaxAttachmentSizeMB = def.MaxAttachmentSizeMB
	}
	if cfg.Server.DataDir == "" {
		cfg.Server.DataDir = def.DataDir
	}
}

func LoadConfig(path string) error {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve config path: %w", err)
	}

	data, err := os.ReadFile(absPath)
	if err != nil {
		return fmt.Errorf("read config file: %w", err)
	}

	var newCfg AppConfig
	if err := json.Unmarshal(data, &newCfg); err != nil {
		return fmt.Errorf("parse config json: %w", err)
	}

	mergeDefaults(&newCfg)

	for id, acc := range newCfg.Accounts {
		acc.ID = id
		if err := ValidateAccount(acc); err != nil {
			return fmt.Errorf("validate account %s: %w", id, err)
		}
	}

	rwMutex.Lock()
	appConfig = newCfg
	rwMutex.Unlock()

	return nil
}

func GetConfig() AppConfig {
	rwMutex.RLock()
	defer rwMutex.RUnlock()
	return appConfig
}

func WatchConfig(path string, interval time.Duration) {
	if interval <= 0 {
		interval = 5 * time.Second
	}

	absPath, _ := filepath.Abs(path)
	var lastMod time.Time

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for range ticker.C {
		info, err := os.Stat(absPath)
		if err != nil {
			continue
		}
		if info.ModTime().After(lastMod) {
			lastMod = info.ModTime()
			if err := LoadConfig(absPath); err != nil {
				fmt.Fprintf(os.Stderr, "[config] reload failed: %v\n", err)
			} else {
				fmt.Fprintf(os.Stdout, "[config] reloaded successfully\n")
			}
		}
	}
}

func GetAccountPassword(accountID, kind string) string {
	if kind == "smtp" {
		rwMutex.RLock()
		acc := appConfig.Accounts[accountID]
		rwMutex.RUnlock()
		if acc != nil && acc.SMTPPasswordEnv != "" {
			return os.Getenv(acc.SMTPPasswordEnv)
		}
		return os.Getenv(fmt.Sprintf("SMTP_PASSWORD_%s", accountID))
	}
	if kind == "imap" {
		rwMutex.RLock()
		acc := appConfig.Accounts[accountID]
		rwMutex.RUnlock()
		if acc != nil && acc.IMAPPasswordEnv != "" {
			return os.Getenv(acc.IMAPPasswordEnv)
		}
		return os.Getenv(fmt.Sprintf("IMAP_PASSWORD_%s", accountID))
	}
	return ""
}

func ValidateAccount(cfg *AccountConfig) error {
	if cfg == nil {
		return fmt.Errorf("account config is nil")
	}
	if cfg.ID == "" {
		return fmt.Errorf("id is required")
	}
	if cfg.Name == "" {
		return fmt.Errorf("name is required")
	}
	if cfg.Username == "" {
		return fmt.Errorf("username is required")
	}
	if cfg.SMTPHost == "" {
		return fmt.Errorf("smtp_host is required")
	}
	if cfg.SMTPPort == 0 {
		return fmt.Errorf("smtp_port is required")
	}
	if cfg.IMAPHost == "" {
		return fmt.Errorf("imap_host is required")
	}
	if cfg.IMAPPort == 0 {
		return fmt.Errorf("imap_port is required")
	}
	if cfg.SMTPTLS != "ssl" && cfg.SMTPTLS != "starttls" && cfg.SMTPTLS != "none" {
		return fmt.Errorf("smtp_tls must be one of: ssl, starttls, none")
	}
	if cfg.IMAPTLS != "ssl" && cfg.IMAPTLS != "starttls" && cfg.IMAPTLS != "none" {
		return fmt.Errorf("imap_tls must be one of: ssl, starttls, none")
	}
	if cfg.SMTPAuthMech != "" && cfg.SMTPAuthMech != "plain" && cfg.SMTPAuthMech != "login" {
		return fmt.Errorf("smtp_auth_mech must be one of: plain, login")
	}
	return nil
}

func SaveConfig(path string) error {
	absPath, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve config path: %w", err)
	}

	rwMutex.RLock()
	data, err := json.MarshalIndent(appConfig, "", "  ")
	rwMutex.RUnlock()
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}

	if err := os.WriteFile(absPath, data, 0644); err != nil {
		return fmt.Errorf("write config file: %w", err)
	}
	return nil
}

func UpsertAccount(cfg *AccountConfig) error {
	if err := ValidateAccount(cfg); err != nil {
		return err
	}
	rwMutex.Lock()
	defer rwMutex.Unlock()
	if appConfig.Accounts == nil {
		appConfig.Accounts = make(map[string]*AccountConfig)
	}
	appConfig.Accounts[cfg.ID] = cfg
	return nil
}

func DeleteAccount(id string) bool {
	rwMutex.Lock()
	defer rwMutex.Unlock()
	if _, exists := appConfig.Accounts[id]; exists {
		delete(appConfig.Accounts, id)
		return true
	}
	return false
}

func UpdateAccountEnabled(id string, enabled bool) bool {
	rwMutex.Lock()
	defer rwMutex.Unlock()
	if acc, exists := appConfig.Accounts[id]; exists {
		acc.Enabled = enabled
		return true
	}
	return false
}

package handlers

import (
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"

	"go-mail/internal/config"
	"go-mail/pkg/utils"
)

func (m *Manager) ListAccounts(c *gin.Context) {
	page, pageSize := parsePagination(c)
	statusFilter := strings.ToLower(strings.TrimSpace(c.DefaultQuery("status", "all")))

	cfg := config.GetConfig()
	accounts := make([]*config.AccountConfig, 0, len(cfg.Accounts))
	for _, acc := range cfg.Accounts {
		switch statusFilter {
		case "enabled":
			if !acc.Enabled {
				continue
			}
		case "disabled":
			if acc.Enabled {
				continue
			}
		}
		accounts = append(accounts, acc)
	}

	sort.Slice(accounts, func(i, j int) bool {
		return accounts[i].ID < accounts[j].ID
	})

	total := len(accounts)
	start := (page - 1) * pageSize
	end := start + pageSize
	if start >= total {
		paginatedResponse(c, total, page, pageSize, []*config.AccountConfig{})
		return
	}
	if end > total {
		end = total
	}

	paginatedResponse(c, total, page, pageSize, accounts[start:end])
}

func (m *Manager) GetAccount(c *gin.Context) {
	id := c.Param("id")
	cfg := config.GetConfig()
	acc, ok := cfg.Accounts[id]
	if !ok {
		respNotFound(c, fmt.Sprintf("account %s not found", id))
		return
	}
	c.JSON(http.StatusOK, acc)
}

func (m *Manager) CreateAccount(c *gin.Context) {
	var body config.AccountConfig
	if err := c.ShouldBindJSON(&body); err != nil {
		respBadRequest(c, err)
		return
	}

	if body.ID == "" {
		body.ID = utils.GenerateID()
	}

	cfg := config.GetConfig()
	if _, exists := cfg.Accounts[body.ID]; exists {
		respBadRequest(c, fmt.Errorf("account %s already exists", body.ID))
		return
	}

	if body.SMTPTLS == "" {
		body.SMTPTLS = "ssl"
	}
	if body.IMAPTLS == "" {
		body.IMAPTLS = "ssl"
	}

	if err := config.UpsertAccount(&body); err != nil {
		respBadRequest(c, err)
		return
	}
	if m.configPath != "" {
		if err := config.SaveConfig(m.configPath); err != nil {
			respInternalError(c, err)
			return
		}
	}

	if m.syncPool != nil && body.Enabled {
		if err := m.syncPool.StartAccount(body.ID); err != nil {
			c.JSON(http.StatusOK, gin.H{
				"id":        body.ID,
				"warning":   fmt.Sprintf("account created but sync failed to start: %v", err),
				"enabled":   body.Enabled,
				"created":   true,
			})
			return
		}
	}
	if m.senderPool != nil {
		m.senderPool.InvalidateClient(body.ID)
	}
	if m.metricsStore != nil {
		m.metricsStore.SetAccount(body.ID)
	}

	c.JSON(http.StatusOK, gin.H{
		"id":      body.ID,
		"enabled": body.Enabled,
		"created": true,
	})
}

func (m *Manager) UpdateAccount(c *gin.Context) {
	id := c.Param("id")
	cfg := config.GetConfig()
	existing, ok := cfg.Accounts[id]
	if !ok {
		respNotFound(c, fmt.Sprintf("account %s not found", id))
		return
	}

	var body config.AccountConfig
	if err := c.ShouldBindJSON(&body); err != nil {
		respBadRequest(c, err)
		return
	}
	body.ID = id

	if body.SMTPTLS == "" {
		body.SMTPTLS = existing.SMTPTLS
	}
	if body.IMAPTLS == "" {
		body.IMAPTLS = existing.IMAPTLS
	}

	if err := config.UpsertAccount(&body); err != nil {
		respBadRequest(c, err)
		return
	}
	if m.configPath != "" {
		if err := config.SaveConfig(m.configPath); err != nil {
			respInternalError(c, err)
			return
		}
	}

	if m.syncPool != nil {
		m.syncPool.RestartAccount(id)
	}
	if m.senderPool != nil {
		m.senderPool.InvalidateClient(id)
	}

	c.JSON(http.StatusOK, gin.H{
		"id":      id,
		"updated": true,
	})
}

func (m *Manager) DeleteAccount(c *gin.Context) {
	id := c.Param("id")
	if !config.DeleteAccount(id) {
		respNotFound(c, fmt.Sprintf("account %s not found", id))
		return
	}
	if m.configPath != "" {
		if err := config.SaveConfig(m.configPath); err != nil {
			respInternalError(c, err)
			return
		}
	}
	if m.syncPool != nil {
		m.syncPool.StopAccount(id)
	}
	if m.senderPool != nil {
		m.senderPool.InvalidateClient(id)
	}
	if m.cache != nil {
		_ = m.cache.DeleteAccountCache(id)
	}
	if m.metricsStore != nil {
		m.metricsStore.RemoveAccount(id)
	}

	c.JSON(http.StatusOK, gin.H{
		"id":      id,
		"deleted": true,
	})
}

func (m *Manager) SetAccountEnabledHandler(enabled bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		if !config.UpdateAccountEnabled(id, enabled) {
			respNotFound(c, fmt.Sprintf("account %s not found", id))
			return
		}
		if m.configPath != "" {
			if err := config.SaveConfig(m.configPath); err != nil {
				respInternalError(c, err)
				return
			}
		}
		if m.syncPool != nil {
			if enabled {
				m.syncPool.RestartAccount(id)
			} else {
				m.syncPool.StopAccount(id)
			}
		}
		c.JSON(http.StatusOK, gin.H{
			"id":      id,
			"enabled": enabled,
		})
	}
}

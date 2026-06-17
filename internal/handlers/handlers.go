package handlers

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"go-mail/internal/cache"
	"go-mail/internal/metrics"
	"go-mail/internal/queue"
	"go-mail/internal/workers"
)

type Manager struct {
	syncPool        *workers.SyncPool
	senderPool      *workers.SenderPool
	q               *queue.Queue
	cache           *cache.Manager
	metricsStore    *metrics.Store
	downloadBaseURL string
	configPath      string
}

type ManagerOption func(*Manager)

func WithConfigPath(path string) ManagerOption {
	return func(m *Manager) {
		m.configPath = path
	}
}

func NewManager(
	syncPool *workers.SyncPool,
	senderPool *workers.SenderPool,
	q *queue.Queue,
	cacheMgr *cache.Manager,
	metricsStore *metrics.Store,
	downloadBaseURL string,
	opts ...ManagerOption,
) *Manager {
	m := &Manager{
		syncPool:        syncPool,
		senderPool:      senderPool,
		q:               q,
		cache:           cacheMgr,
		metricsStore:    metricsStore,
		downloadBaseURL: strings.TrimRight(downloadBaseURL, "/"),
	}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

func (m *Manager) RegisterRoutes(r *gin.Engine) {
	r.GET("/ping", m.PingHandler)
	r.GET("/metrics", m.MetricsHandler)

	v1 := r.Group("/api/v1")
	{
		accounts := v1.Group("/accounts")
		{
			accounts.GET("/", m.ListAccounts)
			accounts.GET("/:id", m.GetAccount)
			accounts.POST("/", m.CreateAccount)
			accounts.PUT("/:id", m.UpdateAccount)
			accounts.DELETE("/:id", m.DeleteAccount)
			accounts.POST("/:id/enable", m.SetAccountEnabledHandler(true))
			accounts.POST("/:id/disable", m.SetAccountEnabledHandler(false))

			accounts.GET("/:id/folders", m.ListFoldersHandler)
			accounts.GET("/:id/folders/:folder/emails", m.ListEmailsHandler)
			accounts.GET("/:id/folders/:folder/emails/:uid", m.GetEmailDetailHandler)
			accounts.GET("/:id/folders/:folder/emails/:uid/attachments/:attach_id", m.DownloadAttachmentHandler)
			accounts.GET("/:id/emails/:uid/attachments/:attach_id", m.DownloadAttachmentShortHandler)
		}

		send := v1.Group("/send")
		{
			send.POST("/tasks", m.CreateSendTaskHandler)
			send.GET("/tasks/:id", m.GetSendTaskHandler)
			send.GET("/tasks", m.ListSendTasksHandler)
			send.DELETE("/tasks/:id", m.CancelSendTaskHandler)
			send.GET("/dlq", m.ListDLQHandler)
		}
	}
}

func parsePagination(c *gin.Context) (page, pageSize int) {
	page = 1
	pageSize = 20
	if v := c.Query("page"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			page = n
		}
	}
	if v := c.Query("page_size"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			pageSize = n
		}
	}
	if pageSize > 100 {
		pageSize = 100
	}
	return
}

func parseBoolQuery(c *gin.Context, key string) bool {
	v := strings.ToLower(strings.TrimSpace(c.Query(key)))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func parseIntQuery(c *gin.Context, key string, def int) int {
	v := c.Query(key)
	if v == "" {
		return def
	}
	if n, err := strconv.Atoi(v); err == nil {
		return n
	}
	return def
}

func parseUintParam(c *gin.Context, key string) (uint32, error) {
	s := c.Param(key)
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return 0, err
	}
	return uint32(n), nil
}

func paginatedResponse(c *gin.Context, total, page, pageSize int, data interface{}) {
	c.JSON(http.StatusOK, gin.H{
		"total":     total,
		"page":      page,
		"page_size": pageSize,
		"data":      data,
	})
}

func respBadRequest(c *gin.Context, err error) {
	c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
}

func respNotFound(c *gin.Context, msg string) {
	c.JSON(http.StatusNotFound, gin.H{"error": msg})
}

func respInternalError(c *gin.Context, err error) {
	c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
}

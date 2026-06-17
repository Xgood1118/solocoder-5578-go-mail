package handlers

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

func (m *Manager) PingHandler(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func (m *Manager) MetricsHandler(c *gin.Context) {
	if m.metricsStore == nil {
		c.JSON(http.StatusOK, gin.H{})
		return
	}
	c.JSON(http.StatusOK, m.metricsStore.Snapshot())
}

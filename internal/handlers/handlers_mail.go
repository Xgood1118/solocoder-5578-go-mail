package handlers

import (
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/gin-gonic/gin"

	"go-mail/pkg/utils"
)

func (m *Manager) ListFoldersHandler(c *gin.Context) {
	accountID := c.Param("id")
	if m.syncPool == nil {
		respInternalError(c, fmt.Errorf("sync pool not initialized"))
		return
	}
	folders, err := m.syncPool.ListFolders(accountID)
	if err != nil {
		respInternalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"data": folders,
	})
}

func (m *Manager) ListEmailsHandler(c *gin.Context) {
	accountID := c.Param("id")
	folder := c.Param("folder")

	page, pageSize := parsePagination(c)
	unreadOnly := parseBoolQuery(c, "unread_only")
	from := c.Query("from")

	var fromDate, toDate *time.Time
	fromStr := c.Query("from_date")
	toStr := c.Query("to_date")
	if fromStr != "" || toStr != "" {
		ft, tt, err := utils.ParseDateRange(fromStr, toStr)
		if err != nil {
			respBadRequest(c, err)
			return
		}
		fromDate = &ft
		toDate = &tt
	}

	if m.syncPool == nil {
		respInternalError(c, fmt.Errorf("sync pool not initialized"))
		return
	}

	headers, total, err := m.syncPool.ListEmailHeaders(accountID, folder, fromDate, toDate, unreadOnly, from, page, pageSize)
	if err != nil {
		respInternalError(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"total":     total,
		"page":      page,
		"page_size": pageSize,
		"data":      headers,
	})
}

func (m *Manager) GetEmailDetailHandler(c *gin.Context) {
	accountID := c.Param("id")
	folder := c.Param("folder")
	uid, err := parseUintParam(c, "uid")
	if err != nil {
		respBadRequest(c, fmt.Errorf("invalid uid: %w", err))
		return
	}

	if m.syncPool == nil {
		respInternalError(c, fmt.Errorf("sync pool not initialized"))
		return
	}

	detail, err := m.syncPool.GetEmailMeta(accountID, folder, uid)
	if err != nil {
		respInternalError(c, err)
		return
	}
	if detail == nil {
		respNotFound(c, fmt.Sprintf("email uid=%d not found", uid))
		return
	}

	c.JSON(http.StatusOK, detail)
}

func (m *Manager) DownloadAttachmentHandler(c *gin.Context) {
	accountID := c.Param("id")
	uidStr := c.Param("uid")
	attachID := c.Param("attach_id")
	m.serveAttachment(c, accountID, uidStr, attachID)
}

func (m *Manager) DownloadAttachmentShortHandler(c *gin.Context) {
	accountID := c.Param("id")
	uidStr := c.Param("uid")
	attachID := c.Param("attach_id")
	m.serveAttachment(c, accountID, uidStr, attachID)
}

func (m *Manager) serveAttachment(c *gin.Context, accountID, uidStr, attachID string) {
	if m.syncPool == nil {
		respInternalError(c, fmt.Errorf("sync pool not initialized"))
		return
	}

	filePath, ok := m.syncPool.GetAttachment(accountID, uidStr, attachID)
	if !ok || filePath == "" {
		respNotFound(c, fmt.Sprintf("attachment %s not found", attachID))
		return
	}

	info, err := os.Stat(filePath)
	if err != nil || info.IsDir() {
		respNotFound(c, fmt.Sprintf("attachment %s not found", attachID))
		return
	}

	filename := filepath.Base(filePath)
	prefix := attachID + "_"
	if len(filename) > len(prefix) && filename[:len(prefix)] == prefix {
		filename = filename[len(prefix):]
	}

	f, err := os.Open(filePath)
	if err != nil {
		respInternalError(c, err)
		return
	}
	defer f.Close()

	encodedName := utils.RFC2231Encode(filename)
	disposition := fmt.Sprintf("attachment; filename*=UTF-8''%s", encodedName)
	if encodedName == filename {
		disposition = fmt.Sprintf("attachment; filename=\"%s\"", filename)
	}

	contentType := mime.TypeByExtension(filepath.Ext(filename))
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	c.Header("Content-Disposition", disposition)
	c.Header("Content-Type", contentType)
	c.Header("Content-Length", fmt.Sprintf("%d", info.Size()))

	c.Status(http.StatusOK)
	buf := make([]byte, 64*1024)
	for {
		n, readErr := f.Read(buf)
		if n > 0 {
			if _, writeErr := c.Writer.Write(buf[:n]); writeErr != nil {
				return
			}
		}
		if readErr != nil {
			return
		}
	}
}

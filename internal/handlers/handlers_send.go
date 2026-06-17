package handlers

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"go-mail/internal/config"
	"go-mail/internal/models"
	"go-mail/pkg/utils"
)

type createTaskJSONBody struct {
	AccountID   string               `json:"account_id"`
	Subject     string               `json:"subject"`
	Body        string               `json:"body"`
	BodyType    string               `json:"body_type"`
	From        string               `json:"from"`
	To          []string             `json:"to"`
	Cc          []string             `json:"cc"`
	Bcc         []string             `json:"bcc"`
	ReplyTo     []string             `json:"reply_to"`
	Attachments []jsonAttachmentItem `json:"attachments"`
}

type jsonAttachmentItem struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	LocalPath   string `json:"local_path"`
	Base64      string `json:"base64"`
}

func (m *Manager) CreateSendTaskHandler(c *gin.Context) {
	contentType := c.GetHeader("Content-Type")
	isMultipart := strings.Contains(contentType, "multipart/form-data")

	cfg := config.GetConfig()
	maxSizeMB := cfg.Server.MaxAttachmentSizeMB

	var (
		accountID   string
		subject     string
		body        string
		bodyType    string
		from        string
		to          []string
		cc          []string
		bcc         []string
		replyTo     []string
		attachments []models.SendAttachment
		err         error
	)

	if isMultipart {
		accountID, subject, body, bodyType, from, to, cc, bcc, replyTo, attachments, err = m.parseMultipartTask(c, maxSizeMB)
	} else {
		accountID, subject, body, bodyType, from, to, cc, bcc, replyTo, attachments, err = m.parseJSONTask(c, maxSizeMB)
	}
	if err != nil {
		respBadRequest(c, err)
		return
	}

	if accountID == "" {
		respBadRequest(c, fmt.Errorf("account_id is required"))
		return
	}
	accountCfg := cfg.Accounts[accountID]
	if accountCfg == nil {
		respNotFound(c, fmt.Sprintf("account %s not found", accountID))
		return
	}
	if !accountCfg.Enabled {
		respBadRequest(c, fmt.Errorf("account %s is disabled", accountID))
		return
	}
	if subject == "" {
		respBadRequest(c, fmt.Errorf("subject is required"))
		return
	}
	if len(to) == 0 {
		respBadRequest(c, fmt.Errorf("at least one recipient (to) is required"))
		return
	}
	if bodyType == "" {
		bodyType = "plain"
	}
	bodyType = strings.ToLower(bodyType)

	now := time.Now()
	task := &models.SendTask{
		ID:          uuid.New().String(),
		AccountID:   accountID,
		Subject:     subject,
		Body:        body,
		BodyType:    bodyType,
		From:        from,
		To:          to,
		Cc:          cc,
		Bcc:         bcc,
		ReplyTo:     replyTo,
		Attachments: attachments,
		Status:      "pending",
		RetryCount:  0,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	if m.q != nil {
		m.q.Enqueue(task)
	}

	c.JSON(http.StatusOK, gin.H{
		"task_id": task.ID,
		"status":  task.Status,
	})
}

func (m *Manager) parseJSONTask(c *gin.Context, maxSizeMB int) (
	accountID, subject, body, bodyType, from string,
	to, cc, bcc, replyTo []string,
	attachments []models.SendAttachment,
	err error,
) {
	var req createTaskJSONBody
	if bindErr := c.ShouldBindJSON(&req); bindErr != nil {
		err = bindErr
		return
	}
	accountID = req.AccountID
	subject = req.Subject
	body = req.Body
	bodyType = req.BodyType
	from = req.From
	to = req.To
	cc = req.Cc
	bcc = req.Bcc
	replyTo = req.ReplyTo

	var totalSize int64
	maxBytes := int64(maxSizeMB) * 1024 * 1024
	attachments = make([]models.SendAttachment, 0, len(req.Attachments))
	for i, att := range req.Attachments {
		item := models.SendAttachment{
			Filename:    att.Filename,
			ContentType: att.ContentType,
			LocalPath:   att.LocalPath,
		}
		if item.Filename == "" {
			item.Filename = fmt.Sprintf("attachment_%d", i+1)
		}
		if att.Base64 != "" {
			data, decErr := base64.StdEncoding.DecodeString(att.Base64)
			if decErr != nil {
				err = fmt.Errorf("decode base64 attachment %s: %w", item.Filename, decErr)
				return
			}
			item.Size = int64(len(data))
			if m.cache != nil {
				savePath, size, saveErr := m.cache.SaveAttachment("_send", taskTempDir(), utils.GenerateID(), item.Filename, bytes.NewReader(data))
				if saveErr != nil {
					err = fmt.Errorf("save attachment %s: %w", item.Filename, saveErr)
					return
				}
				item.LocalPath = savePath
				item.Size = size
			}
		}
		if item.LocalPath != "" && item.Size == 0 {
			if info, statErr := fileStat(item.LocalPath); statErr == nil {
				item.Size = info.Size()
			}
		}
		totalSize += item.Size
		if maxSizeMB > 0 && totalSize > maxBytes {
			err = fmt.Errorf("total attachments size %s exceeds limit %dMB",
				utils.HumanSize(totalSize), maxSizeMB)
			return
		}
		attachments = append(attachments, item)
	}
	return
}

func (m *Manager) parseMultipartTask(c *gin.Context, maxSizeMB int) (
	accountID, subject, body, bodyType, from string,
	to, cc, bcc, replyTo []string,
	attachments []models.SendAttachment,
	err error,
) {
	var form struct {
		AccountID string   `form:"account_id"`
		Subject   string   `form:"subject"`
		Body      string   `form:"body"`
		BodyType  string   `form:"body_type"`
		From      string   `form:"from"`
		To        []string `form:"to"`
		Cc        []string `form:"cc"`
		Bcc       []string `form:"bcc"`
		ReplyTo   []string `form:"reply_to"`
	}
	if bindErr := c.ShouldBind(&form); bindErr != nil {
		err = bindErr
		return
	}
	accountID = form.AccountID
	subject = form.Subject
	body = form.Body
	bodyType = form.BodyType
	from = form.From
	to = form.To
	cc = form.Cc
	bcc = form.Bcc
	replyTo = form.ReplyTo

	formFiles, fileErr := c.MultipartForm()
	if fileErr != nil {
		err = fileErr
		return
	}
	fileHeaders := formFiles.File["files[]"]
	if len(fileHeaders) == 0 {
		fileHeaders = formFiles.File["files"]
	}

	var totalSize int64
	maxBytes := int64(maxSizeMB) * 1024 * 1024
	attachments = make([]models.SendAttachment, 0, len(fileHeaders))
	for _, fh := range fileHeaders {
		if maxSizeMB > 0 && totalSize+fh.Size > maxBytes {
			err = fmt.Errorf("total attachments size exceeds limit %dMB", maxSizeMB)
			return
		}
		totalSize += fh.Size

		opened, openErr := fh.Open()
		if openErr != nil {
			err = fmt.Errorf("open file %s: %w", fh.Filename, openErr)
			return
		}

		var localPath string
		var size int64
		if m.cache != nil {
			attachID := utils.GenerateID()
			localPath, size, err = m.cache.SaveAttachment("_send", taskTempDir(), attachID, fh.Filename, opened)
			opened.Close()
			if err != nil {
				err = fmt.Errorf("save attachment %s: %w", fh.Filename, err)
				return
			}
		} else {
			buf := new(bytes.Buffer)
			_, copyErr := io.Copy(buf, opened)
			opened.Close()
			if copyErr != nil {
				err = fmt.Errorf("read file %s: %w", fh.Filename, copyErr)
				return
			}
			size = int64(buf.Len())
		}

		contentType := fh.Header.Get("Content-Type")
		if contentType == "" {
			contentType = detectContentType(fh.Filename)
		}

		attachments = append(attachments, models.SendAttachment{
			Filename:    filepath.Base(fh.Filename),
			ContentType: contentType,
			LocalPath:   localPath,
			Size:        size,
		})
	}
	return
}

func (m *Manager) GetSendTaskHandler(c *gin.Context) {
	id := c.Param("id")
	if m.q == nil {
		respInternalError(c, fmt.Errorf("queue not initialized"))
		return
	}
	task, _ := m.q.FindByID(id)
	if task == nil {
		for _, t := range m.q.DLQ() {
			if t.ID == id {
				task = t
				break
			}
		}
	}
	if task == nil {
		respNotFound(c, fmt.Sprintf("task %s not found", id))
		return
	}
	c.JSON(http.StatusOK, task)
}

func (m *Manager) ListSendTasksHandler(c *gin.Context) {
	page, pageSize := parsePagination(c)
	statusFilter := strings.ToLower(strings.TrimSpace(c.Query("status")))

	if m.q == nil {
		respInternalError(c, fmt.Errorf("queue not initialized"))
		return
	}

	allTasks := make([]*models.SendTask, 0)
	allTasks = append(allTasks, m.q.PeekAll()...)
	if statusFilter == "" || statusFilter == "failed" || statusFilter == "dlq" {
		allTasks = append(allTasks, m.q.DLQ()...)
	}

	var filtered []*models.SendTask
	for _, t := range allTasks {
		if statusFilter != "" && statusFilter != "all" {
			if strings.ToLower(t.Status) != statusFilter {
				continue
			}
		}
		filtered = append(filtered, t)
	}

	sort.Slice(filtered, func(i, j int) bool {
		return filtered[i].CreatedAt.After(filtered[j].CreatedAt)
	})

	total := len(filtered)
	start := (page - 1) * pageSize
	end := start + pageSize
	if start >= total {
		paginatedResponse(c, total, page, pageSize, []*models.SendTask{})
		return
	}
	if end > total {
		end = total
	}

	paginatedResponse(c, total, page, pageSize, filtered[start:end])
}

func (m *Manager) CancelSendTaskHandler(c *gin.Context) {
	id := c.Param("id")
	if m.q == nil {
		respInternalError(c, fmt.Errorf("queue not initialized"))
		return
	}
	task, _ := m.q.FindByID(id)
	if task == nil {
		respNotFound(c, fmt.Sprintf("task %s not found", id))
		return
	}
	if strings.ToLower(task.Status) != "pending" {
		respBadRequest(c, fmt.Errorf("only pending tasks can be cancelled, current status: %s", task.Status))
		return
	}
	if err := m.q.Cancel(id); err != nil {
		respInternalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"task_id":  id,
		"cancelled": true,
	})
}

func (m *Manager) ListDLQHandler(c *gin.Context) {
	if m.q == nil {
		respInternalError(c, fmt.Errorf("queue not initialized"))
		return
	}
	dlq := m.q.DLQ()
	sort.Slice(dlq, func(i, j int) bool {
		return dlq[i].CreatedAt.After(dlq[j].CreatedAt)
	})
	c.JSON(http.StatusOK, gin.H{
		"total": len(dlq),
		"data":  dlq,
	})
}

func taskTempDir() string {
	return fmt.Sprintf("send_%d", time.Now().Unix())
}

func fileStat(path string) (os.FileInfo, error) {
	return os.Stat(path)
}

func detectContentType(filename string) string {
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".txt":
		return "text/plain"
	case ".html", ".htm":
		return "text/html"
	case ".pdf":
		return "application/pdf"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".zip":
		return "application/zip"
	case ".json":
		return "application/json"
	case ".csv":
		return "text/csv"
	case ".doc":
		return "application/msword"
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".xls":
		return "application/vnd.ms-excel"
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	default:
		return "application/octet-stream"
	}
}

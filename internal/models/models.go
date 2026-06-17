package models

import "time"

type Account struct {
	ID               string    `json:"id"`
	Name             string    `json:"name"`
	SMTPHost         string    `json:"smtp_host"`
	SMTPPort         int       `json:"smtp_port"`
	IMAPHost         string    `json:"imap_host"`
	IMAPPort         int       `json:"imap_port"`
	Username         string    `json:"username"`
	SMTPPasswordEnv  string    `json:"smtp_password_env"`
	IMAPPasswordEnv  string    `json:"imap_password_env"`
	SMTPTLS          string    `json:"smtp_tls"`
	IMAPTLS          string    `json:"imap_tls"`
	Enabled          bool      `json:"enabled"`
	SMTPAuthMech     string    `json:"smtp_auth_mech"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

type Folder struct {
	Name       string   `json:"name"`
	Delimiter  string   `json:"delimiter"`
	Attributes []string `json:"attributes"`
}

type EmailHeader struct {
	UID      uint32    `json:"uid"`
	MessageID string   `json:"message_id"`
	Subject  string    `json:"subject"`
	From     string    `json:"from"`
	To       []string  `json:"to"`
	Cc       []string  `json:"cc"`
	Bcc      []string  `json:"bcc"`
	Date     time.Time `json:"date"`
	Size     uint32    `json:"size"`
	Flags    []string  `json:"flags"`
	Unread   bool      `json:"unread"`
}

type SendAttachment struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	LocalPath   string `json:"local_path"`
	Size        int64  `json:"size"`
}

type SendTask struct {
	ID          string           `json:"id"`
	AccountID   string           `json:"account_id"`
	Subject     string           `json:"subject"`
	Body        string           `json:"body"`
	BodyType    string           `json:"body_type"`
	From        string           `json:"from"`
	To          []string         `json:"to"`
	Cc          []string         `json:"cc"`
	Bcc         []string         `json:"bcc"`
	ReplyTo     []string         `json:"reply_to"`
	Attachments []SendAttachment `json:"attachments"`
	Status      string           `json:"status"`
	RetryCount  int              `json:"retry_count"`
	NextRetryAt *time.Time       `json:"next_retry_at"`
	LastError   string           `json:"last_error"`
	CreatedAt   time.Time        `json:"created_at"`
	UpdatedAt   time.Time        `json:"updated_at"`
	SentAt      *time.Time       `json:"sent_at"`
}

type AccountMetric struct {
	SentCount          int        `json:"sent_count"`
	ReceivedCount      int        `json:"received_count"`
	LastFailedAt       *time.Time `json:"last_failed_at"`
	ConsecutiveFailures int       `json:"consecutive_failures"`
}

type Metrics struct {
	AccountMetrics map[string]AccountMetric `json:"account_metrics"`
	QueueLength    int                      `json:"queue_length"`
	DLQLength      int                      `json:"dlq_length"`
}

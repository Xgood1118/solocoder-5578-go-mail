package models

import "time"

type Attachment struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	Size        int64  `json:"size"`
	MimeType    string `json:"mime_type"`
	LocalPath   string `json:"local_path"`
	DownloadURL string `json:"download_url"`
}

type EmailDetail struct {
	UID          uint32       `json:"uid"`
	MessageID    string       `json:"message_id"`
	Subject      string       `json:"subject"`
	From         string       `json:"from"`
	To           []string     `json:"to"`
	Cc           []string     `json:"cc"`
	Bcc          []string     `json:"bcc"`
	Date         time.Time    `json:"date"`
	Size         int64        `json:"size"`
	Seen         bool         `json:"seen"`
	Flagged      bool         `json:"flagged"`
	Answered     bool         `json:"answered"`
	Deleted      bool         `json:"deleted"`
	Draft        bool         `json:"draft"`
	TextBody     string       `json:"text_body"`
	HTMLBody     string       `json:"html_body"`
	Attachments  []Attachment `json:"attachments"`
	HasAttachment bool        `json:"has_attachment"`
}

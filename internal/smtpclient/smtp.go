package smtpclient

import (
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/smtp"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"go-mail/internal/config"
	"go-mail/internal/models"
	"go-mail/pkg/utils"
)

type loginAuth struct {
	username, password string
}

func (a *loginAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	challenge := strings.ToLower(string(fromServer))
	switch {
	case strings.Contains(challenge, "username"):
		return []byte(a.username), nil
	case strings.Contains(challenge, "password"):
		return []byte(a.password), nil
	default:
		return nil, errors.New("unexpected server challenge")
	}
}

type Client struct {
	host     string
	port     int
	username string
	password string
	tlsMode  string
	authMech string
	mu       sync.Mutex
	conn     net.Conn
	smtpCli  *smtp.Client
}

func NewClient(cfg *config.AccountConfig, password string) *Client {
	authMech := cfg.SMTPAuthMech
	if authMech == "" {
		authMech = "plain"
	}
	return &Client{
		host:     cfg.SMTPHost,
		port:     cfg.SMTPPort,
		username: cfg.Username,
		password: password,
		tlsMode:  cfg.SMTPTLS,
		authMech: authMech,
	}
}

func (c *Client) addr() string {
	return fmt.Sprintf("%s:%d", c.host, c.port)
}

func (c *Client) connect() (*smtp.Client, error) {
	addr := c.addr()
	var conn net.Conn
	var smtpCli *smtp.Client
	var err error

	switch c.tlsMode {
	case "ssl":
		tlsCfg := &tls.Config{ServerName: c.host}
		conn, err = tls.Dial("tcp", addr, tlsCfg)
		if err != nil {
			return nil, fmt.Errorf("tls dial %s: %w", addr, err)
		}
		smtpCli, err = smtp.NewClient(conn, c.host)
		if err != nil {
			conn.Close()
			return nil, fmt.Errorf("new smtp client (ssl): %w", err)
		}

	case "starttls":
		conn, err = net.Dial("tcp", addr)
		if err != nil {
			return nil, fmt.Errorf("net dial %s: %w", addr, err)
		}
		smtpCli, err = smtp.NewClient(conn, c.host)
		if err != nil {
			conn.Close()
			return nil, fmt.Errorf("new smtp client (starttls): %w", err)
		}
		tlsCfg := &tls.Config{ServerName: c.host}
		if ok, _ := smtpCli.Extension("STARTTLS"); ok {
			if err := smtpCli.StartTLS(tlsCfg); err != nil {
				fmt.Fprintf(os.Stderr, "[smtp] StartTLS failed, retrying plaintext: %v\n", err)
				_ = smtpCli.Quit()
				_ = conn.Close()
				conn, err = net.Dial("tcp", addr)
				if err != nil {
					return nil, fmt.Errorf("net dial retry plaintext %s: %w", addr, err)
				}
				smtpCli, err = smtp.NewClient(conn, c.host)
				if err != nil {
					conn.Close()
					return nil, fmt.Errorf("new smtp client (plaintext retry): %w", err)
				}
			}
		}

	case "none":
		conn, err = net.Dial("tcp", addr)
		if err != nil {
			return nil, fmt.Errorf("net dial %s: %w", addr, err)
		}
		smtpCli, err = smtp.NewClient(conn, c.host)
		if err != nil {
			conn.Close()
			return nil, fmt.Errorf("new smtp client (none): %w", err)
		}

	default:
		return nil, fmt.Errorf("unknown tls mode: %s", c.tlsMode)
	}

	c.conn = conn
	return smtpCli, nil
}

func (c *Client) authenticate(smtpCli *smtp.Client) error {
	if c.password == "" {
		return nil
	}
	if ok, mechList := smtpCli.Extension("AUTH"); !ok {
		return nil
	} else {
		mechs := strings.Fields(strings.ToLower(mechList))
		want := strings.ToLower(c.authMech)
		found := false
		for _, m := range mechs {
			if m == want {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("server does not support AUTH mechanism %s (offered: %s)", c.authMech, mechList)
		}
	}
	var auth smtp.Auth
	switch strings.ToLower(c.authMech) {
	case "login":
		auth = &loginAuth{username: c.username, password: c.password}
	default:
		auth = smtp.PlainAuth("", c.username, c.password, c.host)
	}
	if err := smtpCli.Auth(auth); err != nil {
		return fmt.Errorf("smtp auth %s: %w", c.authMech, err)
	}
	return nil
}

func formatAddressList(addrs []string) string {
	quoted := make([]string, 0, len(addrs))
	for _, a := range addrs {
		trimmed := strings.TrimSpace(a)
		if trimmed == "" {
			continue
		}
		quoted = append(quoted, trimmed)
	}
	return strings.Join(quoted, ", ")
}

func encodeHeader(s string) string {
	hasNonASCII := false
	for _, r := range s {
		if r > 127 {
			hasNonASCII = true
			break
		}
	}
	if !hasNonASCII {
		return s
	}
	return mime.QEncoding.Encode("UTF-8", s)
}

func extractEmail(addr string) string {
	addr = strings.TrimSpace(addr)
	if idx := strings.LastIndex(addr, "<"); idx >= 0 {
		if j := strings.Index(addr[idx:], ">"); j > 0 {
			return addr[idx+1 : idx+j]
		}
	}
	return addr
}

const largeFileThreshold = 10 * 1024 * 1024

func (c *Client) SendMail(task *models.SendTask, maxSizeMB int) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	maxSizeBytes := int64(maxSizeMB) * 1024 * 1024
	var totalAttachSize int64
	for _, att := range task.Attachments {
		totalAttachSize += att.Size
	}
	if maxSizeMB > 0 && totalAttachSize > maxSizeBytes {
		return fmt.Errorf("total attachments size %s exceeds limit %s",
			utils.HumanSize(totalAttachSize), utils.HumanSize(maxSizeBytes))
	}

	smtpCli, err := c.connect()
	if err != nil {
		return fmt.Errorf("connect smtp server: %w", err)
	}
	c.smtpCli = smtpCli
	defer func() {
		if smtpCli != nil {
			_ = smtpCli.Quit()
		}
	}()

	if err := c.authenticate(smtpCli); err != nil {
		return err
	}

	fromEmail := extractEmail(task.From)
	if fromEmail == "" {
		fromEmail = c.username
	}
	if err := smtpCli.Mail(fromEmail); err != nil {
		return fmt.Errorf("smtp MAIL FROM: %w", err)
	}

	allRcpt := make([]string, 0)
	for _, t := range task.To {
		e := extractEmail(t)
		if e != "" {
			allRcpt = append(allRcpt, e)
		}
	}
	for _, cc := range task.Cc {
		e := extractEmail(cc)
		if e != "" {
			allRcpt = append(allRcpt, e)
		}
	}
	for _, bc := range task.Bcc {
		e := extractEmail(bc)
		if e != "" {
			allRcpt = append(allRcpt, e)
		}
	}
	if len(allRcpt) == 0 {
		return errors.New("no recipients specified")
	}
	seen := make(map[string]struct{})
	for _, rcpt := range allRcpt {
		if _, ok := seen[rcpt]; ok {
			continue
		}
		seen[rcpt] = struct{}{}
		if err := smtpCli.Rcpt(rcpt); err != nil {
			return fmt.Errorf("smtp RCPT TO <%s>: %w", rcpt, err)
		}
	}

	dataWriter, err := smtpCli.Data()
	if err != nil {
		return fmt.Errorf("smtp DATA: %w", err)
	}

	if err := c.writeMessage(dataWriter, task); err != nil {
		_ = dataWriter.Close()
		return fmt.Errorf("write message data: %w", err)
	}

	if err := dataWriter.Close(); err != nil {
		return fmt.Errorf("close DATA: %w", err)
	}

	return nil
}

func (c *Client) writeMessage(w io.Writer, task *models.SendTask) error {
	hasAttachments := len(task.Attachments) > 0

	var topBoundary string
	var topWriter *multipart.Writer
	var mixedPart io.Writer
	var err error

	if hasAttachments {
		topBoundary = "mixed-boundary-" + uuid.New().String()
		topWriter = multipart.NewWriter(w)
		topWriter.SetBoundary(topBoundary)
	}

	subject := encodeHeader(task.Subject)
	messageID := fmt.Sprintf("<%s@%s>", uuid.New().String(), c.host)
	dateStr := time.Now().Format(time.RFC1123Z)

	var topContentType string
	if hasAttachments {
		topContentType = fmt.Sprintf("multipart/mixed; boundary=\"%s\"", topBoundary)
	}
	fmt.Fprintf(w, "Date: %s\r\n", dateStr)
	fmt.Fprintf(w, "Message-ID: %s\r\n", messageID)
	fmt.Fprintf(w, "MIME-Version: 1.0\r\n")
	fmt.Fprintf(w, "Subject: %s\r\n", subject)
	if task.From != "" {
		fmt.Fprintf(w, "From: %s\r\n", encodeHeader(task.From))
	}
	if len(task.To) > 0 {
		fmt.Fprintf(w, "To: %s\r\n", encodeHeader(formatAddressList(task.To)))
	}
	if len(task.Cc) > 0 {
		fmt.Fprintf(w, "Cc: %s\r\n", encodeHeader(formatAddressList(task.Cc)))
	}
	if len(task.ReplyTo) > 0 {
		fmt.Fprintf(w, "Reply-To: %s\r\n", encodeHeader(formatAddressList(task.ReplyTo)))
	}
	if !hasAttachments {
		altBoundary := "alt-boundary-" + uuid.New().String()
		fmt.Fprintf(w, "Content-Type: multipart/alternative; boundary=\"%s\"\r\n", altBoundary)
		fmt.Fprintf(w, "\r\n")
		return c.writeAlternativeParts(w, altBoundary, task)
	}

	fmt.Fprintf(w, "Content-Type: %s\r\n", topContentType)
	fmt.Fprintf(w, "\r\n")

	altBoundary := "alt-boundary-" + uuid.New().String()
	altContentType := fmt.Sprintf("multipart/alternative; boundary=\"%s\"", altBoundary)
	h := make(textproto.MIMEHeader)
	h.Set("Content-Type", altContentType)
	mixedPart, err = topWriter.CreatePart(h)
	if err != nil {
		return fmt.Errorf("create mixed part: %w", err)
	}
	if err := c.writeAlternativeParts(mixedPart, altBoundary, task); err != nil {
		return err
	}

	for _, att := range task.Attachments {
		if err := writeAttachment(topWriter, att); err != nil {
			return fmt.Errorf("write attachment %s: %w", att.Filename, err)
		}
	}
	if err := topWriter.Close(); err != nil {
		return fmt.Errorf("close mixed writer: %w", err)
	}

	return nil
}

func (c *Client) writeAlternativeParts(w io.Writer, boundary string, task *models.SendTask) error {
	bodyText := task.Body
	bodyHTML := ""
	switch strings.ToLower(task.BodyType) {
	case "markdown", "md":
		bodyHTML = utils.MarkdownToHTML(task.Body)
	case "html":
		bodyHTML = task.Body
	default:
		bodyText = task.Body
	}
	if bodyHTML == "" && bodyText != "" {
		bodyHTML = "<pre style=\"white-space: pre-wrap; word-wrap: break-word;\">" +
			strings.ReplaceAll(escapeHTML(bodyText), "\n", "<br>") + "</pre>"
	}
	if bodyText == "" && bodyHTML != "" {
		bodyText = stripHTMLTags(bodyHTML)
	}

	altWriter := multipart.NewWriter(w)
	altWriter.SetBoundary(boundary)

	textH := make(textproto.MIMEHeader)
	textH.Set("Content-Type", "text/plain; charset=\"UTF-8\"")
	textH.Set("Content-Transfer-Encoding", "base64")
	pw, err := altWriter.CreatePart(textH)
	if err != nil {
		return fmt.Errorf("create text/plain part: %w", err)
	}
	if err := writeBase64Chunked(pw, []byte(bodyText)); err != nil {
		return fmt.Errorf("encode text/plain: %w", err)
	}

	htmlH := make(textproto.MIMEHeader)
	htmlH.Set("Content-Type", "text/html; charset=\"UTF-8\"")
	htmlH.Set("Content-Transfer-Encoding", "base64")
	hw, err := altWriter.CreatePart(htmlH)
	if err != nil {
		return fmt.Errorf("create text/html part: %w", err)
	}
	if err := writeBase64Chunked(hw, []byte(bodyHTML)); err != nil {
		return fmt.Errorf("encode text/html: %w", err)
	}
	if err := altWriter.Close(); err != nil {
		return fmt.Errorf("close alt writer: %w", err)
	}
	return nil
}

func writeAttachment(w *multipart.Writer, att models.SendAttachment) error {
	contentType := att.ContentType
	if contentType == "" {
		ext := strings.ToLower(filepath.Ext(att.Filename))
		if mt := mime.TypeByExtension(ext); mt != "" {
			contentType = mt
		} else {
			contentType = "application/octet-stream"
		}
	}

	h := make(textproto.MIMEHeader)
	asciiName := toAsciiSafe(att.Filename)
	if asciiName != att.Filename {
		encodedQ := utils.RFC2231Encode(att.Filename)
		h.Set("Content-Type", fmt.Sprintf("%s; name=\"%s\"", contentType, encodedQ))
		h.Set("Content-Disposition",
			fmt.Sprintf("attachment; filename=\"%s\"; filename*=UTF-8''%s",
				encodedQ, urlEncodeRFC5987(att.Filename)))
	} else {
		h.Set("Content-Type", fmt.Sprintf("%s; name=\"%s\"", contentType, asciiName))
		h.Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", asciiName))
	}
	h.Set("Content-Transfer-Encoding", "base64")

	pw, err := w.CreatePart(h)
	if err != nil {
		return err
	}

	f, err := os.Open(att.LocalPath)
	if err != nil {
		return fmt.Errorf("open attachment file: %w", err)
	}
	defer f.Close()

	if att.Size > largeFileThreshold {
		return streamBase64Encode(pw, f)
	}

	data, err := io.ReadAll(f)
	if err != nil {
		return fmt.Errorf("read attachment file: %w", err)
	}
	return writeBase64Chunked(pw, data)
}

func streamBase64Encode(w io.Writer, r io.Reader) error {
	enc := base64.NewEncoder(base64.StdEncoding, &lineWrapWriter{w: w, lineLen: 76})
	if _, err := io.Copy(enc, r); err != nil {
		return fmt.Errorf("stream base64 encode: %w", err)
	}
	if err := enc.Close(); err != nil {
		return fmt.Errorf("close base64 encoder: %w", err)
	}
	return nil
}

type lineWrapWriter struct {
	w       io.Writer
	lineLen int
	written int
}

func (l *lineWrapWriter) Write(p []byte) (int, error) {
	n := 0
	for len(p) > 0 {
		remaining := l.lineLen - l.written
		if remaining <= 0 {
			if _, err := l.w.Write([]byte("\r\n")); err != nil {
				return n, err
			}
			l.written = 0
			remaining = l.lineLen
		}
		chunk := p
		if len(p) > remaining {
			chunk = p[:remaining]
		}
		nw, err := l.w.Write(chunk)
		if err != nil {
			return n, err
		}
		n += nw
		l.written += nw
		p = p[nw:]
	}
	return n, nil
}

func writeBase64Chunked(w io.Writer, data []byte) error {
	encoded := base64.StdEncoding.EncodeToString(data)
	for i := 0; i < len(encoded); i += 76 {
		end := i + 76
		if end > len(encoded) {
			end = len(encoded)
		}
		if _, err := w.Write([]byte(encoded[i:end])); err != nil {
			return err
		}
		if _, err := w.Write([]byte("\r\n")); err != nil {
			return err
		}
	}
	return nil
}

func toAsciiSafe(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] > 127 || s[i] < 0x20 {
			r, _ := utf8.DecodeRuneInString(s[i:])
			if r > 127 {
				return "attachment" + filepath.Ext(s)
			}
		}
	}
	return s
}

func urlEncodeRFC5987(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= '0' && r <= '9') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= 'a' && r <= 'z') ||
			r == '-' || r == '_' || r == '.' || r == '~' || r == '!' ||
			r == '$' || r == '&' || r == '+' || r == '^' || r == '`' ||
			r == '|' {
			b.WriteRune(r)
		} else {
			buf := make([]byte, 4)
			n := utf8Encode(buf, r)
			for i := 0; i < n; i++ {
				fmt.Fprintf(&b, "%%%02X", buf[i])
			}
		}
	}
	return b.String()
}

func utf8Encode(buf []byte, r rune) int {
	switch {
	case r < 0x80:
		buf[0] = byte(r)
		return 1
	case r < 0x800:
		buf[0] = byte(0xC0 | r>>6)
		buf[1] = byte(0x80 | r&0x3F)
		return 2
	case r < 0x10000:
		buf[0] = byte(0xE0 | r>>12)
		buf[1] = byte(0x80 | (r>>6)&0x3F)
		buf[2] = byte(0x80 | r&0x3F)
		return 3
	default:
		buf[0] = byte(0xF0 | r>>18)
		buf[1] = byte(0x80 | (r>>12)&0x3F)
		buf[2] = byte(0x80 | (r>>6)&0x3F)
		buf[3] = byte(0x80 | r&0x3F)
		return 4
	}
}

func escapeHTML(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	s = strings.ReplaceAll(s, "\"", "&quot;")
	s = strings.ReplaceAll(s, "'", "&#39;")
	return s
}

func stripHTMLTags(s string) string {
	var b strings.Builder
	inTag := false
	for _, r := range s {
		if r == '<' {
			inTag = true
			continue
		}
		if r == '>' {
			inTag = false
			continue
		}
		if !inTag {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var firstErr error
	if c.smtpCli != nil {
		if err := c.smtpCli.Quit(); err != nil && !errors.Is(err, net.ErrClosed) {
			firstErr = err
		}
		c.smtpCli = nil
	}
	if c.conn != nil {
		if err := c.conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			if firstErr == nil {
				firstErr = err
			}
		}
		c.conn = nil
	}
	return firstErr
}

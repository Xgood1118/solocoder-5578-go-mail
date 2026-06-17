package imapclient

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/jhillyerd/enmime"

	"go-mail/internal/config"
	"go-mail/internal/models"
)

type Client struct {
	host         string
	port         int
	username     string
	password     string
	tlsMode      string
	mu           sync.Mutex
	client       *imapclient.Client
	supportsIdle bool
	noopStop     chan struct{}
	connState    string
	lastActivity time.Time
}

func NewClient(cfg *config.AccountConfig, password string) *Client {
	return &Client{
		host:      cfg.IMAPHost,
		port:      cfg.IMAPPort,
		username:  cfg.Username,
		password:  password,
		tlsMode:   cfg.IMAPTLS,
		connState: "closed",
	}
}

func (c *Client) Connect() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connectLocked()
}

func (c *Client) connectLocked() error {
	addr := fmt.Sprintf("%s:%d", c.host, c.port)
	var (
		cl  *imapclient.Client
		err error
	)

	tlsCfg := &tls.Config{
		ServerName: c.host,
	}
	opts := &imapclient.Options{
		TLSConfig: tlsCfg,
	}

	switch strings.ToLower(c.tlsMode) {
	case "ssl":
		cl, err = imapclient.DialTLS(addr, opts)
	case "starttls":
		cl, err = imapclient.DialStartTLS(addr, opts)
	case "none":
		cl, err = imapclient.DialInsecure(addr, nil)
	default:
		return fmt.Errorf("unknown tls mode: %s", c.tlsMode)
	}

	if err != nil {
		return fmt.Errorf("dial: %w", err)
	}

	if err := cl.Login(c.username, c.password).Wait(); err != nil {
		cl.Close()
		return fmt.Errorf("login: %w", err)
	}

	caps, err := cl.Capability().Wait()
	if err == nil {
		c.supportsIdle = caps.Has(imap.CapIdle)
	}

	c.client = cl
	c.connState = "active"
	c.lastActivity = time.Now()

	c.startNoopKeepalive()

	return nil
}

func (c *Client) ensureLoggedIn() error {
	if c.client == nil || c.connState == "closed" {
		return c.connectLocked()
	}

	c.lastActivity = time.Now()
	return nil
}

func (c *Client) startNoopKeepalive() {
	if c.noopStop != nil {
		return
	}
	c.noopStop = make(chan struct{})
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				c.mu.Lock()
				if c.client != nil && c.connState != "closed" {
					_ = c.client.Noop().Wait()
					c.lastActivity = time.Now()
				}
				c.mu.Unlock()
			case <-c.noopStop:
				return
			}
		}
	}()
}

func (c *Client) stopNoopKeepalive() {
	if c.noopStop != nil {
		close(c.noopStop)
		c.noopStop = nil
	}
}

func (c *Client) ListFolders() ([]*models.Folder, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.ensureLoggedIn(); err != nil {
		return nil, err
	}

	mailboxes, err := c.client.List("", "*", nil).Collect()
	if err != nil {
		c.connState = "closed"
		return nil, fmt.Errorf("list: %w", err)
	}

	folders := make([]*models.Folder, 0, len(mailboxes))
	for _, mbox := range mailboxes {
		attrs := make([]string, 0, len(mbox.Attrs))
		for _, a := range mbox.Attrs {
			attrs = append(attrs, string(a))
		}
		folders = append(folders, &models.Folder{
			Name:       mbox.Mailbox,
			Delimiter:  string(mbox.Delim),
			Attributes: attrs,
		})
	}

	c.lastActivity = time.Now()
	c.connState = "idle"
	return folders, nil
}

func (c *Client) SelectFolder(name string, readonly bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.ensureLoggedIn(); err != nil {
		return err
	}

	options := &imap.SelectOptions{
		ReadOnly: readonly,
	}

	_, err := c.client.Select(name, options).Wait()
	if err != nil {
		c.connState = "closed"
		return fmt.Errorf("select: %w", err)
	}

	c.lastActivity = time.Now()
	c.connState = "active"
	return nil
}

func (c *Client) SearchEmails(fromDate, toDate *time.Time, unreadOnly bool, fromAddr string, limit, offset int) ([]uint32, uint32, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.ensureLoggedIn(); err != nil {
		return nil, 0, err
	}

	var criteria imap.SearchCriteria

	if fromDate != nil {
		criteria.Since = *fromDate
	}
	if toDate != nil {
		criteria.Before = toDate.AddDate(0, 0, 1)
	}
	if unreadOnly {
		criteria.NotFlag = []imap.Flag{imap.FlagSeen}
	}
	if fromAddr != "" {
		criteria.Header = []imap.SearchCriteriaHeaderField{
			{Key: "FROM", Value: fromAddr},
		}
	}

	data, err := c.client.UIDSearch(&criteria, nil).Wait()
	if err != nil {
		c.connState = "closed"
		return nil, 0, fmt.Errorf("search: %w", err)
	}

	allUids := data.AllUIDs()
	total := uint32(len(allUids))

	result := make([]uint32, 0, len(allUids))
	for _, u := range allUids {
		result = append(result, uint32(u))
	}

	if offset < 0 {
		offset = 0
	}
	if offset >= len(result) {
		return []uint32{}, total, nil
	}

	end := len(result)
	if limit > 0 && offset+limit < end {
		end = offset + limit
	}

	result = result[offset:end]

	c.lastActivity = time.Now()
	c.connState = "idle"
	return result, total, nil
}

func (c *Client) FetchHeaders(uids []uint32) ([]*models.EmailHeader, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if len(uids) == 0 {
		return []*models.EmailHeader{}, nil
	}

	if err := c.ensureLoggedIn(); err != nil {
		return nil, err
	}

	imapUids := make([]imap.UID, len(uids))
	for i, u := range uids {
		imapUids[i] = imap.UID(u)
	}
	seqSet := imap.UIDSetNum(imapUids...)
	fetchOptions := &imap.FetchOptions{
		Envelope:   true,
		Flags:      true,
		RFC822Size: true,
		UID:        true,
	}

	messages, err := c.client.Fetch(seqSet, fetchOptions).Collect()
	if err != nil {
		c.connState = "closed"
		return nil, fmt.Errorf("fetch headers: %w", err)
	}

	headers := make([]*models.EmailHeader, 0, len(messages))
	for _, msg := range messages {
		h := &models.EmailHeader{
			UID: uint32(msg.UID),
		}

		if env := msg.Envelope; env != nil {
			h.MessageID = env.MessageID
			h.Subject = env.Subject
			h.Date = env.Date

			if len(env.From) > 0 {
				addr := env.From[0]
				if addr.Name != "" {
					h.From = fmt.Sprintf("%s <%s>", addr.Name, addr.Addr())
				} else {
					h.From = addr.Addr()
				}
			}

			h.To = make([]string, 0, len(env.To))
			for _, a := range env.To {
				h.To = append(h.To, a.Addr())
			}

			h.Cc = make([]string, 0, len(env.Cc))
			for _, a := range env.Cc {
				h.Cc = append(h.Cc, a.Addr())
			}

			h.Bcc = make([]string, 0, len(env.Bcc))
			for _, a := range env.Bcc {
				h.Bcc = append(h.Bcc, a.Addr())
			}
		}

		h.Size = uint32(msg.RFC822Size)

		h.Flags = make([]string, 0, len(msg.Flags))
		h.Unread = true
		for _, f := range msg.Flags {
			h.Flags = append(h.Flags, string(f))
			if f == imap.FlagSeen {
				h.Unread = false
			}
		}

		headers = append(headers, h)
	}

	c.lastActivity = time.Now()
	c.connState = "idle"
	return headers, nil
}

func (c *Client) FetchEmail(uid uint32) ([]byte, *models.EmailDetail, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.ensureLoggedIn(); err != nil {
		return nil, nil, err
	}

	seqSet := imap.UIDSetNum(imap.UID(uid))
	fullSection := &imap.FetchItemBodySection{}
	fetchOptions := &imap.FetchOptions{
		BodyStructure: &imap.FetchItemBodyStructure{Extended: true},
		Envelope:      true,
		Flags:         true,
		InternalDate:  true,
		RFC822Size:    true,
		UID:           true,
		BodySection:   []*imap.FetchItemBodySection{fullSection},
	}

	messages, err := c.client.Fetch(seqSet, fetchOptions).Collect()
	if err != nil {
		c.connState = "closed"
		return nil, nil, fmt.Errorf("fetch email: %w", err)
	}

	if len(messages) == 0 {
		return nil, nil, fmt.Errorf("email not found: uid=%d", uid)
	}

	msg := messages[0]
	eml := msg.FindBodySection(fullSection)

	detail := &models.EmailDetail{
		UID:  uint32(msg.UID),
		Size: msg.RFC822Size,
	}

	if env := msg.Envelope; env != nil {
		detail.MessageID = env.MessageID
		detail.Subject = env.Subject
		detail.Date = env.Date

		if len(env.From) > 0 {
			addr := env.From[0]
			if addr.Name != "" {
				detail.From = fmt.Sprintf("%s <%s>", addr.Name, addr.Addr())
			} else {
				detail.From = addr.Addr()
			}
		}

		detail.To = make([]string, 0, len(env.To))
		for _, a := range env.To {
			detail.To = append(detail.To, a.Addr())
		}

		detail.Cc = make([]string, 0, len(env.Cc))
		for _, a := range env.Cc {
			detail.Cc = append(detail.Cc, a.Addr())
		}

		detail.Bcc = make([]string, 0, len(env.Bcc))
		for _, a := range env.Bcc {
			detail.Bcc = append(detail.Bcc, a.Addr())
		}
	}

	for _, f := range msg.Flags {
		switch f {
		case imap.FlagSeen:
			detail.Seen = true
		case imap.FlagFlagged:
			detail.Flagged = true
		case imap.FlagAnswered:
			detail.Answered = true
		case imap.FlagDeleted:
			detail.Deleted = true
		case imap.FlagDraft:
			detail.Draft = true
		}
	}

	if len(eml) > 0 {
		reader := bytes.NewReader(eml)
		env, parseErr := enmime.ReadEnvelope(reader)
		if parseErr == nil {
			detail.TextBody = env.Text
			detail.HTMLBody = env.HTML

			attachments := make([]models.Attachment, 0, len(env.Attachments)+len(env.Inlines))
			for _, att := range env.Attachments {
				attachments = append(attachments, models.Attachment{
					ID:       att.ContentID,
					Filename: att.FileName,
					Size:     int64(len(att.Content)),
					MimeType: att.ContentType,
				})
			}
			for _, att := range env.Inlines {
				attachments = append(attachments, models.Attachment{
					ID:       att.ContentID,
					Filename: att.FileName,
					Size:     int64(len(att.Content)),
					MimeType: att.ContentType,
				})
			}
			detail.Attachments = attachments
			detail.HasAttachment = len(attachments) > 0
		}
	}

	c.lastActivity = time.Now()
	c.connState = "idle"
	return eml, detail, nil
}

func (c *Client) Idle(stopChan <-chan struct{}, onNewMail func(newUids []uint32)) error {
	c.mu.Lock()
	if err := c.ensureLoggedIn(); err != nil {
		c.mu.Unlock()
		return err
	}

	if !c.supportsIdle {
		c.mu.Unlock()
		return fmt.Errorf("server does not support IDLE")
	}

	var lastNumMessages uint32
	if status, err := c.client.Select("INBOX", nil).Wait(); err == nil {
		lastNumMessages = status.NumMessages
	}

	idleCmd, err := c.client.Idle()
	if err != nil {
		c.connState = "closed"
		c.mu.Unlock()
		return fmt.Errorf("idle start: %w", err)
	}
	c.lastActivity = time.Now()
	c.connState = "active"
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		c.connState = "idle"
		c.mu.Unlock()
	}()

	done := make(chan error, 1)
	go func() {
		done <- idleCmd.Wait()
	}()

	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-stopChan:
			if err := idleCmd.Close(); err != nil {
				c.mu.Lock()
				c.connState = "closed"
				c.mu.Unlock()
				return err
			}
			<-done
			return nil

		case <-ticker.C:
			c.mu.Lock()
			if err := idleCmd.Close(); err != nil {
				c.connState = "closed"
				c.mu.Unlock()
				<-done
				return err
			}
			if waitErr := <-done; waitErr != nil {
				c.connState = "closed"
				c.mu.Unlock()
				return waitErr
			}

			status, selectErr := c.client.Select("INBOX", nil).Wait()
			if selectErr == nil && status.NumMessages > lastNumMessages && lastNumMessages > 0 {
				newCount := status.NumMessages - lastNumMessages
				lastSeqSet := imap.SeqSetNum()
				startSeq := status.NumMessages - newCount + 1
				if startSeq < 1 {
					startSeq = 1
				}
				lastSeqSet.AddRange(startSeq, status.NumMessages)
				searchData, searchErr := c.client.UIDSearch(&imap.SearchCriteria{
					SeqNum: []imap.SeqSet{lastSeqSet},
				}, nil).Wait()
				if searchErr == nil {
					uidsImap := searchData.AllUIDs()
					if len(uidsImap) > 0 && onNewMail != nil {
						uids := make([]uint32, len(uidsImap))
						for i, u := range uidsImap {
							uids[i] = uint32(u)
						}
						c.mu.Unlock()
						onNewMail(uids)
						c.mu.Lock()
					}
				}
			}
			if selectErr == nil {
				lastNumMessages = status.NumMessages
			}

			idleCmd, err = c.client.Idle()
			if err != nil {
				c.connState = "closed"
				c.mu.Unlock()
				return fmt.Errorf("idle restart: %w", err)
			}
			c.lastActivity = time.Now()
			done = make(chan error, 1)
			go func() {
				done <- idleCmd.Wait()
			}()
			c.mu.Unlock()

		case err := <-done:
			if err != nil {
				c.mu.Lock()
				c.connState = "closed"
				c.mu.Unlock()
				return fmt.Errorf("idle: %w", err)
			}
			return nil
		}
	}
}

func (c *Client) MarkSeen(uid uint32) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if err := c.ensureLoggedIn(); err != nil {
		return err
	}

	seqSet := imap.UIDSetNum(imap.UID(uid))
	storeFlags := &imap.StoreFlags{
		Op:     imap.StoreFlagsAdd,
		Silent: true,
		Flags:  []imap.Flag{imap.FlagSeen},
	}

	err := c.client.Store(seqSet, storeFlags, nil).Close()
	if err != nil {
		c.connState = "closed"
		return fmt.Errorf("store flags: %w", err)
	}

	c.lastActivity = time.Now()
	c.connState = "idle"
	return nil
}

func (c *Client) Reconnect() error {
	c.mu.Lock()
	oldClient := c.client
	c.client = nil
	c.connState = "closed"
	c.mu.Unlock()

	c.stopNoopKeepalive()

	if oldClient != nil {
		_ = oldClient.Logout().Wait()
	}

	return c.Connect()
}

func (c *Client) Logout() error {
	c.stopNoopKeepalive()

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.client == nil {
		c.connState = "closed"
		return nil
	}

	err := c.client.Logout().Wait()
	c.client = nil
	c.connState = "closed"
	return err
}

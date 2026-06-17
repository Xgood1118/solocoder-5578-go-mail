package utils

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"html"
	"mime"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

func RFC2231Encode(filename string) string {
	hasNonASCII := false
	for _, r := range filename {
		if r > 127 {
			hasNonASCII = true
			break
		}
	}
	if !hasNonASCII {
		return filename
	}

	enc := mime.QEncoding.Encode("UTF-8", filename)
	return enc
}

func RFC2231Decode(s string) string {
	dec := new(mime.WordDecoder)
	decoded, err := dec.DecodeHeader(s)
	if err != nil {
		return s
	}
	return decoded
}

func GenerateID() string {
	b := make([]byte, 8)
	_, err := rand.Read(b)
	if err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func HumanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

func ParseDateRange(from, to string) (time.Time, time.Time, error) {
	layout := "2006-01-02"

	var fromTime, toTime time.Time
	var err error

	if from != "" {
		fromTime, err = time.Parse(layout, from)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid from date: %w", err)
		}
	} else {
		fromTime = time.Date(1970, 1, 1, 0, 0, 0, 0, time.UTC)
	}

	if to != "" {
		toTime, err = time.Parse(layout, to)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("invalid to date: %w", err)
		}
		toTime = toTime.Add(24*time.Hour - time.Second)
	} else {
		toTime = time.Now()
	}

	return fromTime, toTime, nil
}

func SplitAddresses(raw string) []string {
	if raw == "" {
		return []string{}
	}

	parts := strings.Split(raw, ",")
	var result []string
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if trimmed != "" {
			result = append(result, trimmed)
		}
	}
	return result
}

var (
	h1Regex    = regexp.MustCompile(`(?m)^# (.+)$`)
	h2Regex    = regexp.MustCompile(`(?m)^## (.+)$`)
	h3Regex    = regexp.MustCompile(`(?m)^### (.+)$`)
	boldRegex  = regexp.MustCompile(`\*\*(.+?)\*\*`)
	italicRegex = regexp.MustCompile(`\*(.+?)\*`)
	codeRegex  = regexp.MustCompile("`([^`]+)`")
	codeBlockRegex = regexp.MustCompile("```([\\s\\S]*?)```")
	linkRegex  = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
)

func MarkdownToHTML(md string) string {
	md = codeBlockRegex.ReplaceAllStringFunc(md, func(m string) string {
		inner := codeBlockRegex.FindStringSubmatch(m)[1]
		inner = strings.Trim(inner, "\n")
		return "<pre><code>" + html.EscapeString(inner) + "</code></pre>"
	})

	lines := strings.Split(md, "\n")
	var result []string
	inParagraph := false
	var paraLines []string

	flushParagraph := func() {
		if inParagraph && len(paraLines) > 0 {
			content := strings.Join(paraLines, " ")
			content = processInline(content)
			result = append(result, "<p>"+content+"</p>")
			paraLines = nil
			inParagraph = false
		}
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)

		if trimmed == "" {
			flushParagraph()
			continue
		}

		if h3Regex.MatchString(line) {
			flushParagraph()
			m := h3Regex.FindStringSubmatch(line)
			result = append(result, "<h3>"+processInline(m[1])+"</h3>")
			continue
		}
		if h2Regex.MatchString(line) {
			flushParagraph()
			m := h2Regex.FindStringSubmatch(line)
			result = append(result, "<h2>"+processInline(m[1])+"</h2>")
			continue
		}
		if h1Regex.MatchString(line) {
			flushParagraph()
			m := h1Regex.FindStringSubmatch(line)
			result = append(result, "<h1>"+processInline(m[1])+"</h1>")
			continue
		}

		if strings.HasPrefix(trimmed, "<pre>") {
			flushParagraph()
			result = append(result, line)
			continue
		}

		inParagraph = true
		paraLines = append(paraLines, trimmed)
	}
	flushParagraph()

	return strings.Join(result, "\n")
}

func processInline(s string) string {
	s = html.EscapeString(s)
	s = linkRegex.ReplaceAllStringFunc(s, func(m string) string {
		parts := linkRegex.FindStringSubmatch(m)
		return fmt.Sprintf(`<a href="%s" target="_blank">%s</a>`, html.EscapeString(parts[2]), parts[1])
	})
	s = codeRegex.ReplaceAllString(s, "<code>$1</code>")
	s = boldRegex.ReplaceAllString(s, "<strong>$1</strong>")
	s = italicRegex.ReplaceAllString(s, "<em>$1</em>")
	s = strings.ReplaceAll(s, "\n", "<br>")
	return s
}

var textExtensions = map[string]bool{
	".txt":  true,
	".md":   true,
	".log":  true,
	".csv":  true,
	".json": true,
	".xml":  true,
	".html": true,
	".htm":  true,
	".css":  true,
	".js":   true,
	".ts":   true,
	".jsx":  true,
	".tsx":  true,
	".py":   true,
	".go":   true,
	".java": true,
	".c":    true,
	".h":    true,
	".cpp":  true,
	".hpp":  true,
	".cs":   true,
	".rb":   true,
	".php":  true,
	".sh":   true,
	".bat":  true,
	".yml":  true,
	".yaml": true,
	".toml": true,
	".ini":  true,
	".conf": true,
	".sql":  true,
	".rtf":  true,
}

func IsTextFile(filename string) bool {
	ext := strings.ToLower(filepath.Ext(filename))
	return textExtensions[ext]
}

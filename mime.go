package main

import (
	"encoding/base64"
	"html"
	"regexp"
	"strings"
	"unicode/utf8"

	"google.golang.org/api/gmail/v1"
)

// parseMessage converts a Gmail API message (format=full) to our Email.
func parseMessage(m *gmail.Message) *Email {
	e := &Email{
		ID:           m.Id,
		ThreadID:     m.ThreadId,
		Snippet:      html.UnescapeString(m.Snippet),
		InternalDate: m.InternalDate,
		GmailLabels:  m.LabelIds,
	}
	if m.Payload == nil {
		return e
	}
	for _, h := range m.Payload.Headers {
		switch strings.ToLower(h.Name) {
		case "from":
			e.From = h.Value
		case "to":
			e.To = h.Value
		case "cc":
			e.Cc = h.Value
		case "subject":
			e.Subject = h.Value
		case "date":
			e.Date = h.Value
		}
	}
	e.Body = extractBody(m.Payload)
	return e
}

// extractBody returns the message text: the first text/plain part, or the
// first text/html part converted to text. Attachments are skipped.
func extractBody(root *gmail.MessagePart) string {
	var plain, htmlBody string
	var walk func(p *gmail.MessagePart)
	walk = func(p *gmail.MessagePart) {
		if p == nil || p.Filename != "" {
			return
		}
		mt := strings.ToLower(p.MimeType)
		switch {
		case strings.HasPrefix(mt, "multipart/"):
			for _, c := range p.Parts {
				walk(c)
			}
		case mt == "text/plain" && plain == "":
			plain = decodeBody(p.Body)
		case mt == "text/html" && htmlBody == "":
			htmlBody = decodeBody(p.Body)
		}
	}
	walk(root)
	if strings.TrimSpace(plain) != "" {
		return normalizeWhitespace(plain)
	}
	return htmlToText(htmlBody)
}

// decodeBody decodes Gmail's base64url body data. Non-UTF-8 content is
// treated as ISO-8859-1, the most common legacy charset in pt-BR mail.
func decodeBody(b *gmail.MessagePartBody) string {
	if b == nil || b.Data == "" {
		return ""
	}
	raw, err := base64.URLEncoding.DecodeString(b.Data)
	if err != nil {
		raw, err = base64.RawURLEncoding.DecodeString(b.Data)
		if err != nil {
			return ""
		}
	}
	if utf8.Valid(raw) {
		return string(raw)
	}
	runes := make([]rune, len(raw))
	for i, c := range raw {
		runes[i] = rune(c)
	}
	return string(runes)
}

var (
	reDropBlocks = regexp.MustCompile(`(?is)<(script|style|head)\b[^>]*>.*?</(script|style|head)\s*>`)
	reLineBreak  = regexp.MustCompile(`(?i)<(br|/p|/div|/tr|/li|/h[1-6])\b[^>]*>`)
	reTag        = regexp.MustCompile(`(?s)<[^>]*>`)
)

func htmlToText(s string) string {
	if s == "" {
		return ""
	}
	s = reDropBlocks.ReplaceAllString(s, " ")
	s = reLineBreak.ReplaceAllString(s, "\n")
	s = reTag.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	return normalizeWhitespace(s)
}

// normalizeWhitespace collapses runs of spaces inside each line and blank
// lines between them, which shrinks HTML-heavy mail a lot.
func normalizeWhitespace(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, " ", " ")
	var out []string
	blank := false
	for _, line := range strings.Split(s, "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" {
			if !blank && len(out) > 0 {
				out = append(out, "")
			}
			blank = true
			continue
		}
		blank = false
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

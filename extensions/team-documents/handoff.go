package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/team-documents/internal/documents"
)

var (
	closingTag = regexp.MustCompile(`</persona-project-document(?:-\d+)?>`)
	controlC1  = regexp.MustCompile(`[\x{7f}-\x{9f}]`)
	contextTag = regexp.MustCompile(`(?i)-(?:context|file)\b`)
)

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 32 || r >= 127 && r <= 159 })
}

func needsEncoding(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return r < 32 && r != '\n' && r != '\t' || r >= 127 && r <= 159
	}) || strings.Contains(s, "<") && contextTag.MatchString(s)
}

// Keep the original envelope, including whitespace. A terminal control or a
// context/file marker must reach the Agent as data, not as terminal input or
// a request for the Hub to substitute another object.
func documentText(r documents.Revision) string {
	source := struct {
		documents.Approval
		Encoding string `json:"content_encoding,omitempty"`
	}{Approval: r.Approval()}
	body := r.Content
	if needsEncoding(body) {
		source.Encoding = "json-string"
		raw, _ := json.Marshal(body) // Also escapes '<'.
		body = controlC1.ReplaceAllStringFunc(string(raw), func(s string) string {
			r, _ := utf8.DecodeRuneInString(s)
			return fmt.Sprintf(`\u%04x`, r)
		})
	}
	ends := map[string]bool{}
	for _, tag := range closingTag.FindAllString(body, -1) {
		ends[tag] = true
	}
	boundary := "persona-project-document"
	for i := 1; ends["</"+boundary+">"]; i++ {
		boundary = fmt.Sprintf("persona-project-document-%d", i)
	}
	metadata, _ := json.Marshal(source)
	return fmt.Sprintf("<%s>\n%s\n\n%s\n</%s>", boundary, metadata, body, boundary)
}

var hubClient = &http.Client{
	Timeout:       45 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Start a new personal work session on exactly the selected target. No resume,
// launcher substitution, permission overrides, additional tools or secrets.
func (a *app) start(ctx context.Context, id, instruction string, r documents.Revision, t labels) string {
	prompt := documentText(r)
	if instruction != "" {
		prompt = instruction + "\n\n" + prompt
	}
	raw, err := json.Marshal(map[string]any{
		"machine_id": a.target.Machine, "cwd": a.target.Cwd, "launcher": a.target.Launcher,
		"agent_type": a.target.Agent, "work_session": true, "prompt": prompt,
		"name_hint": fmt.Sprintf("%s / %s r%d", r.Project, r.Document, r.Number),
	})
	if err != nil {
		return t.refused
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(a.hub.URL, "/")+"/api/v1/sessions", bytes.NewReader(raw))
	if err != nil {
		return t.refused
	}
	req.Header.Set("Authorization", "Bearer "+a.hub.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Persona-Op-Id", id)
	res, err := hubClient.Do(req)
	if err != nil {
		return t.unknown
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusBadRequest || res.StatusCode == http.StatusUnauthorized ||
		res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusNotFound {
		return t.refused
	}
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated {
		return t.unknown
	}
	var receipt struct {
		Session struct {
			ID string `json:"session_id"`
		} `json:"session"`
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil || json.Unmarshal(data, &receipt) != nil || strings.TrimSpace(receipt.Session.ID) == "" {
		return t.unknown
	}
	return t.started
}

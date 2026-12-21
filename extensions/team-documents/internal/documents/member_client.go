package documents

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const MaxBytes = 256 << 10

// A JSON escape can occupy six bytes for one byte of ASCII text.
const memberReplyBytes = 6*MaxBytes + 4096

var (
	ErrUnauthorized = errors.New("project member credential was rejected (HTTP 401)")
	ErrForbidden    = errors.New("project member role does not permit this action (HTTP 403)")
	ErrNotFound     = errors.New("project document or revision was not found (HTTP 404)")
	ErrReceipt      = errors.New("project service returned an invalid revision receipt")
)

type Client struct {
	base  *url.URL
	token string
	http  *http.Client
}

func NewClient(baseURL, token string) (*Client, error) {
	base, err := url.Parse(baseURL)
	if err != nil || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.ForceQuery || strings.Contains(baseURL, "#") ||
		(base.Scheme != "https" && (base.Scheme != "http" || !strings.EqualFold(base.Hostname(), "localhost") && !net.ParseIP(base.Hostname()).IsLoopback())) {
		return nil, errors.New("set the project service URL to HTTPS or local HTTP")
	}
	credential, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(credential) != 32 || len(token) != base64.RawURLEncoding.EncodedLen(32) {
		return nil, errors.New("invalid project member token")
	}
	return &Client{base: base, token: token, http: &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func ValidID(s string) bool {
	if len(s) == 0 || len(s) > 100 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func ValidDigest(s string) bool {
	if len(s) != sha256.Size*2 || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func validMemberContent(s string) bool {
	return len(s) > 0 && len(s) <= MaxBytes && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func (c *Client) Publish(ctx context.Context, project, document string, expected int64, content string) (Revision, error) {
	if expected < 0 || expected == math.MaxInt64 {
		return Revision{}, errors.New("invalid expected revision")
	}
	if !validMemberContent(content) {
		return Revision{}, errors.New("document must contain 1 to 262144 bytes of UTF-8 text without NUL bytes")
	}
	body := struct {
		Expected int64  `json:"expected_revision"`
		Content  string `json:"content"`
	}{expected, content}
	rev, err := c.request(ctx, project, document, expected+1, "revisions", body, http.StatusCreated)
	if err != nil {
		return Revision{}, err
	}
	if rev.Content != content || rev.ApprovedBy != "" {
		return Revision{}, ErrReceipt
	}
	return rev, nil
}

func (c *Client) Read(ctx context.Context, project, document string, revision int64) (Revision, error) {
	if revision < 1 {
		return Revision{}, errors.New("specify a positive revision number")
	}
	return c.request(ctx, project, document, revision, "revisions/"+strconv.FormatInt(revision, 10), nil, http.StatusOK)
}

func (c *Client) Approve(ctx context.Context, project, document string, revision int64, digest string) (Revision, error) {
	if !ValidDigest(digest) {
		return Revision{}, errors.New("specify the reviewed SHA-256 as 64 lowercase hexadecimal digits")
	}
	reviewed, err := c.Read(ctx, project, document, revision)
	if err != nil {
		return Revision{}, err
	}
	if reviewed.SHA256 != digest {
		return Revision{}, errors.New("the revision differs from the reviewed SHA-256")
	}
	// Even an already-approved revision must go through the service's head and role checks.
	body := struct {
		Revision int64 `json:"revision"`
	}{revision}
	rev, err := c.request(ctx, project, document, revision, "approvals", body, http.StatusOK)
	if err != nil {
		return Revision{}, err
	}
	if rev.SHA256 != digest || rev.Author != reviewed.Author || rev.ApprovedAt == nil ||
		(reviewed.ApprovedAt != nil && (rev.ApprovedBy != reviewed.ApprovedBy || !rev.ApprovedAt.Equal(*reviewed.ApprovedAt))) {
		return Revision{}, ErrReceipt
	}
	return rev, nil
}

func (c *Client) request(ctx context.Context, project, document string, number int64, path string, payload any, want int) (Revision, error) {
	if !ValidID(project) || !ValidID(document) {
		return Revision{}, errors.New("invalid project or document ID")
	}
	endpoint := c.base.JoinPath("v1", "projects", project, "documents", document, path)
	raw, err := c.do(ctx, endpoint, payload, want, memberReplyBytes)
	if err != nil {
		return Revision{}, err
	}
	var rev Revision
	if err := json.Unmarshal(raw, &rev); err != nil || rev.Project != project || rev.Document != document ||
		rev.Number < 1 || (number != 0 && rev.Number != number) ||
		!ValidID(rev.Author) || !validMemberContent(rev.Content) || (rev.ApprovedAt == nil) != (rev.ApprovedBy == "") ||
		(rev.ApprovedAt != nil && (!ValidID(rev.ApprovedBy) || rev.ApprovedAt.IsZero())) {
		return Revision{}, ErrReceipt
	}
	sum := sha256.Sum256([]byte(rev.Content))
	if rev.SHA256 != hex.EncodeToString(sum[:]) {
		return Revision{}, ErrReceipt
	}
	return rev, nil
}

func (c *Client) do(ctx context.Context, endpoint *url.URL, payload any, want, limit int) ([]byte, error) {
	method := http.MethodGet
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, errors.New("cannot encode the project document request")
		}
		body, method = bytes.NewReader(raw), http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint.String(), body)
	if err != nil {
		return nil, errors.New("invalid project service request")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, errors.New("could not reach the project service; check the revision before retrying a write")
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		return nil, memberStatusError(resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil || len(raw) > limit {
		return nil, ErrReceipt
	}
	return raw, nil
}

func memberStatusError(status int) error {
	switch status {
	case http.StatusUnauthorized:
		return ErrUnauthorized
	case http.StatusForbidden:
		return ErrForbidden
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusConflict:
		return errors.New("document head changed; review the current revision before retrying (HTTP 409)")
	default:
		return fmt.Errorf("unexpected project service response (HTTP %d)", status)
	}
}

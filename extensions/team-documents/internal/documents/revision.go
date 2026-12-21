// Package documents defines the shared service receipts and the project member client.
package documents

import "time"

type Revision struct {
	Project    string     `json:"project"`
	Document   string     `json:"document"`
	Number     int64      `json:"revision"`
	Content    string     `json:"content"`
	SHA256     string     `json:"sha256"`
	Author     string     `json:"author"`
	ApprovedBy string     `json:"approved_by,omitempty"`
	ApprovedAt *time.Time `json:"approved_at,omitempty"`
}

// Approval carries the provenance needed to choose and later verify a pinned revision.
type Approval struct {
	Project    string    `json:"project"`
	Document   string    `json:"document"`
	Number     int64     `json:"revision"`
	SHA256     string    `json:"sha256"`
	Author     string    `json:"author"`
	ApprovedBy string    `json:"approved_by"`
	ApprovedAt time.Time `json:"approved_at"`
}

type Page struct {
	Items []Approval `json:"items"`
	Next  string     `json:"next,omitempty"`
}

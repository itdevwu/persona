package documents

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/url"
	"strconv"
)

const catalogBytes = 128 << 10

// Catalog returns one approved revision per document, never the document text.
func (c *Client) Catalog(ctx context.Context, project, after string) (Page, error) {
	if !ValidID(project) || after != "" && !ValidID(after) {
		return Page{}, ErrReceipt
	}
	endpoint := c.base.JoinPath("v1", "projects", project, "documents")
	if after != "" {
		endpoint.RawQuery = url.Values{"after": {after}}.Encode()
	}
	return c.page(ctx, endpoint, project, "", after, 0)
}

// History lists approvals newest first, excluding the supplied revision.
func (c *Client) History(ctx context.Context, project, document, before string) (Page, error) {
	if !ValidID(project) || !ValidID(document) {
		return Page{}, ErrReceipt
	}
	endpoint := c.base.JoinPath("v1", "projects", project, "documents", document, "approvals")
	var upper int64
	if before != "" {
		n, err := strconv.ParseInt(before, 10, 64)
		if err != nil || n <= 0 || before != strconv.FormatInt(n, 10) {
			return Page{}, ErrReceipt
		}
		upper = n
		endpoint.RawQuery = url.Values{"before": {before}}.Encode()
	}
	return c.page(ctx, endpoint, project, document, "", upper)
}

func (c *Client) page(ctx context.Context, endpoint *url.URL, project, document, after string, before int64) (Page, error) {
	raw, err := c.do(ctx, endpoint, nil, http.StatusOK, catalogBytes)
	if err != nil {
		return Page{}, err
	}
	var page Page
	// In particular, reject a body returned on a metadata-only route.
	if json.Unmarshal(raw, &page, json.RejectUnknownMembers(true)) != nil || page.Items == nil || len(page.Items) > 100 {
		return Page{}, ErrReceipt
	}
	var last string
	for _, item := range page.Items {
		if item.Project != project || !ValidID(item.Document) || item.Number <= 0 || !ValidDigest(item.SHA256) ||
			!ValidID(item.Author) || !ValidID(item.ApprovedBy) || item.ApprovedAt.IsZero() {
			return Page{}, ErrReceipt
		}
		if document == "" {
			if item.Document <= after {
				return Page{}, ErrReceipt
			}
			after, last = item.Document, item.Document
		} else {
			if item.Document != document || before != 0 && item.Number >= before {
				return Page{}, ErrReceipt
			}
			before, last = item.Number, strconv.FormatInt(item.Number, 10)
		}
	}
	if page.Next != "" && page.Next != last {
		return Page{}, ErrReceipt
	}
	return page, nil
}

func (r Revision) Approval() Approval {
	a := Approval{Project: r.Project, Document: r.Document, Number: r.Number, SHA256: r.SHA256, Author: r.Author, ApprovedBy: r.ApprovedBy}
	if r.ApprovedAt != nil {
		a.ApprovedAt = r.ApprovedAt.UTC()
	}
	return a
}

// Latest also works on servers predating the metadata-only catalog.
func (c *Client) Latest(ctx context.Context, project, document string) (Revision, error) {
	r, err := c.request(ctx, project, document, 0, "approved", nil, http.StatusOK)
	if err != nil {
		return Revision{}, err
	}
	if r.ApprovedAt == nil {
		return Revision{}, ErrReceipt
	}
	return r, nil
}

// Pinned rechecks membership, approval and the original bytes. Read alone also
// permits unapproved drafts, and /approved may now name a different revision.
func (c *Client) Pinned(ctx context.Context, selected Approval) (Revision, error) {
	r, err := c.Read(ctx, selected.Project, selected.Document, selected.Number)
	if err != nil {
		return Revision{}, err
	}
	selected.ApprovedAt = selected.ApprovedAt.UTC()
	if r.ApprovedAt == nil || r.Approval() != selected {
		return Revision{}, ErrReceipt
	}
	return r, nil
}

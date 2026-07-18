package paperless

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/guillermo/paperless-ai/services/documentanalyzer"
)

// Client is a token-authenticated Paperless-ngx API client.
type Client struct {
	base  string
	token string
	http  *http.Client
}

// New constructs a Paperless client with a bounded HTTP timeout.
func New(base, token string, timeout time.Duration) *Client {
	return &Client{base: strings.TrimRight(base, "/"), token: token, http: &http.Client{Timeout: timeout}}
}

func (c *Client) request(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Token "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 5<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("paperless %s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("decode paperless response: %w", err)
		}
	}
	return nil
}

// Tag is a Paperless document tag.
type Tag struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// NamedObject is a Paperless correspondent or document type.
type NamedObject struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type documentRecord struct {
	ID               int    `json:"id"`
	Title            string `json:"title"`
	Created          string `json:"created"`
	Content          string `json:"content"`
	Tags             []int  `json:"tags"`
	Correspondent    *int   `json:"correspondent"`
	DocumentType     *int   `json:"document_type"`
	Checksum         string `json:"checksum"`
	OriginalFileName string `json:"original_file_name"`
}

type page[T any] struct {
	Count   int    `json:"count"`
	Next    string `json:"next"`
	Results []T    `json:"results"`
}

// DocumentPage contains one API page of domain documents.
type DocumentPage struct {
	Total     int
	Next      string
	Documents []documentanalyzer.Document
}

func toDocument(record documentRecord) documentanalyzer.Document {
	return documentanalyzer.Document{
		ID: record.ID, Title: record.Title, Created: record.Created, Content: record.Content,
		Tags: record.Tags, Correspondent: record.Correspondent, DocumentType: record.DocumentType,
		Checksum: record.Checksum, OriginalFileName: record.OriginalFileName,
	}
}

// DocumentsPage fetches the first page or the supplied next-page URL.
func (c *Client) DocumentsPage(ctx context.Context, next string, pageSize int) (DocumentPage, error) {
	path := next
	if path == "" {
		path = "/api/documents/?page_size=" + strconv.Itoa(pageSize) + "&ordering=id"
	}
	if strings.HasPrefix(path, c.base) {
		path = strings.TrimPrefix(path, c.base)
	}
	var result page[documentRecord]
	if err := c.request(ctx, http.MethodGet, path, nil, &result); err != nil {
		return DocumentPage{}, err
	}
	documents := make([]documentanalyzer.Document, len(result.Results))
	for i, record := range result.Results {
		documents[i] = toDocument(record)
	}
	return DocumentPage{Total: result.Count, Next: result.Next, Documents: documents}, nil
}

// Document fetches the latest full representation of one document.
func (c *Client) Document(ctx context.Context, id int) (documentanalyzer.Document, error) {
	var result documentRecord
	err := c.request(ctx, http.MethodGet, fmt.Sprintf("/api/documents/%d/", id), nil, &result)
	return toDocument(result), err
}

// Tags lists Paperless tags.
func (c *Client) Tags(ctx context.Context) ([]Tag, error) {
	var result page[Tag]
	err := c.request(ctx, http.MethodGet, "/api/tags/?page_size=1000&ordering=name", nil, &result)
	return result.Results, err
}

// EnsureTags resolves tag names and creates any missing tags.
func (c *Client) EnsureTags(ctx context.Context, names []string) (map[string]int, error) {
	existing, err := c.Tags(ctx)
	if err != nil {
		return nil, err
	}
	ids := map[string]int{}
	for _, tag := range existing {
		ids[strings.ToLower(tag.Name)] = tag.ID
	}
	for _, name := range names {
		if _, ok := ids[strings.ToLower(name)]; ok {
			continue
		}
		var created Tag
		if err := c.request(ctx, http.MethodPost, "/api/tags/", map[string]string{"name": name}, &created); err != nil {
			return nil, fmt.Errorf("create tag %q: %w", name, err)
		}
		ids[strings.ToLower(name)] = created.ID
	}
	return ids, nil
}

// NamedObjects lists named Paperless resources of the requested API kind.
func (c *Client) NamedObjects(ctx context.Context, kind string) ([]NamedObject, error) {
	var result page[NamedObject]
	err := c.request(ctx, http.MethodGet, "/api/"+kind+"/?page_size=1000&ordering=name", nil, &result)
	return result.Results, err
}

// CreateNamedObject explicitly creates a correspondent or document type.
// Normal processing should prefer reusing NamedObjects and call this only under
// an approved creation policy.
func (c *Client) CreateNamedObject(ctx context.Context, kind, name string) (NamedObject, error) {
	var created NamedObject
	err := c.request(ctx, http.MethodPost, "/api/"+kind+"/", map[string]string{"name": strings.TrimSpace(name)}, &created)
	return created, err
}

// UpdateDocument applies a narrow PATCH to one document.
func (c *Client) UpdateDocument(ctx context.Context, id int, fields map[string]any) error {
	return c.request(ctx, http.MethodPatch, fmt.Sprintf("/api/documents/%d/", id), fields, nil)
}

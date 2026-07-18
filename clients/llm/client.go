package llm

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"text/template"
	"time"

	"github.com/guillermo/paperless-ai/services/documentanalyzer"
)

const proposalSchema = `{"type":"object","properties":{"title":{"type":["string","null"]},"document_date":{"type":["string","null"],"pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"correspondent_name":{"type":["string","null"]},"document_type_name":{"type":["string","null"]},"follow_up":{"type":"object","properties":{"required":{"type":"boolean"},"summary":{"type":"string"},"due_date":{"type":["string","null"],"pattern":"^\\d{4}-\\d{2}-\\d{2}$"},"question":{"type":"string"}},"required":["required","summary","question"]},"confidence":{"type":"number","minimum":0,"maximum":1},"evidence":{"type":"array","items":{"type":"string"}}},"required":["title","document_date","correspondent_name","document_type_name","follow_up","confidence","evidence"]}`

//go:embed prompts/*.tmpl
var promptFiles embed.FS

var promptTemplates = template.Must(template.New("prompts").Funcs(template.FuncMap{"join": strings.Join}).ParseFS(promptFiles, "prompts/*.tmpl"))

// Client sends document analysis requests to an OpenAI-compatible model server.
type Client struct {
	base  string
	model string
	http  *http.Client
}

// New constructs a model client for the supplied endpoint and model ID.
func New(base, model string, timeout time.Duration) *Client {
	return &Client{base: strings.TrimRight(base, "/"), model: model, http: &http.Client{Timeout: timeout}}
}

// Analyze renders the embedded prompts and decodes one structured proposal.
func (c *Client) Analyze(ctx context.Context, document documentanalyzer.Document, maxChars int) (documentanalyzer.Proposal, error) {
	content := compactContent(document.Content, maxChars)
	system, err := renderPrompt("system.tmpl", nil)
	if err != nil {
		return documentanalyzer.Proposal{}, err
	}
	user, err := renderPrompt("user.tmpl", struct {
		Schema   string
		Document documentanalyzer.Document
		Content  string
	}{Schema: proposalSchema, Document: document, Content: content})
	if err != nil {
		return documentanalyzer.Proposal{}, err
	}
	payload := map[string]any{
		"model": c.model, "stream": false,
		"messages":        []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": user}},
		"response_format": map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "paperless_petra_proposal", "strict": true, "schema": json.RawMessage(proposalSchema)}},
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return documentanalyzer.Proposal{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/chat/completions", bytes.NewReader(data))
	if err != nil {
		return documentanalyzer.Proposal{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return documentanalyzer.Proposal{}, err
	}
	defer resp.Body.Close()
	responseData, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return documentanalyzer.Proposal{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return documentanalyzer.Proposal{}, fmt.Errorf("model HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(responseData)))
	}
	var response struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(responseData, &response); err != nil {
		return documentanalyzer.Proposal{}, err
	}
	if len(response.Choices) == 0 {
		return documentanalyzer.Proposal{}, errors.New("model returned no choices")
	}
	var proposal documentanalyzer.Proposal
	if err := json.Unmarshal([]byte(response.Choices[0].Message.Content), &proposal); err != nil {
		return documentanalyzer.Proposal{}, fmt.Errorf("model returned invalid proposal: %w", err)
	}
	return proposal, nil
}

func renderPrompt(name string, data any) (string, error) {
	var output bytes.Buffer
	if err := promptTemplates.ExecuteTemplate(&output, name, data); err != nil {
		return "", fmt.Errorf("render %s: %w", name, err)
	}
	return strings.TrimSpace(output.String()), nil
}

func compactContent(content string, maxChars int) string {
	if maxChars <= 0 || len(content) <= maxChars {
		return content
	}
	head := maxChars * 3 / 4
	tail := maxChars - head
	return content[:head] + "\n[OCR middle truncated]\n" + content[len(content)-tail:]
}

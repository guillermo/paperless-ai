package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/guillermo/paperless-ai/services/documentanalyzer"
)

func TestClientRequestsStructuredProposalAndLanguageRules(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Model    string `json:"model"`
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
			ResponseFormat json.RawMessage `json:"response_format"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Fatal(err)
		}
		if request.Model != "test-model" || len(request.ResponseFormat) == 0 {
			t.Fatalf("unexpected request: %#v", request)
		}
		system := request.Messages[0].Content
		for _, rule := range []string{"Translate German document titles to English", "Keep Spanish document titles in Spanish", "never the recipient", "primary genre or form", "Never return or create placeholder names"} {
			if !strings.Contains(system, rule) {
				t.Fatalf("system prompt does not contain %q", rule)
			}
		}
		user := request.Messages[1].Content
		for _, value := range []string{"Allowed correspondents: Example Bank, Example Agency", "Allowed document types: Invoice, Letter"} {
			if !strings.Contains(user, value) {
				t.Fatalf("user prompt does not contain %q", value)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"title\":\"Invoice March\",\"document_date\":\"2026-03-14\",\"correspondent_name\":null,\"document_type_name\":\"Invoice\",\"follow_up\":{\"required\":false,\"summary\":\"\",\"due_date\":null,\"question\":\"\"},\"confidence\":0.91,\"evidence\":[]}"}}]}`))
	}))
	defer server.Close()

	client := New(server.URL, "test-model", time.Second)
	proposal, err := client.Analyze(context.Background(), documentanalyzer.Document{ID: 7, Content: "invoice", CorrespondentNames: []string{"Example Bank", "Example Agency"}, DocumentTypeNames: []string{"Invoice", "Letter"}}, 5000)
	if err != nil {
		t.Fatal(err)
	}
	if proposal.Title == nil || *proposal.Title != "Invoice March" {
		t.Fatalf("proposal = %#v", proposal)
	}
}

func TestCompactContentKeepsHeadAndTail(t *testing.T) {
	content := "HEAD" + strings.Repeat("x", 100) + "TAIL"
	compacted := compactContent(content, 20)
	if !strings.HasPrefix(compacted, "HEAD") || !strings.HasSuffix(compacted, "TAIL") || !strings.Contains(compacted, "[OCR middle truncated]") {
		t.Fatalf("compacted content = %q", compacted)
	}
}

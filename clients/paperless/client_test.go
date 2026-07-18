package paperless

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDocumentsPageUsesTokenAndPreservesPagination(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Token secret" {
			t.Fatalf("authorization = %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"count":2,"next":"/api/documents/?page=2","results":[{"id":1,"title":"one","tags":[]}]}`))
	}))
	defer server.Close()

	client := New(server.URL, "secret", time.Second)
	page, err := client.DocumentsPage(context.Background(), "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 || page.Next == "" || len(page.Documents) != 1 || page.Documents[0].ID != 1 {
		t.Fatalf("page = %#v", page)
	}
}

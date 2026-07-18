package workflow

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/guillermo/paperless-ai/clients/paperless"
	"github.com/guillermo/paperless-ai/services/documentanalyzer"
)

type fakePaperless struct{ documents []documentanalyzer.Document }

func (f *fakePaperless) DocumentsPage(context.Context, string, int) (paperless.DocumentPage, error) {
	return paperless.DocumentPage{Total: len(f.documents), Documents: f.documents}, nil
}
func (f *fakePaperless) EnsureTags(context.Context, []string) (map[string]int, error) {
	return map[string]int{"ai": 99, "ai title": 100}, nil
}
func (f *fakePaperless) NamedObjects(context.Context, string) ([]paperless.NamedObject, error) {
	return nil, nil
}
func (f *fakePaperless) Document(_ context.Context, id int) (documentanalyzer.Document, error) {
	for _, document := range f.documents {
		if document.ID == id {
			return document, nil
		}
	}
	return documentanalyzer.Document{}, nil
}
func (f *fakePaperless) UpdateDocument(context.Context, int, map[string]any) error { return nil }
func (f *fakePaperless) CreateNamedObject(_ context.Context, _ string, name string) (paperless.NamedObject, error) {
	return paperless.NamedObject{ID: 1, Name: name}, nil
}

type concurrentAnalyzer struct {
	active atomic.Int32
	max    atomic.Int32
}

func (a *concurrentAnalyzer) Analyze(context.Context, documentanalyzer.Document) (documentanalyzer.Proposal, error) {
	active := a.active.Add(1)
	for {
		current := a.max.Load()
		if active <= current || a.max.CompareAndSwap(current, active) {
			break
		}
	}
	time.Sleep(20 * time.Millisecond)
	a.active.Add(-1)
	return documentanalyzer.Proposal{Confidence: 0.9}, nil
}

func TestWorkflowSchedulesPerDocumentProcessorsConcurrently(t *testing.T) {
	client := &fakePaperless{documents: []documentanalyzer.Document{{ID: 1}, {ID: 2}, {ID: 3}}}
	analyzer := &concurrentAnalyzer{}
	runner := New(client, analyzer)
	processed := 0
	for event := range runner.Run(context.Background(), Options{AITag: "AI", FieldTags: map[string]string{"title": "AI title"}, PageSize: 100, QueueSize: 2, Concurrency: 2, DryRun: true, Confidence: 0.5}) {
		if event.Kind == "complete" {
			processed = event.Processed
		}
		if event.Terminal {
			t.Fatal(event.Err)
		}
	}
	if processed != 3 || analyzer.max.Load() < 2 {
		t.Fatalf("processed=%d max_concurrency=%d", processed, analyzer.max.Load())
	}
}

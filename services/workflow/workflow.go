package workflow

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/guillermo/paperless-ai/clients/paperless"
	"github.com/guillermo/paperless-ai/services/documentanalyzer"
	"github.com/guillermo/paperless-ai/services/documentprocessor"
)

// Paperless is the combined listing and per-document API required by Workflow.
type Paperless interface {
	documentprocessor.Paperless
	DocumentsPage(context.Context, string, int) (paperless.DocumentPage, error)
	EnsureTags(context.Context, []string) (map[string]int, error)
	NamedObjects(context.Context, string) ([]paperless.NamedObject, error)
}

// ApproveFunc decides whether a valid document proposal may be applied.
type ApproveFunc = documentprocessor.ApproveFunc

// FailureFunc enriches model failures, typically with a buffered server log.
type FailureFunc = documentprocessor.FailureFunc

// Options controls document selection, scheduling, and processing policy.
type Options struct {
	AITag          string
	FieldTags      map[string]string
	StatePath      string
	Model          string
	Confidence     float64
	PageSize       int
	QueueSize      int
	Concurrency    int
	DocumentID     int
	MinDocumentID  int
	Limit          int
	DryRun         bool
	ApplyAll       bool
	Reprocess      bool
	Approve        ApproveFunc
	OnModelFailure FailureFunc
}

// Event describes one observable workflow action.
type Event struct {
	Kind        string
	Document    documentanalyzer.Document
	Proposal    documentanalyzer.Proposal
	Err         error
	Terminal    bool
	Changed     string
	Reason      string
	Total       int
	Eligible    int
	Selected    int
	Processed   int
	Skipped     int
	Deferred    int
	Failed      int
	QueueSize   int
	Concurrency int
	Minimum     float64
}

// Workflow lists eligible documents and schedules per-document processors.
type Workflow struct {
	paperless Paperless
	analyzer  documentprocessor.Analyzer
}

// New initializes a Workflow with its Paperless client and document analyzer.
func New(client Paperless, analyzer documentprocessor.Analyzer) *Workflow {
	return &Workflow{paperless: client, analyzer: analyzer}
}

// Run starts the workflow and streams events until processing completes.
func (w *Workflow) Run(ctx context.Context, opts Options) <-chan Event {
	events := make(chan Event)
	go func() {
		defer close(events)
		if err := w.run(ctx, opts, events); err != nil {
			events <- Event{Kind: "failed", Err: err, Terminal: true}
		}
	}()
	return events
}

type selectionSummary struct {
	total    int
	eligible int
	selected int
	err      error
}

func (w *Workflow) run(ctx context.Context, opts Options, events chan<- Event) error {
	if opts.PageSize < 1 || opts.QueueSize < 0 || opts.Concurrency < 1 {
		return fmt.Errorf("invalid page size, queue size, or concurrency")
	}
	tagNames := []string{opts.AITag}
	for _, name := range opts.FieldTags {
		tagNames = append(tagNames, name)
	}
	tagIDs, err := w.paperless.EnsureTags(ctx, uniqueStrings(tagNames))
	if err != nil {
		return err
	}
	aiID := tagIDs[strings.ToLower(opts.AITag)]
	correspondents, err := w.paperless.NamedObjects(ctx, "correspondents")
	if err != nil {
		return fmt.Errorf("load correspondents: %w", err)
	}
	documentTypes, err := w.paperless.NamedObjects(ctx, "document_types")
	if err != nil {
		return fmt.Errorf("load document types: %w", err)
	}
	firstPage, err := w.paperless.DocumentsPage(ctx, "", opts.PageSize)
	if err != nil {
		return err
	}
	events <- Event{Kind: "documents", Total: firstPage.Total, QueueSize: opts.QueueSize, Concurrency: opts.Concurrency}
	jobs := make(chan documentanalyzer.Document, opts.QueueSize)
	results := make(chan documentprocessor.Result)
	selectionDone := make(chan selectionSummary, 1)
	go w.selectDocuments(ctx, firstPage, aiID, opts, jobs, selectionDone)

	processorOptions := documentprocessor.Options{
		AITagID: aiID, FieldTags: opts.FieldTags, TagIDs: tagIDs, Correspondents: correspondents, DocumentTypes: documentTypes,
		StatePath: opts.StatePath, Model: opts.Model, Confidence: opts.Confidence, DryRun: opts.DryRun, ApplyAll: opts.ApplyAll,
		Approve: opts.Approve, OnModelFailure: opts.OnModelFailure,
		OnProposal: func(document documentanalyzer.Document, proposal documentanalyzer.Proposal) {
			events <- Event{Kind: "proposal", Document: document, Proposal: proposal}
		},
	}
	processorOptions.Catalog = documentprocessor.NewMetadataCatalog(w.paperless, correspondents, documentTypes)
	var workers sync.WaitGroup
	for range opts.Concurrency {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for document := range jobs {
				if ctx.Err() != nil {
					return
				}
				processor := documentprocessor.New(w.paperless, w.analyzer, processorOptions)
				result := processor.Process(ctx, document)
				select {
				case results <- result:
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	go func() {
		workers.Wait()
		close(results)
	}()

	processed, skipped, deferred, failed := 0, 0, 0, 0
	for result := range results {
		switch result.Status {
		case documentprocessor.StatusProcessed:
			processed++
		case documentprocessor.StatusApplied:
			processed++
			events <- Event{Kind: "applied", Document: result.Document, Changed: result.Changed}
		case documentprocessor.StatusSkipped:
			skipped++
			events <- Event{Kind: "skipped", Document: result.Document, Proposal: result.Proposal, Reason: result.Reason, Minimum: opts.Confidence}
		case documentprocessor.StatusDeferred:
			deferred++
			events <- Event{Kind: "deferred", Document: result.Document}
		case documentprocessor.StatusFailed:
			failed++
			events <- Event{Kind: "document-failed", Document: result.Document, Err: result.Err}
		}
	}
	selection := <-selectionDone
	if selection.err != nil && ctx.Err() == nil {
		return selection.err
	}
	events <- Event{Kind: "planned", Total: selection.total, Eligible: selection.eligible, Selected: selection.selected}
	events <- Event{Kind: "complete", Processed: processed, Skipped: skipped, Deferred: deferred, Failed: failed}
	if err := ctx.Err(); err != nil {
		return err
	}
	if failed > 0 {
		return fmt.Errorf("%d document(s) failed", failed)
	}
	return nil
}

func (w *Workflow) selectDocuments(ctx context.Context, firstPage paperless.DocumentPage, aiID int, opts Options, jobs chan<- documentanalyzer.Document, done chan<- selectionSummary) {
	defer close(jobs)
	summary := selectionSummary{total: firstPage.Total}
	page := firstPage
	for {
		for _, document := range page.Documents {
			if opts.MinDocumentID > 0 && document.ID < opts.MinDocumentID {
				continue
			}
			if opts.DocumentID != 0 && document.ID != opts.DocumentID {
				continue
			}
			if containsInt(document.Tags, aiID) && !opts.Reprocess {
				continue
			}
			summary.eligible++
			if opts.Limit > 0 && summary.selected >= opts.Limit {
				continue
			}
			select {
			case jobs <- document:
				summary.selected++
			case <-ctx.Done():
				summary.err = ctx.Err()
				done <- summary
				return
			}
		}
		if page.Next == "" {
			done <- summary
			return
		}
		var err error
		page, err = w.paperless.DocumentsPage(ctx, page.Next, opts.PageSize)
		if err != nil {
			summary.err = err
			done <- summary
			return
		}
	}
}

func containsInt(values []int, wanted int) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func uniqueStrings(values []string) []string {
	seen := map[string]bool{}
	result := []string{}
	for _, value := range values {
		key := strings.ToLower(value)
		if !seen[key] {
			seen[key] = true
			result = append(result, value)
		}
	}
	return result
}

package main

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	llmclient "github.com/guillermo/paperless-ai/clients/llm"
	"github.com/guillermo/paperless-ai/clients/paperless"
	"github.com/guillermo/paperless-ai/services/documentanalyzer"
	"github.com/guillermo/paperless-ai/services/llmserver"
)

type benchmarkSummary struct {
	model         string
	totalDuration time.Duration
	valid         int
	confidence    float64
	fields        int
}

func runBenchmark(ctx context.Context, c Config, models []llmserver.Model, documentID, sampleSize int) error {
	if sampleSize < 1 {
		return errors.New("benchmark-documents must be positive")
	}
	paperlessClient := paperless.New(c.PaperlessURL, c.PaperlessToken, c.Timeout)
	documents, err := benchmarkDocuments(ctx, paperlessClient, documentID, sampleSize)
	if err != nil {
		return err
	}
	correspondents, err := paperlessClient.NamedObjects(ctx, "correspondents")
	if err != nil {
		return fmt.Errorf("load correspondents: %w", err)
	}
	types, err := paperlessClient.NamedObjects(ctx, "document_types")
	if err != nil {
		return fmt.Errorf("load document types: %w", err)
	}
	correspondentNames := namedObjectNames(correspondents)
	typeNames := namedObjectNames(types)
	statusf("action=benchmark-start models=%d documents=%d max_chars=%d", len(models), len(documents), c.MaxChars)
	summaries := make([]benchmarkSummary, 0, len(models))
	for _, model := range models {
		server := llmserver.New()
		statusf("action=benchmark-model-start model=%s", model.Name)
		started, err := server.StartContext(ctx, llmserver.Options{ModelName: model.Name, Workdir: c.ModelWorkdir, URL: c.ModelURL, HealthURL: c.ModelHealthURL, LogDir: c.ModelLogDir, Timeout: c.Timeout, Managed: c.ModelManaged})
		if err != nil {
			statusf("action=benchmark-model-failed model=%s error=%q", model.Name, oneLine(err.Error()))
			continue
		}
		client := llmclient.New(c.ModelURL, started.ID, c.ModelTimeout)
		analyzer := documentanalyzer.New(client, c.MaxChars)
		summary := benchmarkSummary{model: model.Name}
		for _, source := range documents {
			document := source
			document.CorrespondentNames = correspondentNames
			document.DocumentTypeNames = typeNames
			startedAt := time.Now()
			proposal, analyzeErr := analyzer.Analyze(ctx, document)
			duration := time.Since(startedAt)
			summary.totalDuration += duration
			if analyzeErr != nil {
				statusf("action=benchmark-document model=%s document=%d duration_ms=%d valid=false error=%q", model.Name, document.ID, duration.Milliseconds(), oneLine(server.Failure(analyzeErr).Error()))
				continue
			}
			summary.valid++
			summary.confidence += proposal.Confidence
			summary.fields += proposedFields(proposal)
			statusf("action=benchmark-document model=%s document=%d duration_ms=%d valid=true confidence=%.2f fields=%d title=%q date=%q correspondent=%q type=%q", model.Name, document.ID, duration.Milliseconds(), proposal.Confidence, proposedFields(proposal), oneLine(value(proposal.Title)), oneLine(value(proposal.DocumentDate)), oneLine(value(proposal.CorrespondentName)), oneLine(value(proposal.DocumentTypeName)))
		}
		server.Stop()
		avgConfidence := 0.0
		avgFields := 0.0
		if summary.valid > 0 {
			avgConfidence = summary.confidence / float64(summary.valid)
			avgFields = float64(summary.fields) / float64(summary.valid)
		}
		statusf("action=benchmark-model-complete model=%s documents=%d valid=%d wall_ms=%d avg_ms=%d avg_confidence=%.2f avg_fields=%.2f", model.Name, len(documents), summary.valid, summary.totalDuration.Milliseconds(), summary.totalDuration.Milliseconds()/int64(len(documents)), avgConfidence, avgFields)
		summaries = append(summaries, summary)
	}
	if len(summaries) == 0 {
		return errors.New("all benchmark models failed to start")
	}
	sort.Slice(summaries, func(i, j int) bool { return summaries[i].totalDuration < summaries[j].totalDuration })
	statusf("action=benchmark-complete fastest=%s note=%q", summaries[0].model, "validity and confidence are proxies; review proposals or use labeled documents to judge semantic quality")
	return nil
}

func benchmarkDocuments(ctx context.Context, client *paperless.Client, documentID, sampleSize int) ([]documentanalyzer.Document, error) {
	if documentID != 0 {
		document, err := client.Document(ctx, documentID)
		if err != nil {
			return nil, err
		}
		return []documentanalyzer.Document{document}, nil
	}
	var documents []documentanalyzer.Document
	next := ""
	for len(documents) < sampleSize {
		page, err := client.DocumentsPage(ctx, next, defaultPage)
		if err != nil {
			return nil, err
		}
		for _, listed := range page.Documents {
			document, err := client.Document(ctx, listed.ID)
			if err != nil {
				return nil, err
			}
			documents = append(documents, document)
			if len(documents) == sampleSize {
				break
			}
		}
		if page.Next == "" {
			break
		}
		next = page.Next
	}
	if len(documents) == 0 {
		return nil, errors.New("no documents available for benchmarking")
	}
	return documents, nil
}

func namedObjectNames(objects []paperless.NamedObject) []string {
	names := make([]string, len(objects))
	for i, object := range objects {
		names[i] = object.Name
	}
	return names
}

func proposedFields(proposal documentanalyzer.Proposal) int {
	count := 0
	for _, value := range []*string{proposal.Title, proposal.DocumentDate, proposal.CorrespondentName, proposal.DocumentTypeName} {
		if value != nil && *value != "" {
			count++
		}
	}
	if proposal.FollowUp.Required {
		count++
	}
	return count
}

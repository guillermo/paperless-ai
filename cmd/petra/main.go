package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	llmclient "github.com/guillermo/paperless-ai/clients/llm"
	"github.com/guillermo/paperless-ai/clients/paperless"
	"github.com/guillermo/paperless-ai/services/documentanalyzer"
	"github.com/guillermo/paperless-ai/services/llmserver"
	"github.com/guillermo/paperless-ai/services/workflow"
)

const (
	version        = "0.1.0"
	defaultModel   = "gemma-4-12b"
	defaultQueue   = 4
	defaultWorkers = 1
	defaultPage    = 100
)

type Config struct {
	PaperlessURL   string
	PaperlessToken string
	AITag          string
	FieldTags      map[string]string
	ModelURL       string
	ModelName      string
	ModelWorkdir   string
	ModelManaged   bool
	ModelHealthURL string
	ModelLogDir    string
	StatePath      string
	DryRun         bool
	MaxChars       int
	Timeout        time.Duration
	ModelTimeout   time.Duration
	Confidence     float64
}

func LoadConfig(modelName string) (Config, error) {
	c := Config{
		PaperlessURL: strings.TrimRight(os.Getenv("PETRA_PAPERLESS_URL"), "/"), PaperlessToken: os.Getenv("PETRA_PAPERLESS_TOKEN"),
		AITag: envOr("PETRA_AI_TAG", "AI"), FieldTags: map[string]string{"date": "AI date", "title": "AI title", "correspondent": "AI correspondent", "document_type": "AI document type"},
		ModelName: modelName, ModelURL: strings.TrimRight(envOr("PETRA_MODEL_URL", "http://127.0.0.1:8085"), "/"), ModelWorkdir: os.Getenv("PETRA_MODEL_WORKDIR"),
		ModelManaged: envBool("PETRA_MODEL_MANAGED", true), ModelHealthURL: os.Getenv("PETRA_MODEL_HEALTH_URL"), ModelLogDir: envOr("PETRA_MODEL_LOG_DIR", "."),
		StatePath: envOr("PETRA_STATE_PATH", "petra-audit.jsonl"), DryRun: envBool("PETRA_DRY_RUN", true), MaxChars: envInt("PETRA_MAX_DOCUMENT_CHARS", 50000),
		Timeout: envDuration("PETRA_REQUEST_TIMEOUT", 60*time.Second), ModelTimeout: envDuration("PETRA_MODEL_REQUEST_TIMEOUT", 5*time.Minute), Confidence: envFloat("PETRA_MIN_CONFIDENCE", 0.65),
	}
	if raw := os.Getenv("PETRA_AI_FIELD_TAGS"); raw != "" {
		for _, item := range strings.Split(raw, ",") {
			parts := strings.SplitN(item, "=", 2)
			if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
				return Config{}, fmt.Errorf("invalid PETRA_AI_FIELD_TAGS item %q", item)
			}
			c.FieldTags[strings.TrimSpace(parts[0])] = strings.TrimSpace(parts[1])
		}
	}
	if c.PaperlessURL == "" || c.PaperlessToken == "" {
		return Config{}, errors.New("PETRA_PAPERLESS_URL and PETRA_PAPERLESS_TOKEN are required")
	}
	if c.ModelManaged && strings.TrimSpace(c.ModelWorkdir) == "" {
		return Config{}, errors.New("PETRA_MODEL_WORKDIR is required when PETRA_MODEL_MANAGED=true")
	}
	if c.MaxChars < 1000 || c.Timeout <= 0 || c.ModelTimeout <= 0 || c.Confidence < 0 || c.Confidence > 1 {
		return Config{}, errors.New("invalid document limit, timeout, or confidence configuration")
	}
	if c.ModelHealthURL == "" {
		c.ModelHealthURL = c.ModelURL + "/health"
	}
	return c, nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "action=failed error=%q\n", oneLine(err.Error()))
		os.Exit(1)
	}
}

func run() error {
	server := llmserver.New()
	models := modelNames(server.Models())
	var apply, applyAll, benchmark, dryRun, reprocess, showVersion bool
	var oneDoc, minDocumentID, limit, queueSize, benchmarkDocuments, concurrency, maxChars int
	var modelName, overrideCorrespondent, overrideDocumentType, overrideTitle string
	flag.BoolVar(&apply, "apply", false, "apply changes after confirmation")
	flag.BoolVar(&applyAll, "apply-all", false, "apply every accepted proposal without confirmation")
	flag.BoolVar(&benchmark, "benchmark", false, "compare all models on the same documents without applying changes")
	flag.IntVar(&benchmarkDocuments, "benchmark-documents", 2, "number of documents used by benchmark mode")
	flag.BoolVar(&dryRun, "dry-run", false, "show proposals without changing Paperless")
	flag.BoolVar(&reprocess, "reprocess", false, "include documents already marked with the AI tag")
	flag.IntVar(&limit, "limit", 0, "process at most N documents")
	flag.IntVar(&oneDoc, "document-id", 0, "process one document ID")
	flag.IntVar(&minDocumentID, "min-document-id", 0, "process documents with this ID or higher")
	flag.IntVar(&queueSize, "queue-size", defaultQueue, "bounded queue size for selected documents")
	flag.IntVar(&concurrency, "concurrency", defaultWorkers, "concurrent per-document processors")
	flag.IntVar(&maxChars, "max-chars", 0, "maximum OCR characters per document (0 uses configuration)")
	flag.StringVar(&modelName, "model", defaultModel, "model profile (available: "+strings.Join(models, ", ")+")")
	flag.StringVar(&overrideTitle, "override-title", "", "explicit title for one low-confidence document")
	flag.StringVar(&overrideCorrespondent, "override-correspondent", "", "explicit correspondent for one low-confidence document")
	flag.StringVar(&overrideDocumentType, "override-document-type", "", "explicit document type for one low-confidence document")
	flag.BoolVar(&showVersion, "version", false, "show version")
	flag.Parse()
	if showVersion {
		statusf("version=%s", version)
		return nil
	}
	if queueSize < 0 || concurrency < 1 {
		return errors.New("queue-size cannot be negative and concurrency must be positive")
	}
	if dryRun && (apply || applyAll) {
		return errors.New("dry-run cannot be combined with apply or apply-all")
	}
	hasOverride := overrideTitle != "" || overrideCorrespondent != "" || overrideDocumentType != ""
	if hasOverride && oneDoc == 0 {
		return errors.New("metadata overrides require document-id")
	}
	c, err := LoadConfig(modelName)
	if err != nil {
		return err
	}
	if apply || applyAll {
		c.DryRun = false
	}
	if dryRun {
		c.DryRun = true
	}
	if maxChars > 0 {
		c.MaxChars = maxChars
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if benchmark {
		return runBenchmark(ctx, c, server.Models(), oneDoc, benchmarkDocuments)
	}
	statusf("action=model-start profile=%s", c.ModelName)
	model, err := server.StartContext(ctx, llmserver.Options{ModelName: c.ModelName, Workdir: c.ModelWorkdir, URL: c.ModelURL, HealthURL: c.ModelHealthURL, LogDir: c.ModelLogDir, Timeout: c.Timeout, Managed: c.ModelManaged})
	if err != nil {
		return err
	}
	defer server.Stop()
	if err := server.TestContext(ctx); err != nil {
		return server.Failure(err)
	}
	statusf("action=model-ready profile=%s endpoint=%s", model.Name, c.ModelURL)
	llm := llmclient.New(c.ModelURL, model.ID, c.ModelTimeout)
	analyzer := documentanalyzer.New(llm, c.MaxChars)
	if hasOverride {
		proposal := documentanalyzer.Proposal{Confidence: 1}
		if overrideTitle != "" {
			proposal.Title = &overrideTitle
		}
		if overrideCorrespondent != "" {
			proposal.CorrespondentName = &overrideCorrespondent
		}
		if overrideDocumentType != "" {
			proposal.DocumentTypeName = &overrideDocumentType
		}
		analyzer = documentanalyzer.NewStatic(proposal)
	}
	paperlessClient := paperless.New(c.PaperlessURL, c.PaperlessToken, c.Timeout)
	runner := workflow.New(paperlessClient, analyzer)
	in := bufio.NewReader(os.Stdin)
	opts := workflow.Options{
		AITag: c.AITag, FieldTags: c.FieldTags, StatePath: c.StatePath, Model: model.ID, Confidence: c.Confidence,
		PageSize: defaultPage, QueueSize: queueSize, Concurrency: concurrency, DocumentID: oneDoc, MinDocumentID: minDocumentID, Limit: limit,
		DryRun: c.DryRun, ApplyAll: applyAll, Reprocess: reprocess, OnModelFailure: server.Failure,
		Approve: func(doc documentanalyzer.Document, proposal documentanalyzer.Proposal) (bool, error) {
			fmt.Printf("document=%d action=review apply=[y/N/q] ", doc.ID)
			answer, err := in.ReadString('\n')
			if err != nil {
				return false, err
			}
			answer = strings.ToLower(strings.TrimSpace(answer))
			if answer == "q" {
				return false, errors.New("quit requested")
			}
			return answer == "y" || answer == "yes", nil
		},
	}
	var terminal error
	for event := range runner.Run(ctx, opts) {
		renderEvent(event)
		if event.Terminal {
			terminal = event.Err
		}
	}
	return terminal
}

func renderEvent(event workflow.Event) {
	switch event.Kind {
	case "documents":
		statusf("action=documents total=%d queue_size=%d concurrency=%d", event.Total, event.QueueSize, event.Concurrency)
	case "planned":
		statusf("action=planned total=%d eligible=%d selected=%d", event.Total, event.Eligible, event.Selected)
	case "proposal":
		printProposal(event.Document, event.Proposal)
	case "skipped":
		statusf("document=%d action=skipped reason=%s confidence=%.2f minimum=%.2f", event.Document.ID, event.Reason, event.Proposal.Confidence, event.Minimum)
	case "deferred":
		statusf("document=%d action=deferred", event.Document.ID)
	case "applied":
		statusf("document=%d action=applied changed=%s", event.Document.ID, event.Changed)
	case "document-failed":
		statusf("document=%d action=failed error=%q", event.Document.ID, oneLine(event.Err.Error()))
	case "complete":
		statusf("action=complete processed=%d skipped=%d deferred=%d failed=%d", event.Processed, event.Skipped, event.Deferred, event.Failed)
	}
}

func printProposal(doc documentanalyzer.Document, proposal documentanalyzer.Proposal) {
	followUp := "none"
	if proposal.FollowUp.Required {
		followUp = oneLine(proposal.FollowUp.Summary)
	}
	statusf("document=%d action=proposal confidence=%.2f title=%q date=%q correspondent=%q type=%q follow_up=%q", doc.ID, proposal.Confidence, oneLine(value(proposal.Title)), oneLine(value(proposal.DocumentDate)), oneLine(value(proposal.CorrespondentName)), oneLine(value(proposal.DocumentTypeName)), followUp)
}

func modelNames(models []llmserver.Model) []string {
	names := make([]string, len(models))
	for i, model := range models {
		names[i] = model.Name
	}
	sort.Strings(names)
	return names
}

func value(v *string) string {
	if v == nil {
		return "(unchanged)"
	}
	return *v
}

func oneLine(value string) string        { return strings.Join(strings.Fields(value), " ") }
func statusf(format string, args ...any) { fmt.Printf(format+"\n", args...) }

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
func envBool(name string, fallback bool) bool {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}
func envInt(name string, fallback int) int {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}
func envFloat(name string, fallback float64) float64 {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return fallback
	}
	return parsed
}
func envDuration(name string, fallback time.Duration) time.Duration {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return fallback
	}
	return parsed
}

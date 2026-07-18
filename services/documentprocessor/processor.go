package documentprocessor

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/guillermo/paperless-ai/clients/paperless"
	"github.com/guillermo/paperless-ai/services/documentanalyzer"
)

// Paperless is the API surface needed to process one document.
type Paperless interface {
	Document(context.Context, int) (documentanalyzer.Document, error)
	UpdateDocument(context.Context, int, map[string]any) error
	CreateNamedObject(context.Context, string, string) (paperless.NamedObject, error)
}

// Analyzer creates and validates a metadata proposal for a document.
type Analyzer interface {
	Analyze(context.Context, documentanalyzer.Document) (documentanalyzer.Proposal, error)
}

// ApproveFunc decides whether a valid proposal may be applied.
type ApproveFunc func(documentanalyzer.Document, documentanalyzer.Proposal) (bool, error)

// FailureFunc enriches model failures, typically by dumping buffered server logs.
type FailureFunc func(error) error

// ProposalFunc observes a valid proposal before dry-run or approval handling.
type ProposalFunc func(documentanalyzer.Document, documentanalyzer.Proposal)

// Options configures one Processor instance.
type Options struct {
	AITagID        int
	FieldTags      map[string]string
	TagIDs         map[string]int
	Correspondents []paperless.NamedObject
	DocumentTypes  []paperless.NamedObject
	Catalog        *MetadataCatalog
	StatePath      string
	Model          string
	Confidence     float64
	DryRun         bool
	ApplyAll       bool
	Approve        ApproveFunc
	OnModelFailure FailureFunc
	OnProposal     ProposalFunc
}

// Status describes the terminal result of processing one document.
type Status string

const (
	// StatusProcessed means a dry-run proposal was produced successfully.
	StatusProcessed Status = "processed"
	// StatusApplied means Paperless was updated and marked with the AI tag.
	StatusApplied Status = "applied"
	// StatusSkipped means the proposal did not pass the confidence gate.
	StatusSkipped Status = "skipped"
	// StatusDeferred means the user declined or deferred the proposal.
	StatusDeferred Status = "deferred"
	// StatusFailed means fetching, analysis, audit, or update failed.
	StatusFailed Status = "failed"
)

// Result is the outcome of processing one document.
type Result struct {
	Document documentanalyzer.Document
	Proposal documentanalyzer.Proposal
	Status   Status
	Changed  string
	Reason   string
	Err      error
}

// Processor handles exactly one selected document.
type Processor struct {
	paperless Paperless
	analyzer  Analyzer
	opts      Options
}

// New constructs a per-document processor from its API client and analyzer.
func New(client Paperless, analyzer Analyzer, opts Options) *Processor {
	if opts.Catalog == nil {
		opts.Catalog = NewMetadataCatalog(client, opts.Correspondents, opts.DocumentTypes)
	}
	return &Processor{paperless: client, analyzer: analyzer, opts: opts}
}

// Process fetches the latest document, analyzes it, and optionally applies it.
func (p *Processor) Process(ctx context.Context, listed documentanalyzer.Document) Result {
	document, err := p.paperless.Document(ctx, listed.ID)
	if err != nil {
		return Result{Document: listed, Status: StatusFailed, Err: fmt.Errorf("fetch: %w", err)}
	}
	document.CorrespondentNames = p.opts.Catalog.Names("correspondents")
	document.DocumentTypeNames = p.opts.Catalog.Names("document_types")
	proposal, err := p.analyzer.Analyze(ctx, document)
	if err != nil {
		if p.opts.OnModelFailure != nil {
			err = p.opts.OnModelFailure(err)
		}
		return Result{Document: document, Status: StatusFailed, Err: err}
	}
	if proposal.Confidence < p.opts.Confidence {
		return Result{Document: document, Proposal: proposal, Status: StatusSkipped, Reason: "low-confidence"}
	}
	if p.opts.OnProposal != nil {
		p.opts.OnProposal(document, proposal)
	}
	if p.opts.DryRun {
		return Result{Document: document, Proposal: proposal, Status: StatusProcessed}
	}
	approved := p.opts.ApplyAll
	if !p.opts.ApplyAll {
		if p.opts.Approve == nil {
			return Result{Document: document, Proposal: proposal, Status: StatusFailed, Err: fmt.Errorf("document %d requires approval but no approver is configured", document.ID)}
		}
		approved, err = p.opts.Approve(document, proposal)
		if err != nil {
			return Result{Document: document, Proposal: proposal, Status: StatusFailed, Err: err}
		}
	}
	if !approved {
		return Result{Document: document, Proposal: proposal, Status: StatusDeferred}
	}
	changed, err := p.apply(ctx, document, proposal)
	if err != nil {
		return Result{Document: document, Proposal: proposal, Status: StatusFailed, Err: err}
	}
	return Result{Document: document, Proposal: proposal, Status: StatusApplied, Changed: changed}
}

func (p *Processor) apply(ctx context.Context, doc documentanalyzer.Document, proposal documentanalyzer.Proposal) (string, error) {
	fields := map[string]any{}
	changed := map[string]bool{}
	if proposal.Title != nil && strings.TrimSpace(*proposal.Title) != "" && strings.TrimSpace(*proposal.Title) != doc.Title {
		fields["title"] = strings.TrimSpace(*proposal.Title)
		changed["title"] = true
	}
	if proposal.DocumentDate != nil && *proposal.DocumentDate != "" && *proposal.DocumentDate != doc.Created[:min(len(doc.Created), 10)] {
		fields["created"] = *proposal.DocumentDate
		changed["date"] = true
	}
	if proposal.CorrespondentName != nil && strings.TrimSpace(*proposal.CorrespondentName) != "" {
		object, err := p.opts.Catalog.ResolveOrCreate(ctx, "correspondents", *proposal.CorrespondentName)
		if err != nil {
			return "", fmt.Errorf("resolve correspondent: %w", err)
		}
		if doc.Correspondent == nil || *doc.Correspondent != object.ID {
			fields["correspondent"] = object.ID
			changed["correspondent"] = true
		}
	}
	if proposal.DocumentTypeName != nil && strings.TrimSpace(*proposal.DocumentTypeName) != "" {
		object, err := p.opts.Catalog.ResolveOrCreate(ctx, "document_types", *proposal.DocumentTypeName)
		if err != nil {
			return "", fmt.Errorf("resolve document type: %w", err)
		}
		if doc.DocumentType == nil || *doc.DocumentType != object.ID {
			fields["document_type"] = object.ID
			changed["document_type"] = true
		}
	}
	newTags := append([]int(nil), doc.Tags...)
	for key := range changed {
		if id := p.opts.TagIDs[strings.ToLower(p.opts.FieldTags[key])]; !containsInt(newTags, id) {
			newTags = append(newTags, id)
		}
	}
	if len(fields) > 0 {
		fields["tags"] = newTags
		if err := p.paperless.UpdateDocument(ctx, doc.ID, fields); err != nil {
			return "", fmt.Errorf("update: %w", err)
		}
	}
	record := map[string]any{"time": time.Now().UTC().Format(time.RFC3339), "document_id": doc.ID, "checksum": doc.Checksum, "model": p.opts.Model, "proposal": proposal, "changed": changed, "dry_run": false}
	if err := appendAudit(p.opts.StatePath, record); err != nil {
		return "", fmt.Errorf("audit: %w", err)
	}
	if !containsInt(newTags, p.opts.AITagID) {
		newTags = append(newTags, p.opts.AITagID)
	}
	if err := p.paperless.UpdateDocument(ctx, doc.ID, map[string]any{"tags": newTags}); err != nil {
		return "", fmt.Errorf("AI tag: %w", err)
	}
	keys := make([]string, 0, len(changed))
	for key := range changed {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return "none", nil
	}
	return strings.Join(keys, ","), nil
}

var auditMu sync.Mutex

func appendAudit(path string, record map[string]any) error {
	auditMu.Lock()
	defer auditMu.Unlock()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	_, err = file.Write(append(data, '\n'))
	return err
}

// BestNamedObject conservatively reuses an existing metadata object. It accepts
// exact, case-insensitive, and diacritic-equivalent names, or one unique nearby
// typo. Ambiguous and materially different names are rejected.
func BestNamedObject(objects []paperless.NamedObject, wanted string) (paperless.NamedObject, bool) {
	for _, object := range objects {
		if strings.EqualFold(strings.TrimSpace(object.Name), strings.TrimSpace(wanted)) {
			return object, true
		}
	}
	canonicalWanted := canonicalName(wanted)
	for _, object := range objects {
		if canonicalName(object.Name) == canonicalWanted {
			return object, true
		}
	}
	threshold := max(1, len([]rune(canonicalWanted))/12)
	var best paperless.NamedObject
	bestDistance := threshold + 1
	unique := false
	for _, object := range objects {
		distance := editDistance(canonicalWanted, canonicalName(object.Name))
		if distance < bestDistance {
			best, bestDistance, unique = object, distance, true
		} else if distance == bestDistance {
			unique = false
		}
	}
	return best, unique && bestDistance <= threshold
}

func canonicalName(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	return strings.Map(func(r rune) rune {
		switch r {
		case 'á', 'à', 'â', 'ä', 'ã', 'å':
			return 'a'
		case 'é', 'è', 'ê', 'ë':
			return 'e'
		case 'í', 'ì', 'î', 'ï':
			return 'i'
		case 'ó', 'ò', 'ô', 'ö', 'õ':
			return 'o'
		case 'ú', 'ù', 'û', 'ü':
			return 'u'
		case 'ñ':
			return 'n'
		case 'ç':
			return 'c'
		case ' ', '-', '_', '.', ',', '/', '\\', '(', ')':
			return -1
		}
		return r
	}, value)
}

func editDistance(left, right string) int {
	a, b := []rune(left), []rune(right)
	previous := make([]int, len(b)+1)
	for j := range previous {
		previous[j] = j
	}
	for i, ar := range a {
		current := make([]int, len(b)+1)
		current[0] = i + 1
		for j, br := range b {
			cost := 0
			if ar != br {
				cost = 1
			}
			current[j+1] = min(current[j]+1, min(previous[j+1]+1, previous[j]+cost))
		}
		previous = current
	}
	return previous[len(b)]
}

func containsInt(values []int, wanted int) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

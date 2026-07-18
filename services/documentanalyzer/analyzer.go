package documentanalyzer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Document is the domain representation analyzed by Petra.
type Document struct {
	ID                 int
	Title              string
	Created            string
	Content            string
	Tags               []int
	Correspondent      *int
	DocumentType       *int
	Checksum           string
	OriginalFileName   string
	CorrespondentNames []string
	DocumentTypeNames  []string
}

// Proposal is validated metadata suggested by the model.
type Proposal struct {
	Title             *string  `json:"title"`
	DocumentDate      *string  `json:"document_date"`
	CorrespondentName *string  `json:"correspondent_name"`
	DocumentTypeName  *string  `json:"document_type_name"`
	FollowUp          FollowUp `json:"follow_up"`
	Confidence        float64  `json:"confidence"`
	Evidence          []string `json:"evidence"`
}

// FollowUp describes an action requested by a document.
type FollowUp struct {
	Required bool    `json:"required"`
	Summary  string  `json:"summary"`
	DueDate  *string `json:"due_date"`
	Question string  `json:"question"`
}

// LLM is the model-client contract required by Analyzer.
type LLM interface {
	Analyze(context.Context, Document, int) (Proposal, error)
}

// Analyzer delegates inference to an LLM and validates its proposal.
type Analyzer struct {
	llm      LLM
	maxChars int
}

// New constructs an Analyzer with a maximum OCR input size.
func New(llm LLM, maxChars int) *Analyzer {
	return &Analyzer{llm: llm, maxChars: maxChars}
}

type staticLLM struct{ proposal Proposal }

func (s staticLLM) Analyze(context.Context, Document, int) (Proposal, error) { return s.proposal, nil }

// NewStatic constructs an Analyzer that returns an explicit operator-supplied
// proposal. It is intended for audited low-confidence exceptions.
func NewStatic(proposal Proposal) *Analyzer {
	return New(staticLLM{proposal: proposal}, 1)
}

// Analyze produces a proposal and rejects invalid confidence or dates.
func (a *Analyzer) Analyze(ctx context.Context, document Document) (Proposal, error) {
	proposal, err := a.llm.Analyze(ctx, document, a.maxChars)
	if err != nil {
		return Proposal{}, err
	}
	if proposal.Confidence < 0 || proposal.Confidence > 1 {
		return Proposal{}, errors.New("model confidence is outside 0..1")
	}
	if proposal.Title != nil && isPlaceholder(*proposal.Title) {
		proposal.Title = nil
	}
	if proposal.CorrespondentName != nil && isPlaceholder(*proposal.CorrespondentName) {
		proposal.CorrespondentName = nil
	}
	if proposal.DocumentTypeName != nil && isPlaceholder(*proposal.DocumentTypeName) {
		proposal.DocumentTypeName = nil
	}
	for _, date := range []*string{proposal.DocumentDate, proposal.FollowUp.DueDate} {
		if date != nil && *date != "" {
			if _, err := time.Parse("2006-01-02", *date); err != nil {
				return Proposal{}, fmt.Errorf("invalid model date %q", *date)
			}
		}
	}
	return proposal, nil
}

func isPlaceholder(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	return value == "unknown" || value == "other" || strings.HasPrefix(value, "unknown ") || strings.HasPrefix(value, "unclassified ") || strings.HasPrefix(value, "unidentifiable ")
}

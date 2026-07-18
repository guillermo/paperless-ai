package documentanalyzer

import (
	"context"
	"testing"
)

type fakeLLM struct{ proposal Proposal }

func (f fakeLLM) Analyze(context.Context, Document, int) (Proposal, error) { return f.proposal, nil }

func TestAnalyzerRejectsInvalidDate(t *testing.T) {
	date := "not-a-date"
	analyzer := New(fakeLLM{proposal: Proposal{DocumentDate: &date, Confidence: 0.9}}, 5000)
	if _, err := analyzer.Analyze(context.Background(), Document{}); err == nil {
		t.Fatal("expected invalid date error")
	}
}

func TestAnalyzerRemovesPlaceholderMetadata(t *testing.T) {
	title, correspondent, documentType := "Unidentifiable Document", "Unknown Correspondent", "Unclassified Document"
	analyzer := New(fakeLLM{proposal: Proposal{Title: &title, CorrespondentName: &correspondent, DocumentTypeName: &documentType, Confidence: 0.9}}, 5000)
	proposal, err := analyzer.Analyze(context.Background(), Document{})
	if err != nil {
		t.Fatal(err)
	}
	if proposal.Title != nil || proposal.CorrespondentName != nil || proposal.DocumentTypeName != nil {
		t.Fatalf("proposal = %#v", proposal)
	}
}

func TestStaticAnalyzerReturnsExplicitProposal(t *testing.T) {
	title := "Passport"
	proposal, err := NewStatic(Proposal{Title: &title, Confidence: 1}).Analyze(context.Background(), Document{})
	if err != nil || proposal.Title == nil || *proposal.Title != title {
		t.Fatalf("proposal=%#v err=%v", proposal, err)
	}
}

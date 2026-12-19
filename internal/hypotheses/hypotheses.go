package hypotheses

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
	"web-crawler/internal/facts"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
)

var (
	ErrNotFound    = errors.New("hypothesis not found")
	ErrInvalid     = errors.New("invalid hypothesis")
	ErrUnavailable = errors.New("fact ledger is not available")
)

const (
	StatusOpen         = "open"
	StatusSupported    = "supported"
	StatusChallenged   = "challenged"
	StatusInconclusive = "inconclusive"
	StatusRefuted      = "refuted"
)

const (
	StanceSupports   = "supports"
	StanceChallenges = "challenges"
	StanceNuances    = "nuances"
)

const (
	maxStatementRunes = 600
	maxNotesRunes     = 4000
)

type EvidenceItem struct {
	FactID        string     `json:"fact_id"`
	Claim         string     `json:"claim"`
	Quote         string     `json:"quote"`
	URL           string     `json:"url"`
	Title         string     `json:"title"`
	Published     *time.Time `json:"published,omitempty"`
	Agree         int        `json:"agree"`
	CrossLanguage bool       `json:"cross_language,omitempty"`
	Languages     []string   `json:"languages,omitempty"`
	Stance        string     `json:"stance"`
	Reason        string     `json:"reason,omitempty"`
}

type Health struct {
	SupportingTexts        int        `json:"supporting_texts"`
	ChallengingTexts       int        `json:"challenging_texts"`
	NuancingTexts          int        `json:"nuancing_texts"`
	CrossLanguageSupport   bool       `json:"cross_language_support,omitempty"`
	CrossLanguageChallenge bool       `json:"cross_language_challenge,omitempty"`
	EarliestDate           *time.Time `json:"earliest_date,omitempty"`
	LatestDate             *time.Time `json:"latest_date,omitempty"`
	FactsChecked           int        `json:"facts_checked"`
}

type Dossier struct {
	Summary    string         `json:"summary"`
	Supports   []EvidenceItem `json:"supports"`
	Challenges []EvidenceItem `json:"challenges"`
	Nuances    []EvidenceItem `json:"nuances"`
	Gaps       []string       `json:"gaps,omitempty"`
	Health     Health         `json:"health"`
	Model      string         `json:"model,omitempty"`
}

type Hypothesis struct {
	ID          string     `json:"id"`
	LabID       string     `json:"lab_id"`
	OwnerID     string     `json:"owner_id"`
	Statement   string     `json:"statement"`
	Notes       string     `json:"notes"`
	Status      string     `json:"status"`
	Dossier     *Dossier   `json:"dossier,omitempty"`
	EvaluatedAt *time.Time `json:"evaluated_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

type UpdateInput struct {
	Statement *string
	Notes     *string
	Status    *string
}

type Store interface {
	Create(ctx context.Context, ownerID, labID, statement, notes string) (Hypothesis, error)
	List(ctx context.Context, ownerID, labID string) ([]Hypothesis, error)
	Get(ctx context.Context, ownerID, labID, id string) (Hypothesis, error)
	Update(ctx context.Context, ownerID, labID, id, statement, notes, status string) (Hypothesis, error)
	SaveEvaluation(ctx context.Context, ownerID, labID, id, status string, dossier Dossier, evaluatedAt time.Time) (Hypothesis, error)
	Delete(ctx context.Context, ownerID, labID, id string) error
}

type FactFinder interface {
	Find(ctx context.Context, ownerID, labID string, q facts.FactQuery) (facts.Found, error)
}

type LabChecker interface {
	Get(ctx context.Context, ownerID, labID string) (labs.Detail, error)
}

type Service struct {
	store Store
	labs  LabChecker
	facts FactFinder
	chat  llm.Client
	now   func() time.Time
}

func NewService(store Store, labs LabChecker, facts FactFinder, chat llm.Client) *Service {
	return &Service{
		store: store,
		labs:  labs,
		facts: facts,
		chat:  chat,
		now:   func() time.Time { return time.Now().UTC() },
	}
}

func ValidStatus(s string) bool {
	switch s {
	case StatusOpen, StatusSupported, StatusChallenged, StatusInconclusive, StatusRefuted:
		return true
	default:
		return false
	}
}

func (s *Service) Create(ctx context.Context, ownerID, labID, statement, notes string) (Hypothesis, error) {
	statement, err := cleanStatement(statement)
	if err != nil {
		return Hypothesis{}, err
	}

	notes, err = cleanNotes(notes)
	if err != nil {
		return Hypothesis{}, err
	}

	if err := s.checkLab(ctx, ownerID, labID); err != nil {
		return Hypothesis{}, err
	}

	return s.store.Create(ctx, ownerID, labID, statement, notes)
}

func (s *Service) List(ctx context.Context, ownerID, labID string) ([]Hypothesis, error) {
	if err := s.checkLab(ctx, ownerID, labID); err != nil {
		return nil, err
	}

	list, err := s.store.List(ctx, ownerID, labID)
	if err != nil {
		return nil, err
	}

	if list == nil {
		return []Hypothesis{}, nil
	}

	return list, nil
}

func (s *Service) Get(ctx context.Context, ownerID, labID, id string) (Hypothesis, error) {
	return s.store.Get(ctx, ownerID, labID, id)
}

func (s *Service) Update(ctx context.Context, ownerID, labID, id string, in UpdateInput) (Hypothesis, error) {
	if in.Statement == nil && in.Notes == nil && in.Status == nil {
		return Hypothesis{}, fmt.Errorf("%w: at least one of statement, notes, or status is required", ErrInvalid)
	}

	cur, err := s.store.Get(ctx, ownerID, labID, id)
	if err != nil {
		return Hypothesis{}, err
	}

	statement := cur.Statement
	if in.Statement != nil {
		statement, err = cleanStatement(*in.Statement)
		if err != nil {
			return Hypothesis{}, err
		}
	}

	notes := cur.Notes
	if in.Notes != nil {
		notes, err = cleanNotes(*in.Notes)
		if err != nil {
			return Hypothesis{}, err
		}
	}

	status := cur.Status
	if in.Status != nil {
		status = strings.ToLower(strings.TrimSpace(*in.Status))
		if !ValidStatus(status) {
			return Hypothesis{}, fmt.Errorf("%w: status must be open, supported, challenged, inconclusive, or refuted", ErrInvalid)
		}
	}

	return s.store.Update(ctx, ownerID, labID, id, statement, notes, status)
}

func (s *Service) Delete(ctx context.Context, ownerID, labID, id string) error {
	return s.store.Delete(ctx, ownerID, labID, id)
}

func (s *Service) ExportMarkdown(ctx context.Context, ownerID, labID, id string) (string, error) {
	h, err := s.store.Get(ctx, ownerID, labID, id)
	if err != nil {
		return "", err
	}

	return RenderMarkdown(h), nil
}

func (s *Service) checkLab(ctx context.Context, ownerID, labID string) error {
	if s.labs == nil {
		return nil
	}

	_, err := s.labs.Get(ctx, ownerID, labID)
	return err
}

func cleanStatement(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("%w: statement is required", ErrInvalid)
	}

	if utf8.RuneCountInString(s) > maxStatementRunes {
		return "", fmt.Errorf("%w: statement must be at most %d characters", ErrInvalid, maxStatementRunes)
	}

	return s, nil
}

func cleanNotes(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if utf8.RuneCountInString(s) > maxNotesRunes {
		return "", fmt.Errorf("%w: notes must be at most %d characters", ErrInvalid, maxNotesRunes)
	}

	return s, nil
}

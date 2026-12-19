// Package history keeps per-user search, web lookup, and answer history with
// saved result snapshots for replay.
package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type Kind string

const (
	KindAnswer Kind = "answer"
	KindWeb    Kind = "web"
	KindSearch Kind = "search"
)

const (
	DefaultLimit      = 50
	MaxLimit          = 200
	DefaultMaxEntries = 500

	maxPreviewRunes = 220
	maxQueryRunes   = 2000
)

var (
	ErrNotFound = errors.New("history entry not found")
	ErrInvalid  = errors.New("invalid history request")
)

type Entry struct {
	ID            string    `json:"id"`
	OwnerID       string    `json:"-"`
	Kind          Kind      `json:"kind"`
	Query         string    `json:"query"`
	LabIDs        []string  `json:"lab_ids"`
	Mode          string    `json:"mode,omitempty"`
	Host          string    `json:"host,omitempty"`
	Scope         string    `json:"scope,omitempty"`
	AnswerPreview string    `json:"answer_preview,omitempty"`
	SourcesCount  int       `json:"sources_count"`
	CitedCount    int       `json:"cited_count"`
	Weak          bool      `json:"weak,omitempty"`
	Abstain       bool      `json:"abstain,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

type Detail struct {
	Entry
	Result json.RawMessage `json:"result,omitempty"`
}

type Filter struct {
	Query string
	LabID string
	Kind  Kind
	Limit int
}

type Store interface {
	Add(ctx context.Context, d Detail) (Entry, error)
	UpdateResult(ctx context.Context, ownerID, id string, result json.RawMessage, abstain bool) error
	List(ctx context.Context, ownerID string, filter Filter) ([]Entry, error)
	Get(ctx context.Context, ownerID, id string) (Detail, error)
	Delete(ctx context.Context, ownerID, id string) error
	Clear(ctx context.Context, ownerID string) error
}

type pruner interface {
	Prune(ctx context.Context, ownerID string, keep int) error
}

type Service struct {
	store      Store
	maxEntries int
}

func NewService(store Store) *Service {
	return &Service{store: store, maxEntries: DefaultMaxEntries}
}

// WithRetention caps stored entries per user; <= 0 disables pruning.
func (s *Service) WithRetention(maxEntries int) *Service {
	s.maxEntries = maxEntries
	return s
}

func ValidKind(k Kind) bool {
	switch k {
	case KindAnswer, KindWeb, KindSearch:
		return true
	default:
		return false
	}
}

func (s *Service) Add(ctx context.Context, d Detail) (Entry, error) {
	ownerID, ok := parseUUID(strings.TrimSpace(d.OwnerID))
	if !ok {
		return Entry{}, fmt.Errorf("%w: owner_id must be a uuid", ErrInvalid)
	}

	if !ValidKind(d.Kind) {
		return Entry{}, fmt.Errorf("%w: unknown kind %q", ErrInvalid, d.Kind)
	}

	query := normalizeQuery(d.Query)
	if query == "" {
		return Entry{}, fmt.Errorf("%w: query is required", ErrInvalid)
	}

	if len(d.Result) > 0 && !json.Valid(d.Result) {
		return Entry{}, fmt.Errorf("%w: result must be valid JSON", ErrInvalid)
	}

	d.OwnerID = ownerID
	d.Query = query
	d.LabIDs = cleanLabIDs(d.LabIDs)
	d.Mode = strings.TrimSpace(d.Mode)
	d.Host = strings.TrimSpace(d.Host)
	d.Scope = strings.TrimSpace(d.Scope)
	d.AnswerPreview = Preview(d.AnswerPreview)
	d.SourcesCount = max(0, d.SourcesCount)
	d.CitedCount = max(0, d.CitedCount)

	entry, err := s.store.Add(ctx, d)
	if err != nil {
		return Entry{}, err
	}

	if entry.LabIDs == nil {
		entry.LabIDs = []string{}
	}

	if p, ok := s.store.(pruner); ok && s.maxEntries > 0 {
		_ = p.Prune(ctx, ownerID, s.maxEntries)
	}

	return entry, nil
}

func (s *Service) UpdateResult(ctx context.Context, ownerID, id string, result json.RawMessage, abstain bool) error {
	ownerID, ok := parseUUID(strings.TrimSpace(ownerID))
	if !ok {
		return fmt.Errorf("%w: owner_id must be a uuid", ErrInvalid)
	}

	id, ok = parseUUID(strings.TrimSpace(id))
	if !ok {
		return ErrNotFound
	}

	if len(result) > 0 && !json.Valid(result) {
		return fmt.Errorf("%w: result must be valid JSON", ErrInvalid)
	}

	return s.store.UpdateResult(ctx, ownerID, id, result, abstain)
}

func (s *Service) List(ctx context.Context, ownerID string, filter Filter) ([]Entry, error) {
	ownerID, ok := parseUUID(strings.TrimSpace(ownerID))
	if !ok {
		return nil, fmt.Errorf("%w: owner_id must be a uuid", ErrInvalid)
	}

	if filter.Kind != "" && !ValidKind(filter.Kind) {
		return nil, fmt.Errorf("%w: unknown kind %q", ErrInvalid, filter.Kind)
	}

	if lab := strings.TrimSpace(filter.LabID); lab != "" {
		id, ok := parseUUID(lab)
		if !ok {
			return []Entry{}, nil
		}

		filter.LabID = id
	}

	filter.Query = strings.TrimSpace(filter.Query)

	switch {
	case filter.Limit <= 0:
		filter.Limit = DefaultLimit
	case filter.Limit > MaxLimit:
		filter.Limit = MaxLimit
	}

	entries, err := s.store.List(ctx, ownerID, filter)
	if err != nil {
		return nil, err
	}

	if entries == nil {
		return []Entry{}, nil
	}

	for i := range entries {
		if entries[i].LabIDs == nil {
			entries[i].LabIDs = []string{}
		}
	}

	return entries, nil
}

func (s *Service) Get(ctx context.Context, ownerID, id string) (Detail, error) {
	ownerID, ok := parseUUID(strings.TrimSpace(ownerID))
	if !ok {
		return Detail{}, fmt.Errorf("%w: owner_id must be a uuid", ErrInvalid)
	}

	id, ok = parseUUID(strings.TrimSpace(id))
	if !ok {
		return Detail{}, ErrNotFound
	}

	detail, err := s.store.Get(ctx, ownerID, id)
	if err != nil {
		return Detail{}, err
	}

	if detail.LabIDs == nil {
		detail.LabIDs = []string{}
	}

	return detail, nil
}

func (s *Service) Delete(ctx context.Context, ownerID, id string) error {
	ownerID, ok := parseUUID(strings.TrimSpace(ownerID))
	if !ok {
		return fmt.Errorf("%w: owner_id must be a uuid", ErrInvalid)
	}

	id, ok = parseUUID(strings.TrimSpace(id))
	if !ok {
		return ErrNotFound
	}

	return s.store.Delete(ctx, ownerID, id)
}

func (s *Service) Clear(ctx context.Context, ownerID string) error {
	ownerID, ok := parseUUID(strings.TrimSpace(ownerID))
	if !ok {
		return fmt.Errorf("%w: owner_id must be a uuid", ErrInvalid)
	}

	return s.store.Clear(ctx, ownerID)
}

var (
	reCodeFence  = regexp.MustCompile("(?m)^```[^\\n]*$")
	reMDLink     = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]+\)`)
	reCite       = regexp.MustCompile(`\[\s*\d+(?:\s*[,;-]\s*\d+)*\s*\]`)
	reLinePrefix = regexp.MustCompile(`(?m)^\s*(?:#{1,6}\s+|>\s*|[-*+]\s+|\d+\.\s+)`)
	reInlineFmt  = regexp.MustCompile("[*_`~]+")
	reSpacePunct = regexp.MustCompile(`\s+([.,;:!?])`)
)

// Preview collapses markdown and citations into a single-line plain-text summary.
func Preview(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}

	s = reCodeFence.ReplaceAllString(s, " ")
	s = reMDLink.ReplaceAllString(s, "$1")
	s = reCite.ReplaceAllString(s, "")
	s = reLinePrefix.ReplaceAllString(s, "")
	s = reInlineFmt.ReplaceAllString(s, "")
	s = strings.Join(strings.Fields(s), " ")
	s = reSpacePunct.ReplaceAllString(s, "$1")
	s = strings.TrimSpace(s)

	if utf8.RuneCountInString(s) <= maxPreviewRunes {
		return s
	}

	runes := []rune(s)
	cut := runes[:maxPreviewRunes-1]

	// Prefer a word boundary when one sits near the end of the window.
	if sp := strings.LastIndexByte(string(cut), ' '); sp > len(string(cut))*2/3 {
		return strings.TrimRight(string(cut)[:sp], " ,;:-") + "…"
	}

	return strings.TrimRight(string(cut), " ,;:-") + "…"
}

func normalizeQuery(q string) string {
	q = strings.Join(strings.Fields(q), " ")
	if r := []rune(q); len(r) > maxQueryRunes {
		q = strings.TrimSpace(string(r[:maxQueryRunes]))
	}

	return q
}

func cleanLabIDs(ids []string) []string {
	out := make([]string, 0, len(ids))

	for _, raw := range ids {
		id, ok := parseUUID(strings.TrimSpace(raw))
		if !ok || slices.Contains(out, id) {
			continue
		}

		out = append(out, id)
	}

	return out
}

func parseUUID(raw string) (string, bool) {
	if len(raw) != 36 {
		return "", false
	}

	id := []byte(raw)

	for i, c := range id {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return "", false
			}
		case '0' <= c && c <= '9', 'a' <= c && c <= 'f':
		case 'A' <= c && c <= 'F':
			id[i] = c + 'a' - 'A'
		default:
			return "", false
		}
	}

	return string(id), true
}

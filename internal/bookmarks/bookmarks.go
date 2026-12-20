package bookmarks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

var (
	ErrNotFound = errors.New("no such bookmark")
	ErrInvalid  = errors.New("invalid bookmark request")
)

const (
	KindTopic  = "topic"
	KindSource = "source"
	KindClaim  = "claim"
	KindThread = "thread"

	maxCollectionRunes = 40
	maxTitleRunes      = 300
	maxTargetIDRunes   = 2048
	maxURLBytes        = 2048
	maxNoteRunes       = 4000
)

// Bookmark represents a user's personally saved item (separate from canonical #tags).
type Bookmark struct {
	ID         uuid.UUID `json:"id"`
	OwnerID    string    `json:"owner_id,omitempty"`
	Kind       string    `json:"kind"`
	TargetID   string    `json:"target_id"`
	Title      string    `json:"title"`
	URL        string    `json:"url,omitempty"`
	Note       string    `json:"note,omitempty"`
	Collection string    `json:"collection,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// SaveRequest carries the fields for creating or updating a personal bookmark.
type SaveRequest struct {
	Kind       string `json:"kind"`
	TargetID   string `json:"target_id"`
	Title      string `json:"title,omitempty"`
	URL        string `json:"url,omitempty"`
	Note       string `json:"note,omitempty"`
	Collection string `json:"collection,omitempty"`
}

// Store persists personal bookmarks scoped by owner_id.
type Store interface {
	List(ctx context.Context, ownerID, kind, collection string) ([]Bookmark, error)
	Save(ctx context.Context, b Bookmark) (Bookmark, error)
	Delete(ctx context.Context, ownerID string, id uuid.UUID) error
	Collections(ctx context.Context, ownerID string) ([]string, error)
}

// Service validates and manages personal bookmarks per user.
type Service struct {
	store Store
}

func NewService(store Store) *Service {
	return &Service{store: store}
}

// NormalizeKind canonicalizes and validates a bookmark kind.
func NormalizeKind(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case KindTopic:
		return KindTopic, nil
	case KindSource:
		return KindSource, nil
	case KindClaim:
		return KindClaim, nil
	case KindThread:
		return KindThread, nil
	default:
		return "", fmt.Errorf("%w: kind must be topic, source, claim, or thread", ErrInvalid)
	}
}

// NormalizeCollection canonicalizes an optional bookmark collection label
// (e.g. "Reading List" -> "reading-list"). Empty input yields "".
func NormalizeCollection(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimLeft(s, "#")
	s = strings.ToLower(s)

	var b strings.Builder
	b.Grow(len(s))

	lastDash := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r), r == '-':
			if !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_':
			b.WriteRune(r)
			lastDash = false
		}
	}

	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return ""
	}

	runes := []rune(out)
	if len(runes) > maxCollectionRunes {
		out = strings.Trim(string(runes[:maxCollectionRunes]), "-_")
	}

	return out
}

func (s *Service) List(ctx context.Context, ownerID, kind, collection string) ([]Bookmark, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return nil, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}

	var normKind string
	if strings.TrimSpace(kind) != "" {
		var err error
		normKind, err = NormalizeKind(kind)
		if err != nil {
			return nil, err
		}
	}

	normCollection := NormalizeCollection(collection)

	items, err := s.store.List(ctx, ownerID, normKind, normCollection)
	if err != nil {
		return nil, err
	}
	if items == nil {
		return []Bookmark{}, nil
	}

	return items, nil
}

func (s *Service) Save(ctx context.Context, ownerID string, req SaveRequest) (Bookmark, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return Bookmark{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}

	kind, err := NormalizeKind(req.Kind)
	if err != nil {
		return Bookmark{}, err
	}

	targetID := strings.TrimSpace(req.TargetID)
	if targetID == "" {
		return Bookmark{}, fmt.Errorf("%w: target_id is required", ErrInvalid)
	}
	if len([]rune(targetID)) > maxTargetIDRunes {
		return Bookmark{}, fmt.Errorf("%w: target_id is too long", ErrInvalid)
	}

	title := trimRunes(strings.TrimSpace(req.Title), maxTitleRunes)

	urlStr := strings.TrimSpace(req.URL)
	if len(urlStr) > maxURLBytes {
		return Bookmark{}, fmt.Errorf("%w: url is too long", ErrInvalid)
	}

	note := strings.TrimSpace(req.Note)
	if len([]rune(note)) > maxNoteRunes {
		return Bookmark{}, fmt.Errorf("%w: note is too long", ErrInvalid)
	}

	collection := NormalizeCollection(req.Collection)

	item := Bookmark{
		ID:         uuid.New(),
		OwnerID:    ownerID,
		Kind:       kind,
		TargetID:   targetID,
		Title:      title,
		URL:        urlStr,
		Note:       note,
		Collection: collection,
		CreatedAt:  time.Now().UTC(),
	}

	return s.store.Save(ctx, item)
}

func (s *Service) Delete(ctx context.Context, ownerID string, id uuid.UUID) error {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if id == uuid.Nil {
		return fmt.Errorf("%w: bookmark id is required", ErrInvalid)
	}

	return s.store.Delete(ctx, ownerID, id)
}

func (s *Service) Collections(ctx context.Context, ownerID string) ([]string, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return nil, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}

	raw, err := s.store.Collections(ctx, ownerID)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, c := range raw {
		norm := NormalizeCollection(c)
		if norm == "" {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	slices.Sort(out)

	return out, nil
}

func trimRunes(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	count := 0
	for idx := range s {
		if count == max {
			return s[:idx]
		}
		count++
	}
	return s
}

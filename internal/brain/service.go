package brain

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

var (
	// Returned for missing topics and topics belonging to another user.
	ErrNotFound = errors.New("no such topic")
	ErrInvalid  = errors.New("invalid brain request")
)

const defaultAssignedBy = "user"

// TopicSummary describes a user's topic (backed by a lab) along with corpus
// and fact-ledger summary statistics.
type TopicSummary struct {
	ID             uuid.UUID `json:"id"`
	Name           string    `json:"name"`
	Slug           string    `json:"slug"`
	Description    string    `json:"description"`
	IntentPreset   string    `json:"intent_preset"`
	CustomIntent   string    `json:"custom_intent,omitempty"`
	PageCount      int       `json:"page_count"`
	ClaimCount     int       `json:"claim_count"`
	ContestedCount int       `json:"contested_count"`
	NewestYear     int       `json:"newest_year,omitempty"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// Store persists and reads topic memberships and claim statistics.
type Store interface {
	ListTopics(ctx context.Context, ownerID string) ([]TopicSummary, error)
	UserTopicIDs(ctx context.Context, ownerID string) ([]uuid.UUID, error)
	TopicPageURLs(ctx context.Context, topicIDs []uuid.UUID) (map[uuid.UUID][]string, error)
	PageClaimCounts(ctx context.Context, pageURLs []string) (map[string]int, error)
	TagPage(ctx context.Context, ownerID string, topicID uuid.UUID, pageURL, assignedBy string) error
	UntagPage(ctx context.Context, ownerID string, topicID uuid.UUID, pageURL string) error
	TopicsForPage(ctx context.Context, ownerID string, pageURL string) ([]TopicSummary, error)
}

// Service coordinates ownership-checked topic listing, tri-state scope
// resolution, and multi-topic page tagging.
type Service struct {
	store Store
}

func NewService(store Store) *Service {
	return &Service{store: store}
}

func (s *Service) ListTopics(ctx context.Context, ownerID string) ([]TopicSummary, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return nil, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}

	topics, err := s.store.ListTopics(ctx, ownerID)
	if err != nil {
		return nil, err
	}

	if topics == nil {
		return []TopicSummary{}, nil
	}

	return topics, nil
}

func (s *Service) Resolve(ctx context.Context, ownerID string, filter ScopeFilter) (ScopeResolution, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return ScopeResolution{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}

	if err := ValidateMatch(filter.Match); err != nil {
		return ScopeResolution{}, err
	}

	for _, id := range filter.Include {
		if id == uuid.Nil {
			return ScopeResolution{}, fmt.Errorf("%w: include contains nil topic id", ErrInvalid)
		}
	}

	for _, id := range filter.Exclude {
		if id == uuid.Nil {
			return ScopeResolution{}, fmt.Errorf("%w: exclude contains nil topic id", ErrInvalid)
		}
	}

	ownedIDs, err := s.store.UserTopicIDs(ctx, ownerID)
	if err != nil {
		return ScopeResolution{}, err
	}

	owned := make(map[uuid.UUID]struct{}, len(ownedIDs))
	for _, id := range ownedIDs {
		owned[id] = struct{}{}
	}

	for _, id := range filter.Include {
		if _, ok := owned[id]; !ok {
			return ScopeResolution{}, ErrNotFound
		}
	}

	for _, id := range filter.Exclude {
		if _, ok := owned[id]; !ok {
			return ScopeResolution{}, ErrNotFound
		}
	}

	var needed []uuid.UUID
	if len(filter.Include) == 0 {
		needed = ownedIDs
	} else {
		needed = dedupeUUIDs(append(slices.Clone(filter.Include), filter.Exclude...))
	}

	var topicToPages map[uuid.UUID][]string
	if len(needed) > 0 {
		topicToPages, err = s.store.TopicPageURLs(ctx, needed)
		if err != nil {
			return ScopeResolution{}, err
		}
	}

	urlSet := make(map[string]struct{})
	for _, urls := range topicToPages {
		for _, u := range urls {
			if u != "" {
				urlSet[u] = struct{}{}
			}
		}
	}

	var claimCounts map[string]int
	if len(urlSet) > 0 {
		allURLs := make([]string, 0, len(urlSet))
		for u := range urlSet {
			allURLs = append(allURLs, u)
		}
		slices.Sort(allURLs)

		claimCounts, err = s.store.PageClaimCounts(ctx, allURLs)
		if err != nil {
			return ScopeResolution{}, err
		}
	}

	return ResolveScope(filter, ownedIDs, topicToPages, claimCounts), nil
}

func (s *Service) TagPage(ctx context.Context, ownerID string, topicID uuid.UUID, pageURL, assignedBy string) error {
	ownerID = strings.TrimSpace(ownerID)
	pageURL = strings.TrimSpace(pageURL)
	assignedBy = strings.TrimSpace(assignedBy)

	if ownerID == "" {
		return fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if topicID == uuid.Nil {
		return fmt.Errorf("%w: topic_id is required", ErrInvalid)
	}
	if pageURL == "" {
		return fmt.Errorf("%w: page_url is required", ErrInvalid)
	}
	if assignedBy == "" {
		assignedBy = defaultAssignedBy
	}

	return s.store.TagPage(ctx, ownerID, topicID, pageURL, assignedBy)
}

func (s *Service) UntagPage(ctx context.Context, ownerID string, topicID uuid.UUID, pageURL string) error {
	ownerID = strings.TrimSpace(ownerID)
	pageURL = strings.TrimSpace(pageURL)

	if ownerID == "" {
		return fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if topicID == uuid.Nil {
		return fmt.Errorf("%w: topic_id is required", ErrInvalid)
	}
	if pageURL == "" {
		return fmt.Errorf("%w: page_url is required", ErrInvalid)
	}

	return s.store.UntagPage(ctx, ownerID, topicID, pageURL)
}

func (s *Service) TopicsForPage(ctx context.Context, ownerID string, pageURL string) ([]TopicSummary, error) {
	ownerID = strings.TrimSpace(ownerID)
	pageURL = strings.TrimSpace(pageURL)

	if ownerID == "" {
		return nil, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if pageURL == "" {
		return nil, fmt.Errorf("%w: page_url is required", ErrInvalid)
	}

	topics, err := s.store.TopicsForPage(ctx, ownerID, pageURL)
	if err != nil {
		return nil, err
	}

	if topics == nil {
		return []TopicSummary{}, nil
	}

	return topics, nil
}

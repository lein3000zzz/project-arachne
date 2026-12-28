package brain

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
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
	Tags           []string  `json:"tags,omitempty"`
	PageCount      int       `json:"page_count"`
	ClaimCount     int       `json:"claim_count"`
	ContestedCount int       `json:"contested_count"`
	NewestYear     int       `json:"newest_year,omitempty"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// TopicTagEvidence holds a topic's own content signals and rejected tags used
// for deterministic auto-tagging.
type TopicTagEvidence struct {
	Name         string
	Description  string
	Subtopics    []string
	Subjects     []string
	SourceTitles []string
	RejectedTags []string
}

// Store persists and reads topic memberships, user tags, and claim statistics.
type Store interface {
	ListTopics(ctx context.Context, ownerID string) ([]TopicSummary, error)
	UserTopicIDs(ctx context.Context, ownerID string) ([]uuid.UUID, error)
	TopicPageURLs(ctx context.Context, topicIDs []uuid.UUID) (map[uuid.UUID][]string, error)
	TopicTags(ctx context.Context, ownerID string) (map[uuid.UUID][]string, error)
	PageTags(ctx context.Context, ownerID string) (map[string][]string, error)
	SetTopicTags(ctx context.Context, ownerID string, topicID uuid.UUID, tags []string) error
	SetPageTags(ctx context.Context, ownerID string, pageURL string, tags []string) error
	TopicTagEvidence(ctx context.Context, ownerID string, topicID uuid.UUID) (TopicTagEvidence, error)
	RejectTopicTag(ctx context.Context, ownerID string, topicID uuid.UUID, tag string) ([]string, error)
	PageClaimCounts(ctx context.Context, ownerID string, pageURLs []string) (map[string]int, error)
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

	var relations []ThemeRelation
	if hs, ok := s.store.(HierarchyStore); ok && (len(filter.Include) > 0 || len(filter.Exclude) > 0) {
		rawRels, err := hs.ListThemeRelations(ctx, ownerID)
		if err != nil {
			return ScopeResolution{}, err
		}
		for _, rel := range rawRels {
			if _, okP := owned[rel.ParentID]; !okP {
				continue
			}
			if _, okC := owned[rel.ChildID]; !okC {
				continue
			}
			relations = append(relations, rel)
		}
	}

	incTags := NormalizeTags(filter.IncludeTags)
	excTags := NormalizeTags(filter.ExcludeTags)
	hasTagFilter := len(incTags) > 0 || len(excTags) > 0

	var needed []uuid.UUID
	if len(filter.Include) == 0 || hasTagFilter {
		needed = ownedIDs
	} else {
		incExpanded := ExpandDescendants(relations, filter.Include)
		excExpanded := ExpandDescendants(relations, filter.Exclude)
		needed = dedupeUUIDs(append(incExpanded, excExpanded...))
	}

	var topicToPages map[uuid.UUID][]string
	if len(needed) > 0 {
		topicToPages, err = s.store.TopicPageURLs(ctx, needed)
		if err != nil {
			return ScopeResolution{}, err
		}
	}

	var tagToPages map[string][]string
	if hasTagFilter {
		topicTags, err := s.store.TopicTags(ctx, ownerID)
		if err != nil {
			return ScopeResolution{}, err
		}
		pageTags, err := s.store.PageTags(ctx, ownerID)
		if err != nil {
			return ScopeResolution{}, err
		}
		tagToPages = BuildTagToPages(topicTags, topicToPages, pageTags)
	}

	effectiveTopicToPages := topicToPages
	if len(relations) > 0 && len(topicToPages) > 0 {
		// Expand each included/excluded topic's effective page set to cover its
		// 'contains' descendants so MatchAll intersects theme subtrees properly
		// while explicit -Exclude still overrides included ancestors.
		effectiveTopicToPages = maps.Clone(topicToPages)
		expandInto := func(seeds []uuid.UUID) {
			for _, id := range dedupeUUIDs(seeds) {
				desc := ExpandDescendants(relations, []uuid.UUID{id})
				if len(desc) <= 1 {
					continue
				}
				merged := make(map[string]struct{})
				for _, d := range desc {
					addTopicPages(merged, topicToPages[d])
				}
				urls := make([]string, 0, len(merged))
				for u := range merged {
					urls = append(urls, u)
				}
				slices.Sort(urls)
				effectiveTopicToPages[id] = urls
			}
		}
		expandInto(filter.Include)
		expandInto(filter.Exclude)
	}

	urlSet := make(map[string]struct{})
	for _, urls := range topicToPages {
		for _, u := range urls {
			if u != "" {
				urlSet[u] = struct{}{}
			}
		}
	}
	for _, urls := range tagToPages {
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

		claimCounts, err = s.store.PageClaimCounts(ctx, ownerID, allURLs)
		if err != nil {
			return ScopeResolution{}, err
		}
	}

	return ResolveScopeWithTags(filter, ownedIDs, effectiveTopicToPages, tagToPages, claimCounts), nil
}

func (s *Service) ListTags(ctx context.Context, ownerID string) ([]TagSummary, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return nil, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}

	topicTags, err := s.store.TopicTags(ctx, ownerID)
	if err != nil {
		return nil, err
	}

	pageTags, err := s.store.PageTags(ctx, ownerID)
	if err != nil {
		return nil, err
	}

	taggedTopicIDs := make([]uuid.UUID, 0, len(topicTags))
	for id, raw := range topicTags {
		if len(NormalizeTags(raw)) > 0 {
			taggedTopicIDs = append(taggedTopicIDs, id)
		}
	}

	var topicToPages map[uuid.UUID][]string
	if len(taggedTopicIDs) > 0 {
		topicToPages, err = s.store.TopicPageURLs(ctx, taggedTopicIDs)
		if err != nil {
			return nil, err
		}
	}

	topicSets := make(map[string]map[uuid.UUID]struct{})
	pageSets := make(map[string]map[string]struct{})
	ensureTag := func(tag string) {
		if _, ok := topicSets[tag]; !ok {
			topicSets[tag] = make(map[uuid.UUID]struct{})
		}
		if _, ok := pageSets[tag]; !ok {
			pageSets[tag] = make(map[string]struct{})
		}
	}

	for topicID, raw := range topicTags {
		pages := topicToPages[topicID]
		for _, tag := range NormalizeTags(raw) {
			ensureTag(tag)
			topicSets[tag][topicID] = struct{}{}
			for _, u := range pages {
				if u != "" {
					pageSets[tag][u] = struct{}{}
				}
			}
		}
	}

	for pageURL, raw := range pageTags {
		pageURL = strings.TrimSpace(pageURL)
		if pageURL == "" {
			continue
		}
		for _, tag := range NormalizeTags(raw) {
			ensureTag(tag)
			pageSets[tag][pageURL] = struct{}{}
		}
	}

	out := make([]TagSummary, 0, len(topicSets))
	for tag := range topicSets {
		out = append(out, TagSummary{
			Tag:        tag,
			TopicCount: len(topicSets[tag]),
			PageCount:  len(pageSets[tag]),
		})
	}

	slices.SortFunc(out, func(a, b TagSummary) int {
		return cmp.Or(
			cmp.Compare(b.PageCount, a.PageCount),
			cmp.Compare(b.TopicCount, a.TopicCount),
			cmp.Compare(a.Tag, b.Tag),
		)
	})

	return out, nil
}

func (s *Service) SetTopicTags(ctx context.Context, ownerID string, topicID uuid.UUID, tags []string) ([]string, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return nil, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if topicID == uuid.Nil {
		return nil, fmt.Errorf("%w: topic_id is required", ErrInvalid)
	}

	norm := NormalizeTags(tags)
	if norm == nil {
		norm = []string{}
	}

	if err := s.store.SetTopicTags(ctx, ownerID, topicID, norm); err != nil {
		return nil, err
	}

	return norm, nil
}

// RecomputeTopicTags derives canonical tags deterministically from the topic's
// own name, description, subtopics, fact-ledger subjects, and source titles,
// honoring rejected tags, then persists them on the topic.
func (s *Service) RecomputeTopicTags(ctx context.Context, ownerID string, topicID uuid.UUID) ([]string, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return nil, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if topicID == uuid.Nil {
		return nil, fmt.Errorf("%w: topic_id is required", ErrInvalid)
	}

	norm, err := s.computeTopicTags(ctx, ownerID, topicID)
	if err != nil {
		return nil, err
	}

	if err := s.store.SetTopicTags(ctx, ownerID, topicID, norm); err != nil {
		return nil, err
	}

	return norm, nil
}

func (s *Service) computeTopicTags(ctx context.Context, ownerID string, topicID uuid.UUID) ([]string, error) {
	ev, err := s.store.TopicTagEvidence(ctx, ownerID, topicID)
	if err != nil {
		return nil, err
	}

	topicTags, err := s.store.TopicTags(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	pageTags, err := s.store.PageTags(ctx, ownerID)
	if err != nil {
		return nil, err
	}

	canonicalSet := make(map[string]struct{})
	for id, tags := range topicTags {
		if id == topicID {
			continue
		}
		for _, t := range NormalizeTags(tags) {
			canonicalSet[t] = struct{}{}
		}
	}
	for _, tags := range pageTags {
		for _, t := range NormalizeTags(tags) {
			canonicalSet[t] = struct{}{}
		}
	}

	canonical := make([]string, 0, len(canonicalSet))
	for t := range canonicalSet {
		canonical = append(canonical, t)
	}
	slices.Sort(canonical)

	computed := ComputeTopicTags(AutoTagInput{
		Name:              ev.Name,
		Description:       ev.Description,
		Subtopics:         ev.Subtopics,
		Subjects:          ev.Subjects,
		SourceTitles:      ev.SourceTitles,
		ExistingCanonical: canonical,
		Rejected:          ev.RejectedTags,
	})

	norm := NormalizeTags(computed)
	if norm == nil {
		norm = []string{}
	}

	return norm, nil
}

func mergePreservingTags(existing, recomputed []string) []string {
	base := NormalizeTags(existing)
	seen := make(map[string]struct{}, len(base))
	out := make([]string, 0, min(len(base)+len(recomputed), maxTagsPerItem))
	for _, t := range base {
		seen[t] = struct{}{}
		out = append(out, t)
	}
	for _, t := range NormalizeTags(recomputed) {
		if len(out) >= maxTagsPerItem {
			break
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	slices.Sort(out)
	return out
}

// RejectTopicTag removes a tag from a topic and records it in rejected_tags so
// future auto-retagging will not restore it.
func (s *Service) RejectTopicTag(ctx context.Context, ownerID string, topicID uuid.UUID, tag string) ([]string, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return nil, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if topicID == uuid.Nil {
		return nil, fmt.Errorf("%w: topic_id is required", ErrInvalid)
	}

	norm := NormalizeTag(tag)
	if norm == "" {
		return nil, fmt.Errorf("%w: tag is required", ErrInvalid)
	}

	remaining, err := s.store.RejectTopicTag(ctx, ownerID, topicID, norm)
	if err != nil {
		return nil, err
	}

	out := NormalizeTags(remaining)
	if out == nil {
		return []string{}, nil
	}

	return out, nil
}

func (s *Service) SetPageTags(ctx context.Context, ownerID string, pageURL string, tags []string) ([]string, error) {
	ownerID = strings.TrimSpace(ownerID)
	pageURL = strings.TrimSpace(pageURL)
	if ownerID == "" {
		return nil, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if pageURL == "" {
		return nil, fmt.Errorf("%w: page_url is required", ErrInvalid)
	}

	norm := NormalizeTags(tags)
	if norm == nil {
		norm = []string{}
	}

	if err := s.store.SetPageTags(ctx, ownerID, pageURL, norm); err != nil {
		return nil, err
	}

	return norm, nil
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

func (s *Service) GetHierarchy(ctx context.Context, ownerID string) (ThemeHierarchy, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return ThemeHierarchy{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}

	topics, err := s.store.ListTopics(ctx, ownerID)
	if err != nil {
		return ThemeHierarchy{}, err
	}

	var relations []ThemeRelation
	if hs, ok := s.store.(HierarchyStore); ok {
		relations, err = hs.ListThemeRelations(ctx, ownerID)
		if err != nil {
			return ThemeHierarchy{}, err
		}
	}

	return BuildThemeHierarchy(topics, relations), nil
}

func (s *Service) NestTheme(ctx context.Context, ownerID string, parentID, childID uuid.UUID, relation string) error {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if parentID == uuid.Nil || childID == uuid.Nil {
		return fmt.Errorf("%w: parent_id and child_id are required", ErrInvalid)
	}

	rel, err := NormalizeRelation(relation)
	if err != nil {
		return err
	}
	if parentID == childID {
		if rel == RelationContains {
			return ErrCycle
		}
		return fmt.Errorf("%w: parent_id and child_id must differ", ErrInvalid)
	}

	hs, ok := s.store.(HierarchyStore)
	if !ok {
		return ErrUnsupported
	}

	return hs.UpsertThemeRelation(ctx, ownerID, parentID, childID, rel)
}

func (s *Service) UnnestTheme(ctx context.Context, ownerID string, parentID, childID uuid.UUID) error {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if parentID == uuid.Nil || childID == uuid.Nil {
		return fmt.Errorf("%w: parent_id and child_id are required", ErrInvalid)
	}

	hs, ok := s.store.(HierarchyStore)
	if !ok {
		return ErrUnsupported
	}

	return hs.DeleteThemeRelation(ctx, ownerID, parentID, childID)
}

func (s *Service) MergeThemes(ctx context.Context, ownerID string, targetID, sourceID uuid.UUID) (MergeResult, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return MergeResult{}, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if targetID == uuid.Nil || sourceID == uuid.Nil {
		return MergeResult{}, fmt.Errorf("%w: target_id and source_id are required", ErrInvalid)
	}
	if targetID == sourceID {
		return MergeResult{}, fmt.Errorf("%w: cannot merge a theme into itself", ErrInvalid)
	}

	hs, ok := s.store.(HierarchyStore)
	if !ok {
		return MergeResult{}, ErrUnsupported
	}

	res, err := hs.MergeThemes(ctx, ownerID, targetID, sourceID)
	if err != nil {
		return MergeResult{}, err
	}

	mergedTags := NormalizeTags(res.Tags)
	if recomputed, rErr := s.computeTopicTags(ctx, ownerID, targetID); rErr == nil {
		combined := mergePreservingTags(mergedTags, recomputed)
		if !slices.Equal(combined, mergedTags) {
			if err := s.store.SetTopicTags(ctx, ownerID, targetID, combined); err == nil {
				res.Tags = combined
			} else {
				res.Tags = mergedTags
			}
		} else {
			res.Tags = combined
		}
	} else {
		res.Tags = mergedTags
	}
	if res.Tags == nil {
		res.Tags = []string{}
	}

	return res, nil
}

func (s *Service) SuggestOverlaps(ctx context.Context, ownerID string, topicID uuid.UUID) ([]ThemeOverlap, error) {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" {
		return nil, fmt.Errorf("%w: owner_id is required", ErrInvalid)
	}
	if topicID == uuid.Nil {
		return nil, fmt.Errorf("%w: topic_id is required", ErrInvalid)
	}

	topics, err := s.store.ListTopics(ctx, ownerID)
	if err != nil {
		return nil, err
	}

	var (
		target TopicSummary
		found  bool
	)
	for _, t := range topics {
		if t.ID == topicID {
			target = t
			found = true
			break
		}
	}
	if !found {
		return nil, ErrNotFound
	}

	var (
		relations    []ThemeRelation
		sharedCounts map[uuid.UUID]int
	)
	if hs, ok := s.store.(HierarchyStore); ok {
		relations, err = hs.ListThemeRelations(ctx, ownerID)
		if err != nil {
			return nil, err
		}
		sharedCounts, err = hs.SharedSourceCounts(ctx, ownerID, topicID)
		if err != nil {
			return nil, err
		}
	}

	overlaps := ComputeThemeOverlaps(target, topics, relations, sharedCounts)
	if overlaps == nil {
		return []ThemeOverlap{}, nil
	}

	return overlaps, nil
}

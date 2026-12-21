package brain

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	RelationContains = "contains"
	RelationRelated  = "related"

	OverlapNestUnder   = "nest_under"
	OverlapAbsorbChild = "absorb_child"
	OverlapMerge       = "merge"
	OverlapLink        = "link"

	overlapMinScore   = 0.20
	overlapMergeFloor = 0.65
	maxThemeOverlaps  = 10
)

var (
	ErrCycle       = errors.New("theme relation would create a cycle")
	ErrUnsupported = errors.New("theme hierarchy store is not configured")
)

// ThemeRelation describes a directed edge between two user topics in the theme graph.
type ThemeRelation struct {
	ParentID  uuid.UUID `json:"parent_id"`
	ChildID   uuid.UUID `json:"child_id"`
	Relation  string    `json:"relation"`
	CreatedAt time.Time `json:"created_at"`
}

// ThemeHierarchy represents a user's topics together with their theme DAG structure.
type ThemeHierarchy struct {
	Topics           []TopicSummary         `json:"topics"`
	Relations        []ThemeRelation        `json:"relations"`
	Roots            []uuid.UUID            `json:"roots"`
	ChildrenByParent map[string][]uuid.UUID `json:"children_by_parent"`
	ParentsByChild   map[string][]uuid.UUID `json:"parents_by_child"`
}

// ThemeOverlap is a deterministic, zero-LLM suggestion for relating or merging
// a target topic with another existing topic.
type ThemeOverlap struct {
	OtherTopicID  uuid.UUID `json:"other_topic_id"`
	OtherName     string    `json:"other_name"`
	Action        string    `json:"action"` // "nest_under" | "absorb_child" | "merge" | "link"
	Score         float64   `json:"score"`
	SharedTags    []string  `json:"shared_tags,omitempty"`
	SharedSources int       `json:"shared_sources"`
	Reason        string    `json:"reason"`
}

// MergeResult summarizes the lossless merge of a source topic into a target topic.
type MergeResult struct {
	TargetID       uuid.UUID `json:"target_id"`
	MergedSourceID uuid.UUID `json:"merged_source_id"`
	TargetName     string    `json:"target_name"`
	MovedSources   int       `json:"moved_sources"`
	MovedPages     int       `json:"moved_pages"`
	MovedThreads   int       `json:"moved_threads"`
	MovedConcepts  int       `json:"moved_concepts"`
	Tags           []string  `json:"tags"`
}

// HierarchyStore is an optional extension of Store for theme DAG relations,
// lossless topic merges, and shared-source overlap queries.
type HierarchyStore interface {
	ListThemeRelations(ctx context.Context, ownerID string) ([]ThemeRelation, error)
	UpsertThemeRelation(ctx context.Context, ownerID string, parentID, childID uuid.UUID, relation string) error
	DeleteThemeRelation(ctx context.Context, ownerID string, parentID, childID uuid.UUID) error
	SharedSourceCounts(ctx context.Context, ownerID string, topicID uuid.UUID) (map[uuid.UUID]int, error)
	MergeThemes(ctx context.Context, ownerID string, targetID, sourceID uuid.UUID) (MergeResult, error)
}

// NormalizeRelation validates and normalizes a theme relation kind, defaulting
// empty input to RelationContains.
func NormalizeRelation(relation string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(relation))
	switch trimmed {
	case "", RelationContains:
		return RelationContains, nil
	case RelationRelated:
		return RelationRelated, nil
	default:
		return "", fmt.Errorf("%w: relation must be %q or %q", ErrInvalid, RelationContains, RelationRelated)
	}
}

func isContainsRelation(relation string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(relation))
	return trimmed == "" || trimmed == RelationContains
}

// WouldCreateCycle reports whether adding a hierarchical 'contains' edge
// parentID -> childID would introduce a cycle. Non-hierarchical 'related' edges
// are ignored.
func WouldCreateCycle(relations []ThemeRelation, parentID, childID uuid.UUID) bool {
	if parentID == uuid.Nil || childID == uuid.Nil {
		return false
	}
	if parentID == childID {
		return true
	}

	children := make(map[uuid.UUID][]uuid.UUID)
	for _, rel := range relations {
		if !isContainsRelation(rel.Relation) {
			continue
		}
		if rel.ParentID == uuid.Nil || rel.ChildID == uuid.Nil {
			continue
		}
		children[rel.ParentID] = append(children[rel.ParentID], rel.ChildID)
	}

	visited := map[uuid.UUID]struct{}{childID: {}}
	queue := []uuid.UUID{childID}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range children[cur] {
			if next == parentID {
				return true
			}
			if _, seen := visited[next]; seen {
				continue
			}
			visited[next] = struct{}{}
			queue = append(queue, next)
		}
	}

	return false
}

// ExpandDescendants returns the deduplicated set of seed topic IDs plus all
// reachable descendants along hierarchical 'contains' edges via BFS.
func ExpandDescendants(relations []ThemeRelation, seeds []uuid.UUID) []uuid.UUID {
	cleanSeeds := dedupeUUIDs(seeds)
	if len(cleanSeeds) == 0 {
		return nil
	}

	children := make(map[uuid.UUID][]uuid.UUID)
	for _, rel := range relations {
		if !isContainsRelation(rel.Relation) {
			continue
		}
		if rel.ParentID == uuid.Nil || rel.ChildID == uuid.Nil || rel.ParentID == rel.ChildID {
			continue
		}
		children[rel.ParentID] = append(children[rel.ParentID], rel.ChildID)
	}
	for p := range children {
		children[p] = sortedUniqueUUIDs(children[p])
	}

	visited := make(map[uuid.UUID]struct{}, len(cleanSeeds))
	out := make([]uuid.UUID, 0, len(cleanSeeds))
	queue := make([]uuid.UUID, 0, len(cleanSeeds))

	for _, id := range cleanSeeds {
		visited[id] = struct{}{}
		out = append(out, id)
		queue = append(queue, id)
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, next := range children[cur] {
			if _, seen := visited[next]; seen {
				continue
			}
			visited[next] = struct{}{}
			out = append(out, next)
			queue = append(queue, next)
		}
	}

	return out
}

// BuildThemeHierarchy constructs a ThemeHierarchy snapshot from topics and relations.
// Only 'contains' edges populate Roots, ChildrenByParent, and ParentsByChild;
// Relations includes all edges (both 'contains' and 'related').
func BuildThemeHierarchy(topics []TopicSummary, relations []ThemeRelation) ThemeHierarchy {
	if topics == nil {
		topics = []TopicSummary{}
	}
	if relations == nil {
		relations = []ThemeRelation{}
	}

	topicSet := make(map[uuid.UUID]struct{}, len(topics))
	for _, t := range topics {
		topicSet[t.ID] = struct{}{}
	}

	childrenByParent := make(map[string][]uuid.UUID)
	parentsByChild := make(map[string][]uuid.UUID)
	hasParent := make(map[uuid.UUID]struct{})

	for _, rel := range relations {
		if !isContainsRelation(rel.Relation) {
			continue
		}
		if rel.ParentID == rel.ChildID {
			continue
		}
		if _, ok := topicSet[rel.ParentID]; !ok {
			continue
		}
		if _, ok := topicSet[rel.ChildID]; !ok {
			continue
		}

		pKey := rel.ParentID.String()
		cKey := rel.ChildID.String()
		if !slices.Contains(childrenByParent[pKey], rel.ChildID) {
			childrenByParent[pKey] = append(childrenByParent[pKey], rel.ChildID)
		}
		if !slices.Contains(parentsByChild[cKey], rel.ParentID) {
			parentsByChild[cKey] = append(parentsByChild[cKey], rel.ParentID)
		}
		hasParent[rel.ChildID] = struct{}{}
	}

	roots := make([]uuid.UUID, 0, len(topics))
	for _, t := range topics {
		if _, nested := hasParent[t.ID]; !nested {
			roots = append(roots, t.ID)
		}
	}

	return ThemeHierarchy{
		Topics:           topics,
		Relations:        relations,
		Roots:            roots,
		ChildrenByParent: childrenByParent,
		ParentsByChild:   parentsByChild,
	}
}

type topicLexProfile struct {
	nameTokens    map[string]struct{}
	profileTokens map[string]struct{}
	tags          map[string]struct{}
}

func buildTopicLexProfile(t TopicSummary) topicLexProfile {
	nameTokens := extractTopicTokens(t.Name)
	profile := make(map[string]struct{}, len(nameTokens)+len(t.Tags)*2)
	for tok := range nameTokens {
		profile[tok] = struct{}{}
	}
	for tok := range extractTopicTokens(t.Description) {
		profile[tok] = struct{}{}
	}

	tags := make(map[string]struct{}, len(t.Tags))
	for _, tag := range NormalizeTags(t.Tags) {
		tags[tag] = struct{}{}
		for tok := range extractTopicTokens(strings.ReplaceAll(tag, "-", " ")) {
			profile[tok] = struct{}{}
		}
	}

	return topicLexProfile{
		nameTokens:    nameTokens,
		profileTokens: profile,
		tags:          tags,
	}
}

func extractTopicTokens(text string) map[string]struct{} {
	if strings.TrimSpace(text) == "" {
		return nil
	}

	strong := make(map[string]struct{})
	fallback := make(map[string]struct{})

	for _, seg := range splitSegments(text) {
		for _, raw := range extractSegmentTokens(seg) {
			parts := []string{raw}
			if strings.Contains(raw, "-") {
				parts = splitNonEmpty(raw, "-")
			}
			for _, part := range parts {
				norm := NormalizeTag(part)
				if !isAcceptableUnigram(norm) || isHardStopword(norm) {
					continue
				}
				stem := normalizeStem(norm)
				if stem == "" {
					stem = norm
				}
				if isSoftNoiseWord(norm) {
					fallback[stem] = struct{}{}
				} else {
					strong[stem] = struct{}{}
				}
			}
		}
	}

	if len(strong) > 0 {
		return strong
	}
	return fallback
}

// ComputeThemeOverlaps deterministically detects overlap between target and all
// other unconnected topics without any LLM calls, classifying each candidate as
// merge, nest_under, absorb_child, or link.
func ComputeThemeOverlaps(
	target TopicSummary,
	all []TopicSummary,
	existing []ThemeRelation,
	sharedSourceCounts map[uuid.UUID]int,
) []ThemeOverlap {
	connected := make(map[uuid.UUID]struct{}, len(existing))
	for _, rel := range existing {
		if rel.ParentID == target.ID {
			connected[rel.ChildID] = struct{}{}
		} else if rel.ChildID == target.ID {
			connected[rel.ParentID] = struct{}{}
		}
	}

	targetProf := buildTopicLexProfile(target)
	overlaps := make([]ThemeOverlap, 0)

	for _, other := range all {
		if other.ID == uuid.Nil || other.ID == target.ID {
			continue
		}
		if _, linked := connected[other.ID]; linked {
			continue
		}

		otherProf := buildTopicLexProfile(other)
		sharedSources := sharedSourceCounts[other.ID]
		if sharedSources < 0 {
			sharedSources = 0
		}

		sharedNameCount := setIntersectionCount(targetProf.nameTokens, otherProf.nameTokens)
		titleJaccard := setJaccard(targetProf.nameTokens, otherProf.nameTokens)
		profileJaccard := setJaccard(targetProf.profileTokens, otherProf.profileTokens)

		sharedTags := sortedSetIntersection(targetProf.tags, otherProf.tags)
		tagJaccard := setJaccard(targetProf.tags, otherProf.tags)
		tagContainment := setMaxContainment(targetProf.tags, otherProf.tags)
		tagSignal := 0.0
		if len(sharedTags) > 0 {
			tagSignal = 0.6*tagJaccard + 0.4*tagContainment
		}

		sourceJaccard, sourceSignal := computeSourceOverlap(target.PageCount, other.PageCount, sharedSources)

		// Strict lexical containment: all name tokens of the broader theme appear
		// in the narrower theme's profile, while the narrower theme carries extra
		// specific tokens in its own name.
		otherCoversTarget := len(otherProf.nameTokens) > 0 &&
			isSubset(otherProf.nameTokens, targetProf.profileTokens) &&
			hasExtraToken(targetProf.nameTokens, otherProf.profileTokens)
		targetCoversOther := len(targetProf.nameTokens) > 0 &&
			isSubset(targetProf.nameTokens, otherProf.profileTokens) &&
			hasExtraToken(otherProf.nameTokens, targetProf.profileTokens)

		strictNestUnder := otherCoversTarget && !targetCoversOther
		strictAbsorbChild := targetCoversOther && !otherCoversTarget

		lexSignal := titleJaccard
		if strictNestUnder || strictAbsorbChild {
			lexSignal = math.Max(lexSignal, 0.78)
		} else if profileJaccard > lexSignal {
			lexSignal = math.Max(lexSignal, 0.55*profileJaccard)
		}

		// Noisy-OR keeps scores in [0, 1] while letting strong single signals
		// (shared sources, shared tags, or lexical match) surface cleanly.
		score := 1.0 - (1.0-0.85*lexSignal)*(1.0-0.65*tagSignal)*(1.0-0.85*sourceSignal)
		score = math.Round(score*1000) / 1000

		sourceTagOverlap := 0.0
		if sharedSources > 0 {
			if len(targetProf.tags) > 0 && len(otherProf.tags) > 0 {
				sourceTagOverlap = 0.55*sourceJaccard + 0.45*tagJaccard
			} else {
				sourceTagOverlap = sourceJaccard
			}
		}

		hasAnchor := len(sharedTags) > 0 || sharedNameCount > 0 || sharedSources > 0
		otherMuchLarger := hasAnchor && isSignificantlyLarger(other.PageCount, target.PageCount)
		targetMuchLarger := hasAnchor && isSignificantlyLarger(target.PageCount, other.PageCount)

		var action string
		switch {
		case strictNestUnder:
			action = OverlapNestUnder
		case strictAbsorbChild:
			action = OverlapAbsorbChild
		case titleJaccard >= overlapMergeFloor || (sharedSources > 0 && sourceTagOverlap >= overlapMergeFloor):
			action = OverlapMerge
		case otherMuchLarger && !targetMuchLarger && (len(sharedTags) >= 1 || sharedNameCount >= 1 || sharedSources >= 1):
			action = OverlapNestUnder
		case targetMuchLarger && !otherMuchLarger && (len(sharedTags) >= 1 || sharedNameCount >= 1 || sharedSources >= 1):
			action = OverlapAbsorbChild
		case score >= overlapMinScore && (len(sharedTags) > 0 || sharedSources > 0 || sharedNameCount > 0):
			action = OverlapLink
		default:
			continue
		}

		if score < overlapMinScore {
			continue
		}

		overlaps = append(overlaps, ThemeOverlap{
			OtherTopicID:  other.ID,
			OtherName:     other.Name,
			Action:        action,
			Score:         score,
			SharedTags:    sharedTags,
			SharedSources: sharedSources,
			Reason:        formatOverlapReason(action, titleJaccard, strictNestUnder || strictAbsorbChild, sharedTags, sharedSources),
		})
	}

	slices.SortFunc(overlaps, func(a, b ThemeOverlap) int {
		return cmp.Or(
			cmp.Compare(b.Score, a.Score),
			cmp.Compare(a.OtherName, b.OtherName),
			cmp.Compare(a.OtherTopicID.String(), b.OtherTopicID.String()),
		)
	})

	if len(overlaps) > maxThemeOverlaps {
		overlaps = overlaps[:maxThemeOverlaps]
	}

	return overlaps
}

func computeSourceOverlap(targetPages, otherPages, shared int) (jaccard, signal float64) {
	if shared <= 0 {
		return 0, 0
	}

	union := targetPages + otherPages - shared
	if union < shared {
		union = max(targetPages, otherPages, shared)
	}
	jaccard = float64(shared) / float64(union)

	minPages := min(targetPages, otherPages)
	if minPages <= 0 {
		minPages = max(targetPages, otherPages, shared)
	}
	if minPages < shared {
		minPages = shared
	}
	containment := float64(shared) / float64(minPages)

	return jaccard, 0.6*jaccard + 0.4*containment
}

func isSignificantlyLarger(larger, smaller int) bool {
	if larger < 3 {
		return false
	}
	return larger >= max(smaller*2, smaller+5)
}

func setIntersectionCount(a, b map[string]struct{}) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	n := 0
	for k := range a {
		if _, ok := b[k]; ok {
			n++
		}
	}
	return n
}

func sortedSetIntersection(a, b map[string]struct{}) []string {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	out := make([]string, 0)
	for k := range a {
		if _, ok := b[k]; ok {
			out = append(out, k)
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return out
}

func setJaccard(a, b map[string]struct{}) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter := setIntersectionCount(a, b)
	if inter == 0 {
		return 0
	}
	union := len(a) + len(b) - inter
	return float64(inter) / float64(union)
}

func setMaxContainment(a, b map[string]struct{}) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter := setIntersectionCount(a, b)
	if inter == 0 {
		return 0
	}
	return math.Max(float64(inter)/float64(len(a)), float64(inter)/float64(len(b)))
}

func isSubset(sub, super map[string]struct{}) bool {
	if len(sub) == 0 || len(sub) > len(super) {
		return false
	}
	for k := range sub {
		if _, ok := super[k]; !ok {
			return false
		}
	}
	return true
}

func hasExtraToken(tokens, reference map[string]struct{}) bool {
	for k := range tokens {
		if _, ok := reference[k]; !ok {
			return true
		}
	}
	return false
}

func sortedUniqueUUIDs(ids []uuid.UUID) []uuid.UUID {
	clean := dedupeUUIDs(ids)
	slices.SortFunc(clean, func(a, b uuid.UUID) int {
		return cmp.Compare(a.String(), b.String())
	})
	return clean
}

func formatOverlapReason(action string, titleJaccard float64, lexicalContainment bool, sharedTags []string, sharedSources int) string {
	parts := make([]string, 0, 3)
	switch action {
	case OverlapMerge:
		if titleJaccard >= overlapMergeFloor {
			parts = append(parts, "near-identical title")
		} else {
			parts = append(parts, "high source and tag overlap")
		}
	case OverlapNestUnder:
		if lexicalContainment {
			parts = append(parts, "broader parent theme")
		} else {
			parts = append(parts, "larger parent corpus")
		}
	case OverlapAbsorbChild:
		if lexicalContainment {
			parts = append(parts, "narrower sub-theme")
		} else {
			parts = append(parts, "smaller sub-theme corpus")
		}
	case OverlapLink:
		if titleJaccard > 0 {
			parts = append(parts, "related title terms")
		}
	}

	if sharedSources > 0 {
		parts = append(parts, fmt.Sprintf("%d shared %s", sharedSources, plural(sharedSources, "source", "sources")))
	}
	if len(sharedTags) > 0 {
		shown := sharedTags
		if len(shown) > 3 {
			shown = shown[:3]
		}
		prefixed := make([]string, len(shown))
		for i, tag := range shown {
			prefixed[i] = "#" + tag
		}
		parts = append(parts, "shared tags "+strings.Join(prefixed, ", "))
	}

	if len(parts) == 0 {
		return "related theme"
	}
	return strings.Join(parts, "; ")
}

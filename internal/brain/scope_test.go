package brain

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func testUUID(n byte) uuid.UUID {
	var id uuid.UUID
	id[15] = n
	return id
}

func TestResolveScopeEmptyFilterAllTopics(t *testing.T) {
	t1, t2 := testUUID(1), testUUID(2)
	topicToPages := map[uuid.UUID][]string{
		t1: {"https://b.example/1", "https://a.example/1"},
		t2: {"https://a.example/1", "https://c.example/1"},
	}
	claims := map[string]int{
		"https://a.example/1": 5,
		"https://b.example/1": 3,
		"https://c.example/1": 2,
	}

	res := ResolveScope(ScopeFilter{}, []uuid.UUID{t1, t2}, topicToPages, claims)

	if res.Scoped {
		t.Fatalf("expected Scoped=false, got true")
	}
	if res.Match != MatchAny {
		t.Fatalf("Match = %q, want %q", res.Match, MatchAny)
	}
	want := []string{"https://a.example/1", "https://b.example/1", "https://c.example/1"}
	if !slices.Equal(res.PageURLs, want) {
		t.Fatalf("PageURLs = %v, want %v", res.PageURLs, want)
	}
	if res.MatchingPages != 3 || res.ExcludedOverlapPages != 0 || res.MatchingClaims != 10 {
		t.Fatalf("counts = pages:%d overlap:%d claims:%d", res.MatchingPages, res.ExcludedOverlapPages, res.MatchingClaims)
	}
	if res.Summary != "All knowledge (3 sources, 10 claims)" {
		t.Fatalf("Summary = %q", res.Summary)
	}
}

func TestResolveScopeSingleInclude(t *testing.T) {
	t1, t2 := testUUID(1), testUUID(2)
	topicToPages := map[uuid.UUID][]string{
		t1: {"https://b.example/1", "https://a.example/1", "https://a.example/1"},
		t2: {"https://c.example/1"},
	}
	claims := map[string]int{"https://a.example/1": 4, "https://b.example/1": 1, "https://c.example/1": 99}

	res := ResolveScope(ScopeFilter{Include: []uuid.UUID{t1, t1}}, []uuid.UUID{t1, t2}, topicToPages, claims)

	if !res.Scoped || res.IncludeCount != 1 || res.ExcludeCount != 0 {
		t.Fatalf("header = scoped:%v inc:%d exc:%d", res.Scoped, res.IncludeCount, res.ExcludeCount)
	}
	want := []string{"https://a.example/1", "https://b.example/1"}
	if !slices.Equal(res.PageURLs, want) {
		t.Fatalf("PageURLs = %v, want %v", res.PageURLs, want)
	}
	if res.MatchingClaims != 5 || res.ExcludedOverlapPages != 0 {
		t.Fatalf("claims=%d overlap=%d", res.MatchingClaims, res.ExcludedOverlapPages)
	}
}

func TestResolveScopeMultiIncludeUnion(t *testing.T) {
	t1, t2, t3 := testUUID(1), testUUID(2), testUUID(3)
	topicToPages := map[uuid.UUID][]string{
		t1: {"https://a.example", "https://shared.example"},
		t2: {"https://shared.example", "https://b.example"},
		t3: {"https://c.example"},
	}
	claims := map[string]int{"https://a.example": 2, "https://shared.example": 3, "https://b.example": 4, "https://c.example": 10}

	res := ResolveScope(ScopeFilter{
		Include: []uuid.UUID{t1, t2},
		Match:   MatchAny,
	}, []uuid.UUID{t1, t2, t3}, topicToPages, claims)

	want := []string{"https://a.example", "https://b.example", "https://shared.example"}
	if !slices.Equal(res.PageURLs, want) {
		t.Fatalf("PageURLs = %v, want %v", res.PageURLs, want)
	}
	if res.IncludeCount != 2 || res.MatchingPages != 3 || res.MatchingClaims != 9 {
		t.Fatalf("unexpected counts: %+v", res)
	}
	if !strings.Contains(res.Summary, "2 topics (any)") {
		t.Fatalf("Summary = %q", res.Summary)
	}
}

func TestResolveScopeMultiIncludeIntersection(t *testing.T) {
	t1, t2, t3 := testUUID(1), testUUID(2), testUUID(3)
	topicToPages := map[uuid.UUID][]string{
		t1: {"https://a.example", "https://ab.example", "https://abc.example"},
		t2: {"https://b.example", "https://ab.example", "https://abc.example"},
		t3: {"https://c.example", "https://abc.example"},
	}
	claims := map[string]int{"https://abc.example": 7, "https://ab.example": 5}

	res := ResolveScope(ScopeFilter{
		Include: []uuid.UUID{t1, t2, t3},
		Match:   "ALL",
	}, []uuid.UUID{t1, t2, t3}, topicToPages, claims)

	if res.Match != MatchAll {
		t.Fatalf("Match = %q, want %q", res.Match, MatchAll)
	}
	want := []string{"https://abc.example"}
	if !slices.Equal(res.PageURLs, want) {
		t.Fatalf("PageURLs = %v, want %v", res.PageURLs, want)
	}
	if res.MatchingPages != 1 || res.MatchingClaims != 7 {
		t.Fatalf("unexpected counts: %+v", res)
	}
	if !strings.Contains(res.Summary, "3 topics (all)") {
		t.Fatalf("Summary = %q", res.Summary)
	}
}

func TestResolveScopeExcludeOnly(t *testing.T) {
	t1, t2, t3 := testUUID(1), testUUID(2), testUUID(3)
	topicToPages := map[uuid.UUID][]string{
		t1: {"https://a.example", "https://overlap.example"},
		t2: {"https://b.example", "https://overlap.example"},
		t3: {"https://only-excluded.example", "https://overlap.example"},
	}
	claims := map[string]int{"https://a.example": 1, "https://b.example": 2, "https://overlap.example": 50}

	res := ResolveScope(ScopeFilter{
		Exclude: []uuid.UUID{t3},
	}, []uuid.UUID{t1, t2, t3}, topicToPages, claims)

	if !res.Scoped || res.IncludeCount != 0 || res.ExcludeCount != 1 {
		t.Fatalf("unexpected scope metadata: %+v", res)
	}
	want := []string{"https://a.example", "https://b.example"}
	if !slices.Equal(res.PageURLs, want) {
		t.Fatalf("PageURLs = %v, want %v", res.PageURLs, want)
	}
	// Both overlap.example and only-excluded.example were in allUserTopics and in Exclude.
	if res.ExcludedOverlapPages != 2 {
		t.Fatalf("ExcludedOverlapPages = %d, want 2", res.ExcludedOverlapPages)
	}
	if res.MatchingClaims != 3 {
		t.Fatalf("MatchingClaims = %d, want 3", res.MatchingClaims)
	}
	if !strings.Contains(res.Summary, "All topics, excluding 1 (2 overlapping removed)") {
		t.Fatalf("Summary = %q", res.Summary)
	}
}

func TestResolveScopeIncludeExcludeOverlapExcludeWins(t *testing.T) {
	t1, t2, t3 := testUUID(1), testUUID(2), testUUID(3)
	topicToPages := map[uuid.UUID][]string{
		t1: {"https://keep1.example", "https://overlap1.example", "https://overlap2.example"},
		t2: {"https://keep2.example", "https://overlap2.example"},
		t3: {"https://overlap1.example", "https://overlap2.example", "https://unrelated-excluded.example"},
	}
	claims := map[string]int{
		"https://keep1.example":    6,
		"https://keep2.example":    4,
		"https://overlap1.example": 20,
		"https://overlap2.example": 30,
	}

	res := ResolveScope(ScopeFilter{
		Include: []uuid.UUID{t1, t2},
		Exclude: []uuid.UUID{t3},
		Match:   MatchAny,
	}, []uuid.UUID{t1, t2, t3}, topicToPages, claims)

	want := []string{"https://keep1.example", "https://keep2.example"}
	if !slices.Equal(res.PageURLs, want) {
		t.Fatalf("PageURLs = %v, want %v", res.PageURLs, want)
	}
	// Only pages in C ∩ E count as ExcludedOverlapPages (unrelated-excluded is not in C).
	if res.ExcludedOverlapPages != 2 {
		t.Fatalf("ExcludedOverlapPages = %d, want 2", res.ExcludedOverlapPages)
	}
	if res.MatchingPages != 2 || res.MatchingClaims != 10 {
		t.Fatalf("counts = pages:%d claims:%d", res.MatchingPages, res.MatchingClaims)
	}
	if !strings.Contains(res.Summary, "2 topics (any), excluding 1 (2 overlapping removed) · 2 sources") {
		t.Fatalf("Summary = %q", res.Summary)
	}
}

func TestResolveScopeSameTopicInIncludeAndExclude(t *testing.T) {
	t1 := testUUID(1)
	topicToPages := map[uuid.UUID][]string{
		t1: {"https://p1.example", "https://p2.example"},
	}
	claims := map[string]int{"https://p1.example": 5, "https://p2.example": 8}

	res := ResolveScope(ScopeFilter{
		Include: []uuid.UUID{t1},
		Exclude: []uuid.UUID{t1},
	}, []uuid.UUID{t1}, topicToPages, claims)

	if !res.Scoped {
		t.Fatalf("expected Scoped=true")
	}
	if res.PageURLs == nil || len(res.PageURLs) != 0 {
		t.Fatalf("PageURLs = %#v, want empty non-nil slice", res.PageURLs)
	}
	if res.MatchingPages != 0 || res.MatchingClaims != 0 || res.ExcludedOverlapPages != 2 {
		t.Fatalf("counts = pages:%d claims:%d overlap:%d", res.MatchingPages, res.MatchingClaims, res.ExcludedOverlapPages)
	}
}

func TestResolveScopeDeterministicSortingAndNilInputs(t *testing.T) {
	t1, t2 := testUUID(1), testUUID(2)
	topicToPages := map[uuid.UUID][]string{
		t1: {"https://z.example", "https://m.example", "https://a.example"},
		t2: {"https://b.example", "https://y.example"},
	}

	first := ResolveScope(ScopeFilter{Include: []uuid.UUID{t1, t2, uuid.Nil}}, []uuid.UUID{t2, t1}, topicToPages, nil)
	want := []string{"https://a.example", "https://b.example", "https://m.example", "https://y.example", "https://z.example"}

	for range 20 {
		got := ResolveScope(ScopeFilter{Include: []uuid.UUID{t2, t1}}, []uuid.UUID{t1, t2}, topicToPages, nil)
		if !slices.Equal(got.PageURLs, want) || !slices.Equal(got.PageURLs, first.PageURLs) {
			t.Fatalf("non-deterministic PageURLs: got %v, want %v", got.PageURLs, want)
		}
	}

	empty := ResolveScope(ScopeFilter{}, nil, nil, nil)
	if empty.PageURLs == nil || len(empty.PageURLs) != 0 {
		t.Fatalf("empty resolution PageURLs = %#v, want non-nil empty slice", empty.PageURLs)
	}
}

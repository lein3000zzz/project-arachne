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
	if want := []string{"https://only-excluded.example", "https://overlap.example"}; !slices.Equal(res.ExcludedURLs, want) {
		t.Fatalf("ExcludedURLs = %v, want %v", res.ExcludedURLs, want)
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

func TestNormalizeTagAndNormalizeTags(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"###", ""},
		{"---///---", ""},
		{"#Rust", "rust"},
		{"  ##Rust   Lang  ", "rust-lang"},
		{"AI/Safety--2026/", "ai/safety-2026"},
		{"/nested/tag_v2-", "nested/tag_v2"},
		{"a@b!c$d", "abcd"},
		{"Привет Мир", "привет-мир"},
		{"日本語 タグ", "日本語-タグ"},
		{strings.Repeat("a", 50), strings.Repeat("a", 40)},
		{strings.Repeat("a", 39) + "-b", strings.Repeat("a", 39)},
	}

	for _, tc := range cases {
		if got := NormalizeTag(tc.in); got != tc.want {
			t.Errorf("NormalizeTag(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	norm := NormalizeTags([]string{"#Zig", "  rust ", "###", "#RUST", "ai/safety", "go_lang"})
	want := []string{"ai/safety", "go_lang", "rust", "zig"}
	if !slices.Equal(norm, want) {
		t.Fatalf("NormalizeTags = %v, want %v", norm, want)
	}

	// Cap at 30 tags in sorted order.
	many := make([]string, 40)
	for i := range many {
		many[i] = string(rune('a'+(i%26))) + "-" + string(rune('0'+(i/10))) + string(rune('0'+(i%10)))
	}
	capped := NormalizeTags(many)
	if len(capped) != maxTagsPerItem {
		t.Fatalf("capped len = %d, want %d", len(capped), maxTagsPerItem)
	}
	if !slices.IsSorted(capped) {
		t.Fatalf("capped tags not sorted: %v", capped)
	}
}

func TestResolveScopeWithTagsAlgebra(t *testing.T) {
	t1, t2 := testUUID(1), testUUID(2)
	topicToPages := map[uuid.UUID][]string{
		t1: {"https://p1.example", "https://p2.example", "https://p3.example"},
		t2: {"https://p2.example", "https://p4.example"},
	}
	topicTags := map[uuid.UUID][]string{
		t1: {"#Rust"},
		t2: {"zig"},
	}
	pageTags := map[string][]string{
		"https://p1.example": {"async"},
		"https://p3.example": {"zig"},
		"https://p4.example": {"rust", "async"},
	}
	tagToPages := BuildTagToPages(topicTags, topicToPages, pageTags)
	claims := map[string]int{
		"https://p1.example": 3,
		"https://p2.example": 5,
		"https://p3.example": 7,
		"https://p4.example": 11,
	}

	// Include #rust, exclude #zig -> p2 (inherited zig from t2), p3 (direct zig), p4 (inherited zig from t2) all removed!
	res := ResolveScopeWithTags(ScopeFilter{
		IncludeTags: []string{"#Rust"},
		ExcludeTags: []string{"#zig"},
		Match:       MatchAny,
	}, []uuid.UUID{t1, t2}, topicToPages, tagToPages, claims)

	if !res.Scoped || res.IncludeCount != 1 || res.ExcludeCount != 1 {
		t.Fatalf("unexpected header: %+v", res)
	}
	if !slices.Equal(res.PageURLs, []string{"https://p1.example"}) {
		t.Fatalf("PageURLs = %v, want [https://p1.example]", res.PageURLs)
	}
	if res.ExcludedOverlapPages != 3 || res.MatchingClaims != 3 {
		t.Fatalf("overlap=%d claims=%d, want 3 and 3", res.ExcludedOverlapPages, res.MatchingClaims)
	}
	wantSummary := "#rust, -#zig (3 overlapping removed) · 1 source, 3 claims"
	if res.Summary != wantSummary {
		t.Fatalf("Summary = %q, want %q", res.Summary, wantSummary)
	}

	// MatchAll across topic + tag: Include topic t1 AND #async -> only p1.
	inter := ResolveScopeWithTags(ScopeFilter{
		Include:     []uuid.UUID{t1},
		IncludeTags: []string{"async"},
		Match:       MatchAll,
	}, []uuid.UUID{t1, t2}, topicToPages, tagToPages, claims)
	if !slices.Equal(inter.PageURLs, []string{"https://p1.example"}) {
		t.Fatalf("intersection PageURLs = %v, want [https://p1.example]", inter.PageURLs)
	}
	if !strings.Contains(inter.Summary, "1 topic, #async (all)") {
		t.Fatalf("intersection Summary = %q", inter.Summary)
	}

	// ExcludeTags only: removes all #zig pages (p2, p3, p4) from all user pages.
	excOnly := ResolveScopeWithTags(ScopeFilter{
		ExcludeTags: []string{"zig"},
	}, []uuid.UUID{t1, t2}, topicToPages, tagToPages, claims)
	if !excOnly.Scoped || !slices.Equal(excOnly.PageURLs, []string{"https://p1.example"}) || excOnly.ExcludedOverlapPages != 3 {
		t.Fatalf("exclude-only res = %+v", excOnly)
	}
	if !strings.Contains(excOnly.Summary, "All knowledge, -#zig (3 overlapping removed)") {
		t.Fatalf("exclude-only Summary = %q", excOnly.Summary)
	}

	// Same tag in IncludeTags and ExcludeTags -> Exclude always wins.
	cancel := ResolveScopeWithTags(ScopeFilter{
		IncludeTags: []string{"async"},
		ExcludeTags: []string{"async"},
	}, []uuid.UUID{t1, t2}, topicToPages, tagToPages, claims)
	if len(cancel.PageURLs) != 0 || cancel.ExcludedOverlapPages != 2 {
		t.Fatalf("same-tag cancel res = %+v", cancel)
	}
}

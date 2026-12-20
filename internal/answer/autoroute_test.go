package answer

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
	"web-crawler/internal/llm"
)

type fakeRewriteClient struct {
	reply     string
	err       error
	calls     int
	lastReq   llm.Request
	lastScope string
}

func (f *fakeRewriteClient) Stream(ctx context.Context, req llm.Request, _ func(string) error) (llm.Response, error) {
	f.calls++
	f.lastReq = req
	// UsageScopeFrom normalizes unknown custom scopes to ScopeOther; keep track anyway.
	scope, _ := llm.UsageScopeFrom(ctx)
	f.lastScope = scope
	if f.err != nil {
		return llm.Response{}, f.err
	}
	return llm.Response{Text: f.reply}, nil
}

func (f *fakeRewriteClient) Model() string { return "fake-rewrite" }

func TestShouldDecompose(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		question string
		want     bool
	}{
		// Simple / single-fact queries: must stay false (0 extra LLM calls).
		{"empty", "", false},
		{"short_topic", "Napoleon history", false},
		{"single_fact_en", "What is a goroutine?", false},
		{"short_tech", "Zig comptime speed", false},
		{"single_fact_ru", "Что такое горутина в Go?", false},
		{"bare_vs_without_aspect", "Rust vs Go", false},
		{"single_long_clause", "Explain how PostgreSQL vacuum cleans dead tuples in large production tables", false},

		// Multi-question prompts.
		{"two_questions_en", "What is Raft? How does it elect a leader?", true},
		{"two_questions_ru", "Что такое Raft? Как выбирается лидер?", true},

		// Comparative structures (EN).
		{"compare_and", "Compare PostgreSQL and MySQL for analytics", true},
		{"compare_with", "Compare Zig with Rust", true},
		{"vs_with_aspect", "Rust vs Go memory safety and performance", true},
		{"versus_with_aspect", "SQLite versus DuckDB benchmarks", true},
		{"differ_from", "How does Raft differ from Paxos?", true},
		{"difference_between", "What is the difference between B-trees and LSM trees?", true},
		{"pros_and_cons_multi", "Pros and cons of Kubernetes and Nomad", true},

		// Comparative structures (RU).
		{"ru_compare", "Сравни PostgreSQL и ClickHouse для аналитики", true},
		{"ru_differ", "Чем отличается Raft от Paxos?", true},
		{"ru_difference_between", "В чём разница между gRPC и REST?", true},
		{"ru_pros_cons", "Плюсы и минусы Rust и Zig", true},

		// Long multi-clause with >= 2 distinct connectors and >= 12 words.
		{"long_multi_clause", "Explain how Raft handles leader election while also detailing log replication recovery and snapshotting under network partitions", true},
		{"long_single_connector", "Explain how modern Linux kernels schedule threads across multiple physical processor cores and NUMA nodes", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ShouldDecompose(tc.question); got != tc.want {
				t.Fatalf("ShouldDecompose(%q) = %v, want %v", tc.question, got, tc.want)
			}
		})
	}
}

func TestNeedsContextualization(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		question string
		want     bool
	}{
		{"empty", "   ", false},
		{"standalone_en", "What is a goroutine in Go concurrency?", false},
		{"standalone_short_topic", "PostgreSQL MVCC vacuum internals", false},
		{"standalone_ru", "Как работает сборщик мусора в Go?", false},

		// English pronouns & follow-up cues.
		{"pronoun_it", "How fast is it under load?", true},
		{"pronoun_they", "Do they support zero-copy deserialization?", true},
		{"pronoun_this", "Where does this break down in production?", true},
		{"pronoun_both", "Can both run inside a browser?", true},
		{"phrase_what_about", "What about memory overhead in Go?", true},
		{"phrase_how_about", "How about write amplification?", true},
		{"phrase_and_what", "And what happens during a split brain?", true},
		{"word_why", "Why?", true},
		{"word_elaborate", "Elaborate on the locking protocol", true},
		{"phrase_more_details", "Give more details on benchmarks", true},
		{"leading_conjunction", "And latency numbers for NVMe drives?", true},
		{"short_elliptical", "Benchmarks?", true},
		{"short_two_words", "Memory usage?", true},

		// Russian pronouns & follow-up cues.
		{"ru_pronoun_on", "Когда он стал императором?", true},
		{"ru_pronoun_eto", "Как это влияет на производительность?", true},
		{"ru_phrase_a_chto", "А что с потреблением памяти?", true},
		{"ru_word_podrobnee", "Расскажи подробнее про консенсус", true},
		{"ru_word_pochemu", "Почему возник этот конфликт?", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := NeedsContextualization(tc.question); got != tc.want {
				t.Fatalf("NeedsContextualization(%q) = %v, want %v", tc.question, got, tc.want)
			}
		})
	}
}

func TestContextualizeQuery(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	longAnswer := strings.Repeat("a", 500)
	prior := []PriorTurn{
		{Question: "Turn 1 oldest", Answer: "Should be dropped when >3 prior turns"},
		{Question: "What is Raft?", Answer: "Raft is a consensus algorithm."},
		{Question: "How does leader election work?", Answer: longAnswer},
		{Question: "What about log replication?", Answer: "The leader appends entries to followers."},
	}

	t.Run("turn_1_skips_llm", func(t *testing.T) {
		t.Parallel()
		chat := &fakeRewriteClient{reply: "should not run"}
		q, changed := ContextualizeQuery(ctx, chat, "How does it work?", nil)
		if changed || q != "How does it work?" || chat.calls != 0 {
			t.Fatalf("got (%q, %v) calls=%d, want unchanged with 0 calls", q, changed, chat.calls)
		}
	})

	t.Run("standalone_skips_llm", func(t *testing.T) {
		t.Parallel()
		chat := &fakeRewriteClient{reply: "should not run"}
		q, changed := ContextualizeQuery(ctx, chat, "What is PostgreSQL MVCC vacuum architecture?", prior)
		if changed || chat.calls != 0 || q != "What is PostgreSQL MVCC vacuum architecture?" {
			t.Fatalf("got (%q, %v) calls=%d, want standalone unchanged with 0 calls", q, changed, chat.calls)
		}
	})

	t.Run("nil_chat_falls_back", func(t *testing.T) {
		t.Parallel()
		q, changed := ContextualizeQuery(ctx, nil, "What about its latency?", prior)
		if changed || q != "What about its latency?" {
			t.Fatalf("got (%q, %v), want fallback", q, changed)
		}
	})

	t.Run("rewrites_followup_with_bounded_history", func(t *testing.T) {
		t.Parallel()
		chat := &fakeRewriteClient{reply: `Standalone query: "Raft consensus latency under network partitions"`}
		q, changed := ContextualizeQuery(ctx, chat, "What about its latency?", prior)
		if !changed || q != "Raft consensus latency under network partitions" {
			t.Fatalf("got (%q, %v), want rewritten query", q, changed)
		}
		if chat.calls != 1 {
			t.Fatalf("calls = %d, want 1", chat.calls)
		}
		if chat.lastReq.MaxTokens != rewriteMaxTokens {
			t.Fatalf("MaxTokens = %d, want %d", chat.lastReq.MaxTokens, rewriteMaxTokens)
		}
		if chat.lastReq.System != threadRewriteSystemPrompt {
			t.Fatalf("expected static system prompt")
		}
		userContent := chat.lastReq.Messages[0].Content
		if strings.Contains(userContent, "Turn 1 oldest") {
			t.Fatalf("expected only last 3 prior turns in prompt, got: %s", userContent)
		}
		if strings.Contains(userContent, strings.Repeat("a", maxPriorAnswerRunes+10)) {
			t.Fatalf("expected prior answer to be truncated to %d runes", maxPriorAnswerRunes)
		}
	})

	t.Run("error_falls_back", func(t *testing.T) {
		t.Parallel()
		chat := &fakeRewriteClient{err: errors.New("provider timeout")}
		q, changed := ContextualizeQuery(ctx, chat, "Why does it fail?", prior)
		if changed || q != "Why does it fail?" {
			t.Fatalf("got (%q, %v), want fallback on error", q, changed)
		}
	})

	t.Run("overlong_or_empty_falls_back", func(t *testing.T) {
		t.Parallel()
		chat := &fakeRewriteClient{reply: strings.Repeat("word ", 100)}
		q, changed := ContextualizeQuery(ctx, chat, "Why?", prior)
		if changed || q != "Why?" || utf8.RuneCountInString(chat.reply) <= maxRewrittenRunes {
			t.Fatalf("got (%q, %v), want fallback on overlong reply", q, changed)
		}

		emptyChat := &fakeRewriteClient{reply: "   \n  "}
		q, changed = ContextualizeQuery(ctx, emptyChat, "Why?", prior)
		if changed || q != "Why?" {
			t.Fatalf("got (%q, %v), want fallback on empty reply", q, changed)
		}
	})
}

func TestSuggestTagsForQuery(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		query string
		want  []string
	}{
		{"empty", "", []string{}},
		{"stopwords_only", "what is the and why", []string{}},
		{"simple_en", "Napoleon history 1812", []string{"napoleon", "history"}},
		{"compare_capped_at_3", "Compare PostgreSQL and DuckDB analytical query performance benchmarks", []string{"postgresql", "duckdb", "analytical"}},
		{"inline_tags_and_exclusions", "What is consensus? #distributed -#draft", []string{"consensus", "distributed"}},
		{"russian_query", "Сравни PostgreSQL и ClickHouse для аналитики данных", []string{"postgresql", "clickhouse", "аналитики"}},
		{"dedupes_terms", "Rust rust memory safety rust", []string{"rust", "memory", "safety"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := SuggestTagsForQuery(tc.query)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("SuggestTagsForQuery(%q) = %v, want %v", tc.query, got, tc.want)
			}
		})
	}
}

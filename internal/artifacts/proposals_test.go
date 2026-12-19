package artifacts

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
	"web-crawler/internal/answer"
	"web-crawler/internal/llm"
	"web-crawler/internal/vectorstore"
)

type countingChunks struct {
	rows  map[string][]vectorstore.Row
	calls int
	err   error
}

func (c *countingChunks) Chunks(_ context.Context, url string) ([]vectorstore.Row, error) {
	c.calls++
	if c.err != nil {
		return nil, c.err
	}

	return c.rows[url], nil
}

type countingChat struct {
	reply string
	err   error
	calls int
	got   llm.Request
}

func (c *countingChat) Model() string { return "qwen3:4b-instruct" }

func (c *countingChat) Stream(_ context.Context, req llm.Request, _ func(string) error) (llm.Response, error) {
	c.calls++
	c.got = req
	if c.err != nil {
		return llm.Response{}, c.err
	}

	return llm.Response{Text: c.reply}, nil
}

func seedArtifactVersion(store *memoryStore, v Version) string {
	id, _ := store.Create(context.Background(), "user-1", "lab-1", KindReport, v.Outline.Title, "req")
	_, _ = store.StartVersion(context.Background(), id, v)

	return id
}

func TestProposeUpdatesWithNoDriftSkipsChunksAndChat(t *testing.T) {
	store := newMemoryStore()
	id := seedArtifactVersion(store, Version{
		Status:   StatusDone,
		Outline:  Outline{Title: "Residual networks"},
		Sections: []Section{{Heading: "Blocks", State: StateDone, Claims: []answer.Claim{{Text: "A claim."}}}},
	})

	chunks := &countingChunks{}
	chat := &countingChat{reply: `{"items":[]}`}
	s := newService(store, &scripted{}, chat, &fakeLabs{}).WithChunks(chunks)

	report, err := s.ProposeUpdates(context.Background(), "user-1", id)
	if err != nil {
		t.Fatal(err)
	}

	if report.ArtifactID != id || report.Version != 1 || report.Proposals == nil || len(report.Proposals) != 0 || report.Model != "" {
		t.Errorf("report = %+v", report)
	}

	if chunks.calls != 0 || chat.calls != 0 {
		t.Errorf("chunks=%d chat=%d; want 0 calls when nothing drifted", chunks.calls, chat.calls)
	}
}

func TestProposeUpdatesUnknownArtifactReturnsNotFound(t *testing.T) {
	s := newService(newMemoryStore(), &scripted{}, &countingChat{}, &fakeLabs{})

	if _, err := s.ProposeUpdates(context.Background(), "user-1", "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v; want ErrNotFound", err)
	}
}

func TestProposeUpdatesGoneSourceIsDeterministicWithoutChat(t *testing.T) {
	changed := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	store := newMemoryStore()
	id := seedArtifactVersion(store, Version{
		Status:  StatusDone,
		Outline: Outline{Title: "Residual networks"},
		Sources: []Source{{N: 1, URL: paper, Title: "Deep Residual Learning"}},
		Sections: []Section{{
			Heading: "Depth",
			State:   StateDone,
			Claims:  []answer.Claim{{Text: "ResNet-152 reached 3.57% error.", Quote: "3.57% error", Cites: []int{1}, Verdict: answer.Supported}},
		}},
		Drift: []Drift{{Section: 0, Claim: 0, URL: paper, Gone: true, ChangedAt: &changed}},
	})

	chunks := &countingChunks{}
	chat := &countingChat{reply: `{"items":[]}`}
	s := newService(store, &scripted{}, chat, &fakeLabs{}).WithChunks(chunks)

	report, err := s.ProposeUpdates(context.Background(), "user-1", id)
	if err != nil {
		t.Fatal(err)
	}

	if chat.calls != 0 || chunks.calls != 0 {
		t.Errorf("chunks=%d chat=%d; want 0 for gone sources", chunks.calls, chat.calls)
	}

	if len(report.Proposals) != 1 || report.Model != "" {
		t.Fatalf("report = %+v", report)
	}

	p := report.Proposals[0]
	if p.Section != 1 || p.SectionHeading != "Depth" || p.Claim != 0 || !p.Gone ||
		p.Status != ProposalRemoved || p.SourceTitle != "Deep Residual Learning" ||
		p.ChangedAt == nil || !p.ChangedAt.Equal(changed) || !strings.Contains(p.Suggestion, "no longer in the index") {
		t.Errorf("proposal = %+v", p)
	}
}

func TestProposeUpdatesSelectsBestExcerptEnglishAndCyrillicAndParsesChat(t *testing.T) {
	const ruURL = "https://example.ru/resnet"

	changed := time.Date(2026, 12, 12, 9, 30, 0, 0, time.UTC)
	store := newMemoryStore()
	id := seedArtifactVersion(store, Version{
		Status:  StatusDone,
		Outline: Outline{Title: "Benchmarks"},
		Sources: []Source{
			{N: 1, URL: paper, Title: "Deep Residual Learning"},
			{N: 2, URL: ruURL, Title: "Остаточные сети"},
		},
		Sections: []Section{
			{
				Heading: "Accuracy",
				State:   StateDone,
				Claims: []answer.Claim{{
					Text:    "ResNet-152 achieved 3.57% top-5 error on ImageNet.",
					Quote:   "3.57% top-5 error on the ImageNet test set",
					Cites:   []int{1},
					Verdict: answer.Supported,
				}},
			},
			{
				Heading: "Деградация",
				State:   StateDone,
				Claims: []answer.Claim{{
					Text:    "Глубокие сети страдают от проблемы деградации точности при обучении.",
					Quote:   "проблемы деградации точности при обучении",
					Cites:   []int{2},
					Verdict: answer.Supported,
				}},
			},
		},
		Drift: []Drift{
			{Section: 0, Claim: 0, URL: paper, ChangedAt: &changed},
			{Section: 1, Claim: 0, URL: ruURL, ChangedAt: &changed},
		},
	})

	chunks := &countingChunks{rows: map[string][]vectorstore.Row{
		paper: {
			{URL: paper, Ordinal: 0, Text: "Introduction and related work on visual recognition and object detection."},
			{URL: paper, Ordinal: 1, Text: "Updated results: ResNet-152 now achieves 3.21% top-5 error on the ImageNet validation set after revised preprocessing."},
			{URL: paper, Ordinal: 2, Text: "Acknowledgements and references."},
		},
		ruURL: {
			{URL: ruURL, Ordinal: 0, Text: "Краткое введение в свёрточные архитектуры и историю компьютерного зрения."},
			{URL: ruURL, Ordinal: 1, Text: "В обновлённой версии отмечается, что проблемы деградации точности при обучении сглаживаются нормализацией."},
		},
	}}

	chat := &countingChat{reply: "```json\n" + `{
		"items": [
			{"id": 1, "status": "updated", "suggestion": "Update the top-5 error figure from 3.57% to 3.21% on the ImageNet validation set."},
			{"id": 2, "status": "unchanged", "suggestion": "Смысл утверждения сохранился; уточните роль нормализации при переписывании."}
		]
	}` + "\n```"}

	s := newService(store, &scripted{}, chat, &fakeLabs{}).WithChunks(chunks)

	report, err := s.ProposeUpdates(context.Background(), "user-1", id)
	if err != nil {
		t.Fatal(err)
	}

	if chat.calls != 1 || chunks.calls != 2 {
		t.Fatalf("chunks=%d chat=%d", chunks.calls, chat.calls)
	}

	if !chat.got.JSON || chat.got.Temperature == nil || *chat.got.Temperature != 0 {
		t.Errorf("chat req = %+v; want JSON mode and temperature 0", chat.got)
	}

	if !strings.Contains(strings.ToLower(chat.got.System), "untrusted") {
		t.Errorf("system prompt must mark excerpts as untrusted: %q", chat.got.System)
	}

	if report.Model != "qwen3:4b-instruct" || len(report.Proposals) != 2 {
		t.Fatalf("report = %+v", report)
	}

	p0 := report.Proposals[0]
	if p0.Section != 1 || p0.Status != ProposalUpdated ||
		!strings.Contains(p0.CurrentExcerpt, "3.21% top-5 error") ||
		!strings.Contains(p0.Suggestion, "3.21%") {
		t.Errorf("p0 = %+v", p0)
	}

	p1 := report.Proposals[1]
	if p1.Section != 2 || p1.Status != ProposalUnchanged ||
		!strings.Contains(p1.CurrentExcerpt, "деградации точности") ||
		!strings.Contains(p1.Suggestion, "нормализации") {
		t.Errorf("p1 = %+v", p1)
	}
}

func TestProposeUpdatesFallbackWhenChatNilOrMalformedJSON(t *testing.T) {
	store := newMemoryStore()
	id := seedArtifactVersion(store, Version{
		Status:  StatusDone,
		Outline: Outline{Title: "T"},
		Sources: []Source{{N: 1, URL: paper, Title: "Paper"}},
		Sections: []Section{{
			Heading: "S1",
			State:   StateDone,
			Claims:  []answer.Claim{{Text: "ResNet-152 reached 3.57% error.", Quote: "3.57% error", Cites: []int{1}, Verdict: answer.Supported}},
		}},
		Drift: []Drift{{Section: 0, Claim: 0, URL: paper}},
	})

	chunks := &countingChunks{rows: map[string][]vectorstore.Row{
		paper: {{URL: paper, Ordinal: 0, Text: "ResNet-152 reached 3.21% error in the revised benchmark."}},
	}}

	// Without a chat model: falls back to "review" with the current excerpt preserved.
	sNoChat := newService(store, &scripted{}, nil, &fakeLabs{}).WithChunks(chunks)

	report, err := sNoChat.ProposeUpdates(context.Background(), "user-1", id)
	if err != nil {
		t.Fatal(err)
	}

	if report.Model != "" || len(report.Proposals) != 1 || report.Proposals[0].Status != ProposalReview ||
		!strings.Contains(report.Proposals[0].CurrentExcerpt, "3.21%") || report.Proposals[0].Suggestion == "" {
		t.Errorf("nil chat fallback = %+v", report)
	}

	// With malformed JSON from chat: also falls back cleanly to "review".
	badChat := &countingChat{reply: "not valid json at all"}
	sBad := newService(store, &scripted{}, badChat, &fakeLabs{}).WithChunks(chunks)

	report, err = sBad.ProposeUpdates(context.Background(), "user-1", id)
	if err != nil {
		t.Fatal(err)
	}

	if report.Model != "" || len(report.Proposals) != 1 || report.Proposals[0].Status != ProposalReview ||
		report.Proposals[0].Suggestion == "" {
		t.Errorf("malformed json fallback = %+v", report)
	}

	// DeadlineExceeded propagates so the HTTP layer can map it to 504.
	timeoutChat := &countingChat{err: context.DeadlineExceeded}
	sTimeout := newService(store, &scripted{}, timeoutChat, &fakeLabs{}).WithChunks(chunks)

	if _, err := sTimeout.ProposeUpdates(context.Background(), "user-1", id); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("timeout err = %v; want DeadlineExceeded", err)
	}
}

func TestProposeUpdatesDeduplicatesBoundsChecksAndCapsAtLimit(t *testing.T) {
	claims := make([]answer.Claim, 15)
	drift := make([]Drift, 0, 20)

	// Out-of-bounds entries must be ignored safely.
	drift = append(drift, Drift{Section: -1, Claim: 0, URL: paper}, Drift{Section: 3, Claim: 0, URL: paper}, Drift{Section: 0, Claim: 99, URL: paper})

	for i := range claims {
		claims[i] = answer.Claim{Text: "Claim text", Cites: []int{1}, Verdict: answer.Supported}
		drift = append(drift, Drift{Section: 0, Claim: i, URL: paper, Gone: true})
	}

	// Duplicate entry for (0, 0, paper).
	drift = append(drift, Drift{Section: 0, Claim: 0, URL: paper, Gone: true})

	store := newMemoryStore()
	id := seedArtifactVersion(store, Version{
		Status:   StatusDone,
		Outline:  Outline{Title: "Cap"},
		Sections: []Section{{Heading: "One", State: StateDone, Claims: claims}},
		Drift:    drift,
	})

	s := newService(store, &scripted{}, nil, &fakeLabs{})

	report, err := s.ProposeUpdates(context.Background(), "user-1", id)
	if err != nil {
		t.Fatal(err)
	}

	if len(report.Proposals) != maxProposals {
		t.Errorf("got %d proposals; want cap %d", len(report.Proposals), maxProposals)
	}
}

func TestBestExcerptCapsLengthAndPrefersMatchingSentenceInLongChunk(t *testing.T) {
	longPrefix := strings.Repeat("Unrelated background sentence about general history. ", 15)
	target := "The latest evaluation shows ResNet-152 drops top-5 error to 3.21% on ImageNet."
	longSuffix := strings.Repeat(" Additional closing remarks without benchmarks.", 10)

	rows := []vectorstore.Row{{Ordinal: 0, Text: longPrefix + target + longSuffix}}
	got := bestExcerpt(rows, "ResNet-152 achieved 3.57% top-5 error on ImageNet.", "3.57% top-5 error", maxExcerptRunes)

	if !strings.Contains(got, "3.21% on ImageNet") {
		t.Errorf("excerpt missed matching sentence: %q", got)
	}

	if n := utf8.RuneCountInString(got); n > maxExcerptRunes {
		t.Errorf("excerpt length = %d runes; want <= %d", n, maxExcerptRunes)
	}
}

package artifacts

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/answer"

	"go.uber.org/zap"
)

const testUpload = "https://uploads.arachne.invalid/0123456789abcdef0123456789abcdef01234567"

func exported() Version {
	published := time.Date(2015, 12, 10, 0, 0, 0, 0, time.UTC)

	return Version{
		Number: 1,
		Status: StatusDone,
		Sections: []Section{
			{
				Heading: "Depth",
				State:   StateDone,
				Text: "Deeper plain networks train worse [1]. Residual blocks fix it [1][2]. " +
					"My notes agree on this [3]. Nobody doubts it at all [2].",
				Claims: []answer.Claim{
					{Text: "Deeper plain networks train worse.", Cites: []int{1}, Verdict: answer.Supported, Quote: "plain networks, deeper ones, train worse"},
					{Text: "Residual blocks fix it.", Cites: []int{1, 2}, Verdict: answer.Partly, Quote: "residual blocks fix"},
					{Text: "My notes agree on this.", Cites: []int{3}, Verdict: answer.Supported, Quote: "notes agree"},
					{Text: "Nobody doubts it at all.", Cites: []int{2}, Verdict: answer.Unsupported},
				},
			},
			{
				Heading: "Use",
				State:   StateDone,
				Text:    "- Остаточные сети обучаются легче [2].\n- A claim with no quote [1].",
				Claims: []answer.Claim{
					{Text: "Остаточные сети обучаются легче.", Cites: []int{2}, Verdict: answer.Supported, Quote: "Остаточные сети"},
					{Text: "A claim with no quote.", Cites: []int{1}, Verdict: answer.Partly},
				},
			},
		},
		Sources: []Source{
			{N: 1, URL: "https://arxiv.org/abs/1512.03385", Title: "Deep Residual Learning", Published: &published},
			{N: 2, URL: "https://d2l.ai/resnet.html", Title: "ResNet"},
			{N: 3, URL: testUpload, Title: "notes.md"},
		},
	}
}

func TestExportedMarkdownLinksEachQuoteToItsPage(t *testing.T) {
	a := Artifact{Kind: KindReport, Title: "Residual networks"}
	out := ExportMarkdown(a, exported())

	for _, want := range []string{
		"## Depth\n\nDeeper plain networks train worse [1]. [1↗][q1] Residual blocks fix it [1][2]. [1↗][q2] [2↗][q3] " +
			"My notes agree on this [3]. Nobody doubts it at all [2].\n\n",
		"[q1]: <https://arxiv.org/abs/1512.03385#:~:text=plain%20networks%2C%20deeper%20ones%2C%20train%20worse>\n" +
			"[q2]: <https://arxiv.org/abs/1512.03385#:~:text=residual%20blocks%20fix>\n" +
			"[q3]: <https://d2l.ai/resnet.html#:~:text=residual%20blocks%20fix>\n\n## Use",
		"- Остаточные сети обучаются легче [2]. [2↗][q4]\n- A claim with no quote [1].\n\n[q4]: <https://d2l.ai/resnet.html#:~:text=",
		"1. [Deep Residual Learning](<https://arxiv.org/abs/1512.03385>), published 2015-12-10\n2. [ResNet](<https://d2l.ai/resnet.html>)\n",
		"- Nobody doubts it at all. (unsupported)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}

	if strings.Contains(out, "[3↗]") || strings.Count(out, "↗]") != 4 {
		t.Errorf("a link to an upload, or to a claim with no quote:\n%s", out)
	}

	if plain := Markdown(a, exported()); strings.Contains(plain, "↗") || strings.Contains(plain, "[q1]:") {
		t.Errorf("the kept Markdown has quote links:\n%s", plain)
	}

	v := exported()
	v.Sections[0].Claims = v.Sections[0].Claims[:2]

	if out := ExportMarkdown(a, v); strings.Contains(out, "[1↗][q1]") {
		t.Errorf("claims that are not the text's own got links:\n%s", out)
	}
}

func TestBibTeXHasAnEntryPerSource(t *testing.T) {
	published := time.Date(2015, 12, 10, 0, 0, 0, 0, time.UTC)
	fetched := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)

	out := BibTeX(Version{Sources: []Source{
		{N: 1, URL: "https://arxiv.org/abs/1512.03385", Title: "The Deep Residual Learning: 100% & {more} #1 ~ ^ \\ $x_i$",
			Published: &published, Fetched: &fetched},
		{N: 2, URL: "https://www.arxiv.org/abs/1603.05027", Title: "Deep networks", Published: &published},
		{N: 3, URL: "https://habr.com/ru/articles/1/", Title: "Остаточные сети"},
		{N: 4, URL: testUpload, Title: "notes.md"},
		{N: 5, URL: "https://en.wikipedia.org/wiki/Residual_neural_network?a={b}", Title: ""},
	}})

	want := `@online{arxiv2015deep,
  title = {The Deep Residual Learning: 100\% \& \{more\} \#1 \textasciitilde{} \textasciicircum{} \textbackslash{} \$x\_i\$},
  url = {https://arxiv.org/abs/1512.03385},
  urldate = {2026-11-30},
  year = {2015},
  date = {2015-12-10},
}

@online{arxiv2015deepb,
  title = {Deep networks},
  url = {https://www.arxiv.org/abs/1603.05027},
  year = {2015},
  date = {2015-12-10},
}

@online{habr,
  title = {Остаточные сети},
  url = {https://habr.com/ru/articles/1/},
}

@online{uploadnotesmd,
  title = {notes.md},
  note = {uploaded file},
}

@online{wikipedia,
  title = {https://en.wikipedia.org/wiki/Residual\_neural\_network?a=\{b\}},
  url = {https://en.wikipedia.org/wiki/Residual_neural_network?a=%7Bb%7D},
}
`
	if out != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}

	used := map[string]bool{}
	for _, want := range []string{"k", "kb", "kc"} {
		if got := uniqueKey("k", used); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

type fakeDates struct {
	published, fetched map[string]time.Time
	err                error
}

func (f fakeDates) Published(context.Context, []string) (map[string]time.Time, error) {
	return f.published, f.err
}

func (f fakeDates) Fetched(context.Context, []string) (map[string]time.Time, error) {
	return f.fetched, f.err
}

func TestAnExportIsDatedAndKeepsNothing(t *testing.T) {
	store := newMemoryStore()
	id, _ := store.Create(context.Background(), "user-1", "lab-1", KindReport, "Residual networks", "r")

	v := exported()
	v.Sources[0].Published = nil

	if _, err := store.StartVersion(context.Background(), id, v); err != nil {
		t.Fatal(err)
	}

	published := time.Date(2015, 12, 10, 0, 0, 0, 0, time.UTC)
	fetched := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)

	s := NewService(zap.NewNop().Sugar(), store, &fakeLabs{}, nil, nil, Config{}).ShowsDates(fakeDates{
		published: map[string]time.Time{"https://arxiv.org/abs/1512.03385": published},
		fetched:   map[string]time.Time{"https://arxiv.org/abs/1512.03385": fetched, "https://d2l.ai/resnet.html": fetched},
	})

	a, got, err := s.Export(context.Background(), "user-1", id, 0)
	if err != nil {
		t.Fatal(err)
	}

	if a.Title != "Residual networks" || got.Sources[0].Published == nil || !got.Sources[0].Fetched.Equal(fetched) ||
		got.Sources[1].Published != nil || got.Sources[1].Fetched == nil || got.Sources[2].Fetched != nil {
		t.Errorf("sources %+v", got.Sources)
	}

	if !strings.Contains(got.Markdown, "# Residual networks\n") || !strings.Contains(got.Markdown, "[1↗][q1]") ||
		!strings.Contains(got.Markdown, "published 2015-12-10") {
		t.Errorf("markdown:\n%s", got.Markdown)
	}

	if kept, _ := store.Version(context.Background(), "user-1", id, 1); kept.Sources[0].Published != nil || kept.Sources[0].Fetched != nil {
		t.Errorf("the export's dates were kept: %+v", kept.Sources)
	}

	undated := NewService(zap.NewNop().Sugar(), store, &fakeLabs{}, nil, nil, Config{})
	failing := NewService(zap.NewNop().Sugar(), store, &fakeLabs{}, nil, nil, Config{}).ShowsDates(fakeDates{err: errors.New("down")})

	for _, s := range []*Service{undated, failing} {
		if _, got, err := s.Export(context.Background(), "user-1", id, 0); err != nil || got.Sources[0].Published != nil ||
			!strings.Contains(got.Markdown, "[1↗][q1]") {
			t.Errorf("without dates: %v, %+v", err, got.Sources)
		}
	}

	if _, _, err := s.Export(context.Background(), "user-1", "artifact-9", 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("no such artifact: %v", err)
	}
}

func TestAVersionBeingBuiltExportsNoMarkdownYet(t *testing.T) {
	store := newMemoryStore()
	id, _ := store.Create(context.Background(), "user-1", "lab-1", KindReport, "Residual networks", "r")

	v := exported()
	v.Status = StatusRunning

	if _, err := store.StartVersion(context.Background(), id, v); err != nil {
		t.Fatal(err)
	}

	_, got, err := NewService(zap.NewNop().Sugar(), store, &fakeLabs{}, nil, nil, Config{}).Export(context.Background(), "user-1", id, 0)
	if err != nil || got.Markdown != "" || len(got.Sources) != 3 {
		t.Errorf("%v, markdown %q", err, got.Markdown)
	}
}

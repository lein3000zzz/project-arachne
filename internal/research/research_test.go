package research

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"web-crawler/internal/copies"
	"web-crawler/internal/events"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/openalex"
	"web-crawler/internal/websearch"

	"go.uber.org/zap"
)

// idOf is the ID a test calls n: IDs sort as their numbers do, as the
// database's do in the order they were made.
func idOf(n int) string { return fmt.Sprintf("id-%03d", n) }

func numOf(id string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "id-"))
	return n
}

// memStore keeps research in memory, deduplicating works as the database does.
type memStore struct {
	mu        sync.Mutex
	runs      map[string]*Run
	subtopics []Subtopic
	works     []*Work
	links     []Link
	refs      map[string][]Reference
	startErr  error
	// How reading a site's works goes; read works of other sites are in.
	readAs map[string]string
	// How reading a site's works goes after a rendered retry.
	readAsRendered map[string]string
}

func newMemStore() *memStore {
	return &memStore{runs: map[string]*Run{}, refs: map[string][]Reference{}}
}

func (m *memStore) StartRun(_ context.Context, labID, request string, budget Budget, focus Focus, model string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.startErr != nil {
		return "", m.startErr
	}

	id := idOf(len(m.runs) + 1)
	m.runs[id] = &Run{ID: id, LabID: labID, Request: request, Budget: budget, Focus: focus, Status: StatusRunning, Model: model, Rounds: []Round{}}

	return id, nil
}

func (m *memStore) SaveRounds(_ context.Context, id string, rounds []Round) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.runs[id].Rounds = slices.Clone(rounds)

	return nil
}

func (m *memStore) FinishRun(_ context.Context, id, status, stopped, errText string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	r := m.runs[id]
	r.Status, r.Stopped, r.Error = status, stopped, errText

	return nil
}

func (m *memStore) Run(_ context.Context, id string) (Run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return *m.runs[id], nil
}

func (m *memStore) LatestRun(_ context.Context, _ string) (Run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if len(m.runs) == 0 {
		return Run{}, ErrNotFound
	}

	return *m.runs[idOf(len(m.runs))], nil
}

func (m *memStore) Interrupt(context.Context) (int64, error) { return 0, nil }

func (m *memStore) Subtopics(context.Context, string) ([]Subtopic, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.subtopics), nil
}

func (m *memStore) AddSubtopics(_ context.Context, _ string, subs []Subtopic) ([]Subtopic, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, sub := range subs {
		sub.ID = idOf(len(m.subtopics) + 1)
		m.subtopics = append(m.subtopics, sub)
	}

	return slices.Clone(m.subtopics), nil
}

func (m *memStore) RenameSubtopic(_ context.Context, _, id, name, focus string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for i := range m.subtopics {
		if m.subtopics[i].ID == id {
			m.subtopics[i].Name, m.subtopics[i].Focus = name, focus
			return nil
		}
	}

	return ErrSubtopicNotFound
}

func (m *memStore) MergeSubtopics(_ context.Context, _, from, into string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, w := range m.works {
		if w.SubtopicID == from {
			w.SubtopicID = into
		}
	}

	m.subtopics = slices.DeleteFunc(m.subtopics, func(sub Subtopic) bool { return sub.ID == from })

	return nil
}

func (m *memStore) Find(_ context.Context, _, runID string, w Work, f Find) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	f.Run = runID

	for _, have := range m.works {
		if have.URL == w.URL || (w.DOI != "" && have.DOI == w.DOI) || (w.OpenAlexID != "" && have.OpenAlexID == w.OpenAlexID) {
			if have.Title == "" {
				have.Title = w.Title
			}

			if have.DOI == "" {
				have.DOI = w.DOI
			}

			if have.OpenAlexID == "" {
				have.OpenAlexID = w.OpenAlexID
			}

			for _, alt := range w.AltURLs {
				if alt != "" && alt != have.URL && !slices.Contains(have.AltURLs, alt) {
					have.AltURLs = append(have.AltURLs, alt)
				}
			}

			if !slices.Contains(have.Finds, f) {
				have.Finds = append(have.Finds, f)
			}

			return have.ID, false, nil
		}
	}

	if w.Verdict == "" {
		w.Verdict = VerdictPending
	}

	w.ID = idOf(len(m.works) + 1)
	w.AltURLs = slices.Clone(w.AltURLs)
	w.Finds = []Find{f}
	m.works = append(m.works, &w)

	return w.ID, true, nil
}

func (m *memStore) Works(context.Context, string) ([]Work, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := make([]Work, len(m.works))
	for i, w := range m.works {
		out[i] = *w
		out[i].AltURLs = slices.Clone(w.AltURLs)
		out[i].Finds = slices.Clone(w.Finds)

		if w.SourceID != "" {
			out[i].Read = ReadIn
			if w.RenderedRetry {
				if state, ok := m.readAsRendered[siteOf(w.URL)]; ok {
					out[i].Read = state
					continue
				}
			}
			if state, ok := m.readAs[siteOf(w.URL)]; ok {
				out[i].Read = state
			}
		}
	}

	return out, nil
}

func (m *memStore) work(id string) *Work { return m.works[numOf(id)-1] }

func (m *memStore) Judge(_ context.Context, id, verdict, reason, subtopicID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if w := m.work(id); !w.ByUser {
		w.Verdict, w.Reason = verdict, reason
		if subtopicID != "" {
			w.SubtopicID = subtopicID
		}
	}

	return nil
}

func (m *memStore) SetVerdict(_ context.Context, _, id, verdict, subtopicID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if n := numOf(id); n < 1 || n > len(m.works) {
		return ErrWorkNotFound
	}

	w := m.work(id)
	w.Verdict, w.ByUser = verdict, true

	if subtopicID != "" {
		w.SubtopicID = subtopicID
	}

	return nil
}

func (m *memStore) SetSource(_ context.Context, id, sourceID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.work(id).SourceID = sourceID

	return nil
}

func (m *memStore) TryNextAltURL(_ context.Context, id string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	w := m.work(id)
	for len(w.AltURLs) > 0 {
		cand := w.AltURLs[0]
		w.AltURLs = w.AltURLs[1:]

		if cand == "" || cand == w.URL || hostOf(cand) == "openalex.org" {
			continue
		}

		taken := false
		for _, other := range m.works {
			if other.ID != w.ID && other.URL == cand {
				taken = true
				break
			}
		}
		if taken {
			continue
		}

		w.URL = cand
		w.SourceID = ""
		w.RenderedRetry = false
		return cand, true, nil
	}

	w.AltURLs = nil
	return "", false, nil
}

func (m *memStore) MarkRenderedRetry(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.work(id).RenderedRetry = true
	return nil
}

func (m *memStore) Expanded(_ context.Context, id string, references, citing bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	w := m.work(id)
	w.ReferencesDone, w.CitingDone = w.ReferencesDone || references, w.CitingDone || citing

	return nil
}

func (m *memStore) Link(_ context.Context, _ string, l Link) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !slices.Contains(m.links, l) {
		m.links = append(m.links, l)
	}

	return nil
}

func (m *memStore) Links(context.Context, string) ([]Link, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.links), nil
}

func (m *memStore) ReferencesOf(_ context.Context, ids []string) ([]Reference, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var out []Reference
	for _, id := range ids {
		out = append(out, m.refs[id]...)
	}

	return out, nil
}

// byURL finds a work as a test names it.
func (m *memStore) byURL(u string) *Work {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, w := range m.works {
		if w.URL == u {
			c := *w
			return &c
		}
	}

	return nil
}

type fakeLabs struct {
	mu           sync.Mutex
	lab          labs.Detail
	read         []string
	readRendered []string
	limit        int
	getErr       error
}

func (f *fakeLabs) Get(context.Context, string, string) (labs.Detail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.lab, f.getErr
}

func (f *fakeLabs) AddResearched(_ context.Context, _, _ string, r labs.Researched) (labs.Source, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.limit > 0 && len(f.read) >= f.limit {
		return labs.Source{}, fmt.Errorf("%w: %w: full", labs.ErrInvalid, labs.ErrFull)
	}

	f.read = append(f.read, r.URL)
	if r.Render {
		f.readRendered = append(f.readRendered, r.URL)
	}

	return labs.Source{ID: idOf(100 + len(f.read)), URL: r.URL, Kind: labs.KindResearch}, nil
}

type fakeSearch struct {
	mu      sync.Mutex
	results map[string][]websearch.Result
	asked   []string
}

func (f *fakeSearch) Search(_ context.Context, query string, _ []string) (websearch.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.asked = append(f.asked, query)

	return websearch.Response{Results: f.results[query]}, nil
}

type fakeScholar struct {
	search  map[string][]openalex.Work
	citing  map[string][]openalex.Work
	catalog map[string]openalex.Work
	dois    map[string]openalex.Work
}

func (f *fakeScholar) Search(_ context.Context, query string, _ int) ([]openalex.Work, error) {
	return f.search[query], nil
}

func (f *fakeScholar) Citing(_ context.Context, id string, _ int) ([]openalex.Work, error) {
	return f.citing[id], nil
}

func (f *fakeScholar) Works(_ context.Context, ids []string) ([]openalex.Work, error) {
	var out []openalex.Work
	for _, id := range ids {
		if w, ok := f.catalog[id]; ok {
			out = append(out, w)
		}
	}

	return out, nil
}

func (f *fakeScholar) ByDOI(_ context.Context, doi string) (*openalex.Work, error) {
	if w, ok := f.dois[doi]; ok {
		return &w, nil
	}

	return nil, nil
}

// model answers each kind of question research asks: a plan, queries, and
// verdicts - every work kept but those titled as junk.
type model struct {
	mu         sync.Mutex
	plan       string
	queries    string
	queriesSeq []string
	queryCalls int
	judged     int
}

var workLine = regexp.MustCompile(`(?m)^(\d+)\. \[[^\]]*\] (.*)$`)

func (m *model) Stream(_ context.Context, req llm.Request, _ func(string) error) (llm.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	switch req.System {
	case planPrompt:
		return llm.Response{Text: m.plan}, nil
	case queriesPrompt:
		if len(m.queriesSeq) > 0 {
			idx := m.queryCalls
			m.queryCalls++
			if idx < len(m.queriesSeq) {
				return llm.Response{Text: m.queriesSeq[idx]}, nil
			}
			return llm.Response{Text: `{}`}, nil
		}
		return llm.Response{Text: m.queries}, nil
	}

	var parts []string

	for _, line := range workLine.FindAllStringSubmatch(req.Messages[0].Content, -1) {
		m.judged++

		verdict := "keep"
		if strings.Contains(line[2], "Junk") {
			verdict = "drop"
		}

		parts = append(parts, fmt.Sprintf(`{"n": %s, "verdict": %q, "subtopic": 1, "reason": "about it"}`, line[1], verdict))
	}

	return llm.Response{Text: `{"works": [` + strings.Join(parts, ",") + `]}`}, nil
}

func (m *model) Model() string { return "small" }

func ptr(n int) *int { return &n }

func testConfig() Config {
	return Config{
		Budget: Budget{Found: 300, Read: 50}, MaxBudget: Budget{Found: 1000, Read: 200}, Rounds: 3, JudgeBatch: 10,
		SearchResults: 10, PaperResults: 25, PerWork: 30, MaxTokens: 500, RoundWait: time.Second, Timeout: 10 * time.Second,
		Poll: 5 * time.Millisecond, Documents: true,
	}
}

func waitDone(t *testing.T, store *memStore, id string) Run {
	t.Helper()

	for range 500 {
		if r, _ := store.Run(context.Background(), id); r.Status != StatusRunning {
			return r
		}

		time.Sleep(5 * time.Millisecond)
	}

	t.Fatal("the run did not end")

	return Run{}
}

const resnetPlan = `{"subtopics": [{"name": "Residual blocks", "focus": "what a residual block computes", "queries": ["residual networks"]},
	{"name": "Skip connections", "focus": "shortcut connections in deep networks", "queries": ["skip connections"]}]}`

func TestARunFindsThroughEveryChannelAndReadsWhatItKeeps(t *testing.T) {
	store := newMemStore()
	lab := &fakeLabs{lab: labs.Detail{Lab: labs.Lab{ID: idOf(3), Name: "ResNets", Topic: "deep residual learning", Engines: []string{"brave"}},
		Sources: []labs.SourceStatus{{Source: labs.Source{ID: idOf(7), Kind: labs.KindLink, URL: "https://arxiv.org/abs/1512.03385"}}}}}

	search := &fakeSearch{results: map[string][]websearch.Result{
		"residual networks": {
			{URL: "https://d2l.ai/chapter_convolutional-modern/resnet.html", Title: "ResNet - Dive into Deep Learning", Snippet: "residual blocks"},
			{URL: "https://shop.example.com/deals", Title: "Junk deals on GPUs"},
			{URL: "https://example.com/logo.png", Title: "a picture"},
		},
	}}

	resnet := openalex.Work{ID: "W1", DOI: "10.1109/cvpr.2016.90", Title: "Deep Residual Learning", Year: 2016, Venue: "CVPR",
		PDFURL: "https://arxiv.org/pdf/1512.03385", LandingURL: "https://doi.org/10.1109/cvpr.2016.90", References: []string{"W2", "W3"}}
	scholar := &fakeScholar{
		dois:    map[string]openalex.Work{"10.48550/arxiv.1512.03385": resnet},
		catalog: map[string]openalex.Work{"W1": resnet, "W2": {ID: "W2", Title: "Highway Networks", PDFURL: "https://arxiv.org/pdf/1505.00387"}, "W3": {ID: "W3", Title: "Junk erratum", Type: "erratum"}},
		citing:  map[string][]openalex.Work{"W1": {{ID: "W4", Title: "Densely Connected Networks", LandingURL: "https://openreview.net/densenet"}}},
		search:  map[string][]openalex.Work{"skip connections": {{ID: "W5", Title: "Identity Mappings in Deep Residual Networks", LandingURL: "https://link.example.org/identity"}}},
	}

	chat := &model{plan: resnetPlan, queries: `{"queries": [{"subtopic": 2, "query": "resnet variants"}]}`}
	s := NewService(zap.NewNop().Sugar(), store, lab, search, scholar, chat, testConfig())

	run, err := s.Start(context.Background(), idOf(1), idOf(3), Ask{})
	if err != nil {
		t.Fatal(err)
	}

	run = waitDone(t, store, run.ID)
	if run.Status != StatusDone || run.Stopped != StopSaturated || len(run.Rounds) < 2 || run.Budget != (Budget{Found: 300, Read: 50}) {
		t.Fatalf("run %+v", run)
	}

	seed := store.byURL("https://arxiv.org/abs/1512.03385")
	if seed == nil || seed.OpenAlexID != "W1" || seed.SourceID != idOf(7) || seed.Verdict != VerdictKeep {
		t.Fatalf("the seed kept its source and learned its OpenAlex ID: %+v", seed)
	}

	for u, want := range map[string]string{
		"https://d2l.ai/chapter_convolutional-modern/resnet.html": ChannelSearch,
		"https://arxiv.org/pdf/1505.00387":                        ChannelReference,
		"https://openreview.net/densenet":                         ChannelCiting,
		"https://link.example.org/identity":                       ChannelSearch,
	} {
		w := store.byURL(u)
		if w == nil || w.Finds[0].Channel != want || w.Verdict != VerdictKeep || w.SourceID == "" {
			t.Errorf("%s: %+v, want found by %s, kept and read", u, w, want)
		}
	}

	if w := store.byURL("https://shop.example.com/deals"); w == nil || w.Verdict != VerdictDrop || w.Reason == "" || w.SourceID != "" {
		t.Errorf("junk is dropped with a reason, and kept on the map: %+v", w)
	}

	if store.byURL("https://example.com/logo.png") != nil || store.byURL("https://openalex.org/W3") != nil {
		t.Error("a picture and an erratum are not works")
	}

	highway, densenet := store.byURL("https://arxiv.org/pdf/1505.00387"), store.byURL("https://openreview.net/densenet")
	if !slices.Contains(store.links, Link{From: seed.ID, To: highway.ID}) || !slices.Contains(store.links, Link{From: densenet.ID, To: seed.ID}) {
		t.Errorf("citations are the map's lines: %+v", store.links)
	}

	if !slices.Contains(search.asked, "resnet variants") {
		t.Errorf("a later round searches what the model wrote: %v", search.asked)
	}

	m, err := s.Map(context.Background(), idOf(1), idOf(3))
	if err != nil || m.Run == nil || len(m.Subtopics) != 2 || m.Coverage.Kept != 5 || m.Coverage.Dropped != 1 || m.Coverage.Estimate != nil {
		t.Errorf("map: %+v, %v", m.Coverage, err)
	}
}

func TestAPreprintAndItsPublishedVersionAreOneWork(t *testing.T) {
	store := newMemStore()
	lab := &fakeLabs{lab: labs.Detail{Lab: labs.Lab{ID: idOf(3), Name: "ResNets", Engines: []string{"brave"}}}}

	paper := openalex.Work{ID: "W1", DOI: "10.1109/cvpr.2016.90", Title: "Deep Residual Learning", PDFURL: "https://arxiv.org/pdf/1512.03385"}
	search := &fakeSearch{results: map[string][]websearch.Result{"resnet": {{URL: "https://arxiv.org/abs/1512.03385v3", Title: "[1512.03385] Deep Residual Learning"}}}}
	scholar := &fakeScholar{search: map[string][]openalex.Work{"resnet": {paper}}, dois: map[string]openalex.Work{"10.48550/arxiv.1512.03385": paper}}

	chat := &model{plan: `{"subtopics": [{"name": "A", "focus": "a", "queries": ["resnet"]}, {"name": "B", "focus": "b", "queries": []}]}`, queries: `{}`}
	s := NewService(zap.NewNop().Sugar(), store, lab, search, scholar, chat, testConfig())

	run, _ := s.Start(context.Background(), idOf(1), idOf(3), Ask{Found: ptr(10), Read: ptr(0)})
	waitDone(t, store, run.ID)

	works, _ := store.Works(context.Background(), idOf(3))
	if len(works) != 1 || works[0].OpenAlexID != "W1" || len(works[0].Finds) != 1 {
		t.Errorf("works %+v", works)
	}
}

func TestTheBudgetStopsJudgingAndLeavesTheRestPending(t *testing.T) {
	store := newMemStore()
	lab := &fakeLabs{lab: labs.Detail{Lab: labs.Lab{ID: idOf(3), Name: "Go", Engines: []string{"brave"}}}}

	var results []websearch.Result
	for i := range 8 {
		results = append(results, websearch.Result{URL: fmt.Sprintf("https://go.dev/doc/%d", i), Title: fmt.Sprintf("Doc %d", i)})
	}

	chat := &model{plan: `{"subtopics": [{"name": "A", "focus": "a", "queries": ["go"]}, {"name": "B", "focus": "b"}]}`}
	s := NewService(zap.NewNop().Sugar(), store, lab, &fakeSearch{results: map[string][]websearch.Result{"go": results}}, nil, chat, testConfig())

	run, _ := s.Start(context.Background(), idOf(1), idOf(3), Ask{Found: ptr(3), Read: ptr(1)})
	run = waitDone(t, store, run.ID)

	m, _ := s.Map(context.Background(), idOf(1), idOf(3))
	if run.Stopped != StopBudget || m.Coverage.Kept != 3 || m.Coverage.Pending != 5 || m.Coverage.Read != 1 {
		t.Errorf("stopped %q, coverage %+v", run.Stopped, m.Coverage)
	}
}

func TestReadingStopsWhenTheLabIsFull(t *testing.T) {
	store := newMemStore()
	lab := &fakeLabs{limit: 2, lab: labs.Detail{Lab: labs.Lab{ID: idOf(3), Name: "Go", Engines: []string{"brave"}}}}

	var results []websearch.Result
	for i := range 5 {
		results = append(results, websearch.Result{URL: fmt.Sprintf("https://site%d.example/", i), Title: fmt.Sprintf("Page %d", i)})
	}

	chat := &model{plan: `{"subtopics": [{"name": "A", "focus": "a", "queries": ["go"]}, {"name": "B", "focus": "b"}]}`, queries: `{}`}
	s := NewService(zap.NewNop().Sugar(), store, lab, &fakeSearch{results: map[string][]websearch.Result{"go": results}}, nil, chat, testConfig())

	run, _ := s.Start(context.Background(), idOf(1), idOf(3), Ask{})
	run = waitDone(t, store, run.ID)

	if len(lab.read) != 2 || !strings.Contains(run.Rounds[0].Failed["reading"], "full") {
		t.Errorf("read %v, round %+v", lab.read, run.Rounds[0])
	}
}

// A site that keeps crawlers out gets one try, its read is given back, and
// it is not tried again; a site that gave its pages gets more.
func TestASiteThatRefusesIsTriedOnceAndItsReadRefunded(t *testing.T) {
	store := newMemStore()
	store.readAs = map[string]string{"medium.com": ReadBlocked}

	lab := &fakeLabs{lab: labs.Detail{Lab: labs.Lab{ID: idOf(3), Name: "Zig", Engines: []string{"brave"}}}}

	var results []websearch.Result
	for _, u := range []string{"https://a.medium.com/x", "https://b.medium.com/y", "https://medium.com/z",
		"https://go.dev/doc/1", "https://go.dev/doc/2", "https://go.dev/doc/3", "https://go.dev/doc/4"} {
		results = append(results, websearch.Result{URL: u, Title: "Page " + u})
	}

	chat := &model{plan: `{"subtopics": [{"name": "A", "focus": "a", "queries": ["zig"]}, {"name": "B", "focus": "b"}]}`, queries: `{}`}
	s := NewService(zap.NewNop().Sugar(), store, lab, &fakeSearch{results: map[string][]websearch.Result{"zig": results}}, nil, chat, testConfig())

	run, _ := s.Start(context.Background(), idOf(1), idOf(3), Ask{Read: ptr(10)})
	run = waitDone(t, store, run.ID)

	medium := 0
	for _, u := range lab.read {
		if siteOf(u) == "medium.com" {
			medium++
		}
	}

	if medium != 1 || len(lab.read) != 1+maxReadsPerSite {
		t.Errorf("read %v: one try of medium.com, then go.dev up to its share", lab.read)
	}

	if run.Rounds[0].Read != 2 || run.Rounds[0].Unread != 1 {
		t.Errorf("round 1 %+v: one read of each site, the refused one given back", run.Rounds[0])
	}
}

// A missing page is no mark against its site: the site's other works are
// still tried.
func TestAGonePageDoesNotCountAgainstItsSite(t *testing.T) {
	s := sitesOf([]Work{
		{SourceID: idOf(1), URL: "https://penchef.com/a", Read: ReadGone},
		{SourceID: idOf(2), URL: "https://medium.com/b", Read: ReadBlocked},
	})

	if s["penchef.com"].unread != 0 || s["medium.com"].unread != 1 || !unread(ReadGone) {
		t.Errorf("sites %+v", s)
	}
}

func TestPapersAreReadFromTheirOpenCopyFirst(t *testing.T) {
	cfg := testConfig()
	cfg.Documents = false

	s := NewService(zap.NewNop().Sugar(), nil, nil, nil, nil, nil, cfg)

	w := s.paper(openalex.Work{ID: "W1", DOI: "10.1145/1", Title: "T", LandingURL: "https://dl.acm.org/doi/10.1145/1",
		OALandingURL: "https://arxiv.org/abs/2401.00001", PDFURL: "https://arxiv.org/pdf/2401.00001"})
	if w.URL != "https://arxiv.org/abs/2401.00001" {
		t.Errorf("without PDFs: %s", w.URL)
	}
	if !slices.Equal(w.AltURLs, []string{"https://dl.acm.org/doi/10.1145/1", "https://doi.org/10.1145/1"}) {
		t.Errorf("without PDFs alt_urls: %v", w.AltURLs)
	}

	cfg.Documents = true
	if w := NewService(zap.NewNop().Sugar(), nil, nil, nil, nil, nil, cfg).paper(openalex.Work{ID: "W1", DOI: "10.1145/1",
		LandingURL: "https://dl.acm.org/x", OALandingURL: "https://arxiv.org/abs/2401.00001", PDFURL: "https://arxiv.org/pdf/2401.00001"}); w.URL != "https://arxiv.org/pdf/2401.00001" ||
		!slices.Equal(w.AltURLs, []string{"https://arxiv.org/abs/2401.00001", "https://dl.acm.org/x", "https://doi.org/10.1145/1"}) {
		t.Errorf("with PDFs: url=%s alt=%v", w.URL, w.AltURLs)
	}

	if w := s.paper(openalex.Work{ID: "W2", LandingURL: "https://dl.acm.org/x"}); w.URL != "https://dl.acm.org/x" || len(w.AltURLs) != 0 {
		t.Errorf("no open copy: url=%s alt=%v", w.URL, w.AltURLs)
	}

	if w := s.paper(openalex.Work{ID: "W3"}); w.URL != "https://openalex.org/W3" || readable(w) || len(w.AltURLs) != 0 {
		t.Errorf("openalex-only record must remain unreadable with no alt_urls: %+v", w)
	}

	if got := siteOf("https://levelup.medium.com/a"); got != "medium.com" {
		t.Errorf("siteOf: %s", got)
	}
}

func TestStartingNeedsAModelChannelsAndASaneBudget(t *testing.T) {
	lab := &fakeLabs{lab: labs.Detail{Lab: labs.Lab{ID: idOf(3), Name: "Go"}}}
	cfg := testConfig()

	if _, err := NewService(zap.NewNop().Sugar(), newMemStore(), lab, &fakeSearch{}, nil, nil, cfg).Start(context.Background(), idOf(1), idOf(3), Ask{}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("without a model: %v", err)
	}

	if _, err := NewService(zap.NewNop().Sugar(), newMemStore(), lab, &fakeSearch{}, nil, &model{}, cfg).Start(context.Background(), idOf(1), idOf(3), Ask{}); !errors.Is(err, ErrNoChannels) {
		t.Errorf("no engines, no OpenAlex: %v", err)
	}

	s := NewService(zap.NewNop().Sugar(), newMemStore(), lab, nil, &fakeScholar{}, &model{}, cfg)
	if _, err := s.Start(context.Background(), idOf(1), idOf(3), Ask{Found: ptr(5000)}); !errors.Is(err, labs.ErrInvalid) {
		t.Errorf("past the budget's cap: %v", err)
	}

	busy := newMemStore()
	busy.startErr = ErrRunning

	if _, err := NewService(zap.NewNop().Sugar(), busy, lab, nil, &fakeScholar{}, &model{}, cfg).Start(context.Background(), idOf(1), idOf(3), Ask{}); !errors.Is(err, ErrRunning) {
		t.Errorf("twice: %v", err)
	}

	lab.getErr = labs.ErrNotFound
	if _, err := s.Map(context.Background(), idOf(2), idOf(3)); !errors.Is(err, labs.ErrNotFound) {
		t.Errorf("another user's lab: %v", err)
	}
}

func TestAPlanThatIsNoUseKeepsTheTopicWhole(t *testing.T) {
	s := NewService(zap.NewNop().Sugar(), newMemStore(), nil, nil, nil, &model{plan: "I cannot help with that."}, testConfig())

	subs, err := s.plan(context.Background(), labs.Detail{Lab: labs.Lab{Name: "Go", Topic: "concurrency"}}, "")
	if err != nil || len(subs) != 1 || subs[0].Name != "Go" || subs[0].Queries[0] != "Go: concurrency" {
		t.Errorf("subtopics %+v, %v", subs, err)
	}
}

type reply string

func (r reply) Stream(context.Context, llm.Request, func(string) error) (llm.Response, error) {
	return llm.Response{Text: string(r)}, nil
}

func (r reply) Model() string { return "small" }

func TestJudgingTakesOnlyWhatItWasShown(t *testing.T) {
	s := NewService(zap.NewNop().Sugar(), nil, nil, nil, nil,
		reply(`{"works": [{"n": 1, "verdict": "KEEP", "subtopic": 2}, {"n": 1, "verdict": "drop"}, {"n": 9, "verdict": "keep"}, {"n": 2, "verdict": "great"}]}`), testConfig())

	subs := []Subtopic{{ID: idOf(10), Name: "A"}, {ID: idOf(20), Name: "B"}}

	got, err := s.judge(context.Background(), labs.Detail{}, subs, []Work{{ID: idOf(5), Title: "x"}, {ID: idOf(6), Title: "y"}})
	if err != nil || len(got) != 1 || got[0] != (verdict{work: idOf(5), verdict: VerdictKeep, subtopicID: idOf(20)}) {
		t.Errorf("verdicts %+v, %v", got, err)
	}
}

func TestCoverageIsEstimatedFromWhatSearchAndCitationsBothFound(t *testing.T) {
	var works []Work

	add := func(n int, finds ...string) {
		for range n {
			w := Work{ID: idOf(len(works) + 1), Verdict: VerdictKeep, SubtopicID: idOf(1)}
			for _, c := range finds {
				w.Finds = append(w.Finds, Find{Channel: c})
			}

			works = append(works, w)
		}
	}

	add(6, ChannelSearch)
	add(4, ChannelReference)
	add(4, ChannelSearch, ChannelCiting)

	c := coverageOf([]Subtopic{{ID: idOf(1)}}, works)

	// Chapman: (10+1)(8+1)/(4+1) - 1 = 18.8.
	e := c.Estimate
	if e == nil || e.BySearch != 10 || e.ByCitations != 8 || e.ByBoth != 4 || e.Found != 14 || e.Total != 19 || e.Share < 0.73 || e.Share > 0.74 {
		t.Errorf("estimate %+v", e)
	}

	if c.Subtopics[0].Kept != 14 || c.Subtopics[0].Estimate == nil {
		t.Errorf("per subtopic %+v", c.Subtopics[0])
	}

	if coverageOf(nil, works[:8]).Estimate != nil {
		t.Error("too few found by citations to say anything")
	}

	// Chao1: S_obs=14, f1=10, f2=4 => 14 + 10*9/(2*5) = 23, share = 14/23.
	if c.Chao1Total != 23 || c.Chao1Share < 0.60 || c.Chao1Share > 0.61 {
		t.Errorf("chao1 = %d / %.4f, want 23 / 0.6087", c.Chao1Total, c.Chao1Share)
	}
	if c.Subtopics[0].Chao1Total != 23 || c.Subtopics[0].Chao1Share < 0.60 || c.Subtopics[0].Chao1Share > 0.61 {
		t.Errorf("subtopic chao1 = %+v", c.Subtopics[0])
	}

	// With f2=0, bias-corrected denominator is 2*(0+1)=2: 8 + 8*7/2 = 36.
	c8 := coverageOf(nil, works[:8])
	if c8.Chao1Total != 36 || c8.Chao1Share < 0.22 || c8.Chao1Share > 0.23 {
		t.Errorf("chao1 f2=0: %d / %.4f, want 36 / 0.2222", c8.Chao1Total, c8.Chao1Share)
	}

	// Below minCaptures, Chao1 is omitted.
	if cSmall := coverageOf(nil, works[:4]); cSmall.Chao1Total != 0 || cSmall.Chao1Share != 0 {
		t.Errorf("below minCaptures chao1 should be zero: %+v", cSmall)
	}

	// When f1 == 0, Chao1 is omitted.
	var allDoubles []Work
	for i := range 6 {
		allDoubles = append(allDoubles, Work{
			ID: idOf(i + 1), Verdict: VerdictKeep,
			Finds: []Find{{Channel: ChannelSearch}, {Channel: ChannelCiting}},
		})
	}
	if cNone := coverageOf(nil, allDoubles); cNone.Chao1Total != 0 || cNone.Chao1Share != 0 {
		t.Errorf("f1=0 chao1 should be zero: %+v", cNone)
	}
}

func TestReferenceNumbersAreNoPartOfATitle(t *testing.T) {
	for in, want := range map[string]string{
		"[3] “The rustc book,” 2023.": "“The rustc book,” 2023.",
		"12. K. He, Deep residual":    "K. He, Deep residual",
		"OpenMP 5.2 specification":    "OpenMP 5.2 specification",
	} {
		if got := entryNumber.ReplaceAllString(in, ""); got != want {
			t.Errorf("%q → %q, want %q", in, got, want)
		}
	}
}

func TestDOIsAreReadFromLinks(t *testing.T) {
	for in, want := range map[string]string{
		"https://doi.org/10.1145/3292500.3330701": "10.1145/3292500.3330701",
		"https://arxiv.org/abs/1512.03385v3":      "10.48550/arxiv.1512.03385",
		"https://arxiv.org/pdf/1512.03385.pdf":    "10.48550/arxiv.1512.03385",
		"https://arxiv.org/list/cs.LG/recent":     "",
		"https://go.dev/":                         "",
	} {
		if got := doiOf(in); got != want {
			t.Errorf("doiOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// steeredLab is a lab already researched once: two subtopics, a kept paper
// in each, both already followed.
func steeredLab() (*memStore, *fakeLabs) {
	store := newMemStore()
	store.subtopics = []Subtopic{{ID: idOf(1), Name: "Blocks", Queries: []string{"residual blocks", "resnet"}}, {ID: idOf(2), Name: "Training"}}
	store.works = []*Work{
		{ID: idOf(1), URL: "https://arxiv.org/abs/1512.03385", Kind: KindPaper, Title: "ResNet", OpenAlexID: "W1", SubtopicID: idOf(1), Verdict: VerdictKeep,
			ReferencesDone: true, CitingDone: true, Finds: []Find{{Channel: ChannelSearch, Query: "resnet"}}},
		{ID: idOf(2), URL: "https://arxiv.org/abs/1603.09382", Kind: KindPaper, Title: "Stochastic Depth", OpenAlexID: "W9", SubtopicID: idOf(2), Verdict: VerdictKeep,
			Finds: []Find{{Channel: ChannelSearch, Query: "resnet"}}},
	}

	return store, &fakeLabs{lab: labs.Detail{Lab: labs.Lab{ID: idOf(3), Name: "ResNets", Engines: []string{"brave"}}}}
}

func TestFollowingOneWorkFollowsItAloneEvenIfDone(t *testing.T) {
	store, lab := steeredLab()
	// Found through the work by an earlier run and left unjudged, and a
	// backlog work found otherwise.
	store.works = append(store.works,
		&Work{ID: idOf(3), URL: "https://openmp.example.com/spec", Title: "OpenMP spec", Verdict: VerdictPending, Finds: []Find{{Channel: ChannelReference, Via: idOf(1), Run: idOf(7)}}},
		&Work{ID: idOf(4), URL: "https://backlog.example.com/x", Title: "Backlog", Verdict: VerdictPending, Finds: []Find{{Channel: ChannelSearch, Query: "zig", Run: idOf(7)}}})
	scholar := &fakeScholar{
		catalog: map[string]openalex.Work{"W1": {ID: "W1", References: []string{"W2"}}, "W2": {ID: "W2", Title: "Highway Networks", LandingURL: "https://example.org/highway"}},
		citing: map[string][]openalex.Work{
			"W1": {{ID: "W4", Title: "DenseNet", LandingURL: "https://densenet.example.net/paper"}},
			"W9": {{ID: "W8", Title: "Not asked for", LandingURL: "https://example.org/other"}},
		},
	}

	s := NewService(zap.NewNop().Sugar(), store, lab, nil, scholar, &model{}, testConfig())

	run, err := s.Start(context.Background(), idOf(1), idOf(3), Ask{Focus: Focus{Work: idOf(1)}})
	if err != nil {
		t.Fatal(err)
	}

	run = waitDone(t, store, run.ID)
	if run.Stopped != StopFollowed || len(run.Rounds) != 1 || run.Focus.Work != idOf(1) || len(run.Rounds[0].Queries) != 0 {
		t.Errorf("run %+v", run)
	}

	if store.byURL("https://example.org/highway") == nil || store.byURL("https://densenet.example.net/paper") == nil || store.byURL("https://example.org/other") != nil {
		t.Errorf("found %d works: what the work cites and what cites it, nothing else", len(store.works))
	}

	if slices.Contains(lab.read, "https://backlog.example.com/x") || !slices.Contains(lab.read, "https://example.org/highway") ||
		!slices.Contains(lab.read, "https://densenet.example.net/paper") || !slices.Contains(lab.read, "https://openmp.example.com/spec") {
		t.Errorf("read %v: only what was found through the work, earlier finds of it included", lab.read)
	}

	if store.work(idOf(4)).Verdict != VerdictPending || store.work(idOf(3)).Verdict != VerdictKeep {
		t.Errorf("the backlog was judged (%s) or the work's earlier find was not (%s)", store.work(idOf(4)).Verdict, store.work(idOf(3)).Verdict)
	}
}

func TestResearchingOneSubtopicStaysOnIt(t *testing.T) {
	store, lab := steeredLab()

	search := &fakeSearch{results: map[string][]websearch.Result{
		"residual blocks": {{URL: "https://d2l.ai/resnet", Title: "ResNet chapter"}},
	}}

	chat := &model{queries: `{"queries": [{"subtopic": 1, "query": "bottleneck blocks"}]}`}
	s := NewService(zap.NewNop().Sugar(), store, lab, search, nil, chat, testConfig())

	run, err := s.Start(context.Background(), idOf(1), idOf(3), Ask{Focus: Focus{Subtopic: idOf(1)}})
	if err != nil {
		t.Fatal(err)
	}

	waitDone(t, store, run.ID)

	if len(search.asked) < 2 || search.asked[0] != "residual blocks" || slices.Contains(search.asked, "resnet") || !slices.Contains(search.asked, "bottleneck blocks") {
		t.Errorf("searched %v: the subtopic's own untried query first, then the model's", search.asked)
	}

	if slices.Contains(lab.read, "https://arxiv.org/abs/1603.09382") || !slices.Contains(lab.read, "https://d2l.ai/resnet") {
		t.Errorf("read %v: the subtopic's works alone", lab.read)
	}
}

func TestTheUsersVerdictStandsAndAWorkCanBeReadByHand(t *testing.T) {
	store, lab := steeredLab()
	s := NewService(zap.NewNop().Sugar(), store, lab, nil, &fakeScholar{}, &model{}, testConfig())
	ctx := context.Background()

	w, err := s.SetVerdict(ctx, idOf(1), idOf(3), idOf(2), VerdictDrop, idOf(1))
	if err != nil || w.Verdict != VerdictDrop || !w.ByUser || w.SubtopicID != idOf(1) {
		t.Fatalf("set: %+v, %v", w, err)
	}

	if err := store.Judge(ctx, idOf(2), VerdictKeep, "the model's", idOf(2)); err != nil || store.work(idOf(2)).Verdict != VerdictDrop {
		t.Error("the model overruled the user")
	}

	for _, c := range []struct {
		verdict  string
		work     string
		subtopic string
		want     error
	}{{"great", idOf(2), "", labs.ErrInvalid}, {VerdictKeep, idOf(99), "", ErrWorkNotFound}, {VerdictKeep, idOf(2), idOf(77), ErrSubtopicNotFound}} {
		if _, err := s.SetVerdict(ctx, idOf(1), idOf(3), c.work, c.verdict, c.subtopic); !errors.Is(err, c.want) {
			t.Errorf("%+v: %v", c, err)
		}
	}

	w, err = s.ReadWork(ctx, idOf(1), idOf(3), idOf(2))
	if err != nil || w.SourceID == "" || w.Verdict != VerdictKeep || !slices.Equal(lab.read, []string{"https://arxiv.org/abs/1603.09382"}) {
		t.Errorf("read by hand: %+v, %v, read %v", w, err, lab.read)
	}

	if _, err := s.ReadWork(ctx, idOf(1), idOf(3), idOf(2)); err != nil || len(lab.read) != 1 {
		t.Errorf("read twice: %v, read %v", err, lab.read)
	}
}

func TestAFocusMustMakeSense(t *testing.T) {
	store, lab := steeredLab()
	store.works = append(store.works, &Work{ID: idOf(3), URL: "https://example.com/blog", Kind: KindWeb, Verdict: VerdictKeep})

	s := NewService(zap.NewNop().Sugar(), store, lab, nil, &fakeScholar{}, &model{}, testConfig())

	for focus, want := range map[Focus]error{
		{Work: idOf(1), Subtopic: idOf(1)}: labs.ErrInvalid,
		{Work: idOf(42)}:                   ErrWorkNotFound,
		{Work: idOf(3)}:                    ErrNothingToFollow,
		{Subtopic: idOf(9)}:                ErrSubtopicNotFound,
	} {
		if _, err := s.Start(context.Background(), idOf(1), idOf(3), Ask{Focus: focus}); !errors.Is(err, want) {
			t.Errorf("%+v: %v, want %v", focus, err, want)
		}
	}
}

// A mirror's page is read like any other, but it brings only what the lab has:
// its read goes back to the budget, and its site is no worse for it.
func TestACopyGivesItsReadBack(t *testing.T) {
	store := newMemStore()
	store.readAs = map[string]string{"mirror.org": ReadCopy}

	lab := &fakeLabs{lab: labs.Detail{Lab: labs.Lab{ID: idOf(3), Name: "Zig", Engines: []string{"brave"}}}}

	var results []websearch.Result
	for _, u := range []string{"https://mirror.org/x", "https://go.dev/doc/1", "https://go.dev/doc/2"} {
		results = append(results, websearch.Result{URL: u, Title: "Page " + u})
	}

	chat := &model{plan: `{"subtopics": [{"name": "A", "focus": "a", "queries": ["zig"]}, {"name": "B", "focus": "b"}]}`, queries: `{}`}
	s := NewService(zap.NewNop().Sugar(), store, lab, &fakeSearch{results: map[string][]websearch.Result{"zig": results}}, nil, chat, testConfig())

	run, _ := s.Start(context.Background(), idOf(1), idOf(3), Ask{Read: ptr(2)})
	run = waitDone(t, store, run.ID)

	if run.Rounds[0].Copies != 1 || len(lab.read) != 3 {
		t.Errorf("round 1 %+v, read %v: the copy's read spent again on a work the lab lacks", run.Rounds[0], lab.read)
	}

	if s := sitesOf([]Work{{SourceID: idOf(1), URL: "https://mirror.org/x", Read: ReadCopy}}); s["mirror.org"].ok != 1 {
		t.Errorf("sites %+v: the site gave its page", s)
	}
}

func TestAWorkThatBringsOnlyTextTheLabHadIsACopy(t *testing.T) {
	var text strings.Builder
	for i := range 80 {
		fmt.Fprintf(&text, "w%d ", i)
	}

	sketch := copies.SketchOf(copies.SetOf(text.String()))
	other := copies.SketchOf(copies.SetOf(strings.ReplaceAll(text.String(), "w", "v")))

	works := []Work{
		{ID: idOf(1), SourceID: idOf(10), Read: ReadIn}, // the user's source's text, read again by a work
		{ID: idOf(2), SourceID: idOf(11), Read: ReadIn}, // the arXiv page
		{ID: idOf(3), SourceID: idOf(12), Read: ReadIn}, // its mirror, word for word
		{ID: idOf(4), SourceID: idOf(13), Read: ReadIn}, // one page new, one copied
		{ID: idOf(5), SourceID: idOf(14), Read: ReadIn}, // a page the user's source crawled already
		{ID: idOf(6), SourceID: idOf(15), Read: ReadSetAside},
	}

	pages := []LabPage{
		{SourceID: idOf(1), URL: "https://docs.dev/a", Hash: "a", Sketch: sketch},
		{SourceID: idOf(10), URL: "https://blog.dev/a-again", Hash: "a2", Sketch: sketch},
		{SourceID: idOf(11), URL: "https://arxiv.org/abs/1", Hash: "p", Sketch: other},
		{SourceID: idOf(12), URL: "https://mirror.org/1", Hash: "p"},
		{SourceID: idOf(13), URL: "https://new.dev/x", Hash: "x"},
		{SourceID: idOf(13), URL: "https://new.dev/copy", Hash: "p"},
		{SourceID: idOf(14), URL: "https://docs.dev/a", Hash: "a", Sketch: sketch},
		{SourceID: idOf(15), URL: "https://spam.dev/a", Hash: "a"},
	}

	markCopies(works, pages)

	want := map[string]string{idOf(1): "https://docs.dev/a", idOf(3): "https://arxiv.org/abs/1", idOf(5): "https://docs.dev/a"}

	for _, w := range works {
		if of, copied := want[w.ID]; copied != (w.Read == ReadCopy) || w.CopyOf != of {
			t.Errorf("work %s: %s, copy of %q", w.ID, w.Read, w.CopyOf)
		}
	}
}

func TestTheUserRenamesAndMergesSubtopics(t *testing.T) {
	store, lab := steeredLab()
	s := NewService(zap.NewNop().Sugar(), store, lab, nil, &fakeScholar{}, &model{}, testConfig())
	ctx := context.Background()

	sub, err := s.RenameSubtopic(ctx, idOf(1), idOf(3), idOf(1), "  Residual blocks ", "what a block computes")
	if err != nil || sub.Name != "Residual blocks" || store.subtopics[0].Focus != "what a block computes" {
		t.Fatalf("%+v, %v; %+v", sub, err, store.subtopics)
	}

	for _, name := range []string{"", "two\nlines", strings.Repeat("x", 81)} {
		if _, err := s.RenameSubtopic(ctx, idOf(1), idOf(3), idOf(1), name, ""); !errors.Is(err, labs.ErrInvalid) {
			t.Errorf("name %q: %v", name, err)
		}
	}

	if err := s.MergeSubtopics(ctx, idOf(1), idOf(3), idOf(2), idOf(2)); !errors.Is(err, labs.ErrInvalid) {
		t.Errorf("into itself: %v", err)
	}

	store.runs[idOf(1)] = &Run{ID: idOf(1), Status: StatusRunning}
	if err := s.MergeSubtopics(ctx, idOf(1), idOf(3), idOf(2), idOf(1)); !errors.Is(err, ErrRunning) {
		t.Errorf("while researching: %v", err)
	}

	store.runs[idOf(1)].Status = StatusDone
	if err := s.MergeSubtopics(ctx, idOf(1), idOf(3), idOf(2), idOf(1)); err != nil || len(store.subtopics) != 1 || store.work(idOf(2)).SubtopicID != idOf(1) {
		t.Errorf("merged: %v; %+v", err, store.subtopics)
	}

	lab.getErr = labs.ErrNotFound
	if _, err := s.RenameSubtopic(ctx, idOf(9), idOf(3), idOf(1), "Mine", ""); !errors.Is(err, labs.ErrNotFound) {
		t.Errorf("another user's lab: %v", err)
	}
}

func TestAltURLFallbackDuringRunAndManualRead(t *testing.T) {
	t.Run("automatic fallback during run", func(t *testing.T) {
		store := newMemStore()
		store.readAs = map[string]string{"acm.org": ReadBlocked}
		lab := &fakeLabs{lab: labs.Detail{Lab: labs.Lab{ID: idOf(3), Name: "ResNets", Engines: []string{"brave"}}}}

		scholar := &fakeScholar{
			search: map[string][]openalex.Work{
				"resnet": {{
					ID: "W1", DOI: "10.1145/1", Title: "Blocked First Paper",
					PDFURL:       "https://dl.acm.org/doi/pdf/10.1145/1",
					OALandingURL: "https://arxiv.org/abs/2401.00001",
				}},
			},
		}

		chat := &model{
			plan:    `{"subtopics": [{"name": "A", "focus": "a", "queries": ["resnet"]}, {"name": "B", "focus": "b"}]}`,
			queries: `{}`,
		}
		s := NewService(zap.NewNop().Sugar(), store, lab, nil, scholar, chat, testConfig())

		run, err := s.Start(context.Background(), idOf(1), idOf(3), Ask{Read: ptr(5)})
		if err != nil {
			t.Fatal(err)
		}
		waitDone(t, store, run.ID)

		if !slices.Equal(lab.read, []string{"https://dl.acm.org/doi/pdf/10.1145/1", "https://arxiv.org/abs/2401.00001"}) {
			t.Fatalf("read order = %v, want primary then alt URL", lab.read)
		}

		works, _ := store.Works(context.Background(), idOf(3))
		if len(works) != 1 || works[0].URL != "https://arxiv.org/abs/2401.00001" || works[0].Read != ReadIn {
			t.Errorf("work after fallback = %+v", works)
		}
	})

	t.Run("manual ReadWork advances to alt URL on failure", func(t *testing.T) {
		store := newMemStore()
		store.readAs = map[string]string{"acm.org": ReadBlocked}
		store.works = []*Work{{
			ID:       idOf(1),
			URL:      "https://dl.acm.org/doi/pdf/10.1145/1",
			AltURLs:  []string{"https://arxiv.org/abs/2401.00001", "https://doi.org/10.1145/1"},
			Kind:     KindPaper,
			Verdict:  VerdictKeep,
			SourceID: idOf(50),
		}}
		lab := &fakeLabs{lab: labs.Detail{Lab: labs.Lab{ID: idOf(3), Name: "ResNets"}}}
		s := NewService(zap.NewNop().Sugar(), store, lab, nil, nil, nil, testConfig())

		w, err := s.ReadWork(context.Background(), idOf(1), idOf(3), idOf(1))
		if err != nil {
			t.Fatal(err)
		}
		if w.URL != "https://arxiv.org/abs/2401.00001" || w.Read != ReadIn || !slices.Equal(w.AltURLs, []string{"https://doi.org/10.1145/1"}) {
			t.Errorf("manual fallback work = %+v", w)
		}
		if !slices.Equal(lab.read, []string{"https://arxiv.org/abs/2401.00001"}) {
			t.Errorf("lab.read = %v", lab.read)
		}
	})
}

func TestRenderedRetryForEmptyWebPages(t *testing.T) {
	t.Run("manual ReadNow with Render retries once", func(t *testing.T) {
		store := newMemStore()
		store.readAs = map[string]string{"spa.example": ReadEmpty}
		store.readAsRendered = map[string]string{"spa.example": ReadEmpty}
		store.works = []*Work{{
			ID:       idOf(1),
			URL:      "https://spa.example/app",
			Kind:     KindWeb,
			Verdict:  VerdictKeep,
			SourceID: idOf(50),
		}}
		lab := &fakeLabs{lab: labs.Detail{Lab: labs.Lab{ID: idOf(3), Name: "SPA"}}}
		s := NewService(zap.NewNop().Sugar(), store, lab, nil, nil, nil, testConfig())

		// Without Render, an already-read empty web page with no alt URLs is a no-op.
		if _, err := s.ReadNow(context.Background(), idOf(1), idOf(3), idOf(1), ReadOptions{}); err != nil || len(lab.read) != 0 {
			t.Fatalf("without render: err=%v read=%v", err, lab.read)
		}

		// With Render: true, retries once and sets RenderedRetry.
		w, err := s.ReadNow(context.Background(), idOf(1), idOf(3), idOf(1), ReadOptions{Render: true})
		if err != nil {
			t.Fatal(err)
		}
		if !w.RenderedRetry || !slices.Equal(lab.readRendered, []string{"https://spa.example/app"}) {
			t.Fatalf("first rendered retry: work=%+v rendered=%v", w, lab.readRendered)
		}

		// Calling again does not re-crawl because RenderedRetry is already true.
		if _, err := s.ReadNow(context.Background(), idOf(1), idOf(3), idOf(1), ReadOptions{Render: true}); err != nil || len(lab.readRendered) != 1 {
			t.Errorf("second rendered retry should be no-op: err=%v rendered=%v", err, lab.readRendered)
		}
	})

	t.Run("automatic RetryRenderedEmpty retries once in run", func(t *testing.T) {
		store := newMemStore()
		store.readAs = map[string]string{"spa.example": ReadEmpty}
		store.readAsRendered = map[string]string{"spa.example": ReadIn}
		lab := &fakeLabs{lab: labs.Detail{Lab: labs.Lab{ID: idOf(3), Name: "SPA", Engines: []string{"brave"}}}}
		search := &fakeSearch{results: map[string][]websearch.Result{
			"spa": {{URL: "https://spa.example/doc", Title: "SPA Doc"}},
		}}
		chat := &model{
			plan:    `{"subtopics": [{"name": "A", "focus": "a", "queries": ["spa"]}, {"name": "B", "focus": "b"}]}`,
			queries: `{}`,
		}
		s := NewService(zap.NewNop().Sugar(), store, lab, search, nil, chat, testConfig())
		s.RetryRenderedEmpty = true

		run, err := s.Start(context.Background(), idOf(1), idOf(3), Ask{Read: ptr(5)})
		if err != nil {
			t.Fatal(err)
		}
		waitDone(t, store, run.ID)

		if !slices.Equal(lab.read, []string{"https://spa.example/doc", "https://spa.example/doc"}) ||
			!slices.Equal(lab.readRendered, []string{"https://spa.example/doc"}) {
			t.Fatalf("read=%v rendered=%v", lab.read, lab.readRendered)
		}

		works, _ := store.Works(context.Background(), idOf(3))
		if len(works) != 1 || !works[0].RenderedRetry || works[0].Read != ReadIn {
			t.Errorf("work after rendered retry = %+v", works)
		}
	})
}

func TestTwoStableRoundsSaturation(t *testing.T) {
	makeResults := func(prefix string, n int) []websearch.Result {
		out := make([]websearch.Result, n)
		for i := range n {
			out[i] = websearch.Result{
				URL:   fmt.Sprintf("https://%s.example/%d", prefix, i),
				Title: fmt.Sprintf("%s %d", prefix, i),
			}
		}
		return out
	}

	t.Run("single low-yield dip continues and recovers", func(t *testing.T) {
		store := newMemStore()
		lab := &fakeLabs{lab: labs.Detail{Lab: labs.Lab{ID: idOf(3), Name: "Go", Engines: []string{"brave"}}}}
		search := &fakeSearch{results: map[string][]websearch.Result{
			"q1": makeResults("r1", 5), // round 1: 5 kept
			"q2": makeResults("r2", 1), // round 2: 1 kept (< minNewKept=2 -> low yield #1, continues)
			"q3": makeResults("r3", 4), // round 3: 4 kept (recovers -> resets lowYieldRounds)
			"q4": makeResults("r4", 1), // round 4: 1 kept (low yield #1, reaches max rounds=4)
		}}
		chat := &model{
			plan: `{"subtopics": [{"name": "A", "focus": "a", "queries": ["q1"]}, {"name": "B", "focus": "b"}]}`,
			queriesSeq: []string{
				`{"queries": [{"subtopic": 1, "query": "q2"}]}`,
				`{"queries": [{"subtopic": 1, "query": "q3"}]}`,
				`{"queries": [{"subtopic": 1, "query": "q4"}]}`,
			},
		}
		cfg := testConfig()
		cfg.Rounds = 4
		s := NewService(zap.NewNop().Sugar(), store, lab, search, nil, chat, cfg)

		run, err := s.Start(context.Background(), idOf(1), idOf(3), Ask{Read: ptr(0)})
		if err != nil {
			t.Fatal(err)
		}
		run = waitDone(t, store, run.ID)

		if run.Stopped != StopRounds || len(run.Rounds) != 4 {
			t.Fatalf("expected run to survive single low-yield dip and complete 4 rounds: stopped=%q rounds=%d", run.Stopped, len(run.Rounds))
		}
		if store.byURL("https://r3.example/0") == nil {
			t.Error("round 3 works were never discovered after round 2 dip")
		}
	})

	t.Run("two consecutive low-yield rounds stop early as saturated", func(t *testing.T) {
		store := newMemStore()
		lab := &fakeLabs{lab: labs.Detail{Lab: labs.Lab{ID: idOf(3), Name: "Go", Engines: []string{"brave"}}}}
		search := &fakeSearch{results: map[string][]websearch.Result{
			"q1": makeResults("r1", 5), // round 1: 5 kept
			"q2": makeResults("r2", 1), // round 2: 1 kept (low yield #1)
			"q3": makeResults("r3", 1), // round 3: 1 kept (low yield #2 -> saturated!)
			"q4": makeResults("r4", 5), // round 4: should not run
		}}
		chat := &model{
			plan: `{"subtopics": [{"name": "A", "focus": "a", "queries": ["q1"]}, {"name": "B", "focus": "b"}]}`,
			queriesSeq: []string{
				`{"queries": [{"subtopic": 1, "query": "q2"}]}`,
				`{"queries": [{"subtopic": 1, "query": "q3"}]}`,
				`{"queries": [{"subtopic": 1, "query": "q4"}]}`,
			},
		}
		cfg := testConfig()
		cfg.Rounds = 5
		s := NewService(zap.NewNop().Sugar(), store, lab, search, nil, chat, cfg)

		run, err := s.Start(context.Background(), idOf(1), idOf(3), Ask{Read: ptr(0)})
		if err != nil {
			t.Fatal(err)
		}
		run = waitDone(t, store, run.ID)

		if run.Stopped != StopSaturated || len(run.Rounds) != 3 {
			t.Fatalf("expected saturated stop after 2 consecutive low-yield rounds: stopped=%q rounds=%d", run.Stopped, len(run.Rounds))
		}
		if store.byURL("https://r4.example/0") != nil {
			t.Error("round 4 should not have run after saturation")
		}
	})
}

type told struct {
	mu  sync.Mutex
	got []events.Event
}

func (p *told) Publish(e events.Event) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.got = append(p.got, e)
}

func TestTheEndOfARunIsTold(t *testing.T) {
	lab := &fakeLabs{lab: labs.Detail{Lab: labs.Lab{ID: idOf(3), Name: "Go", Engines: []string{"brave"}}}}
	results := map[string][]websearch.Result{"go": {{URL: "https://a.example/", Title: "A"}}}
	plan := `{"subtopics": [{"name": "A", "focus": "a", "queries": ["go"]}, {"name": "B", "focus": "b"}]}`

	for name, c := range map[string]struct {
		chat   llm.Client
		status string
	}{
		"done":   {&model{plan: plan, queries: `{}`}, StatusDone},
		"failed": {refuses{}, StatusFailed},
	} {
		store, out := newMemStore(), &told{}
		s := NewService(zap.NewNop().Sugar(), store, lab, &fakeSearch{results: results}, nil, c.chat, testConfig()).WithEvents(out)

		run, err := s.Start(context.Background(), idOf(1), idOf(3), Ask{})
		if err != nil {
			t.Fatal(err)
		}

		s.running.Wait()

		if run, _ = store.Run(context.Background(), run.ID); run.Status != c.status {
			t.Fatalf("%s: run ended %q: %s", name, run.Status, run.Error)
		}
		if want := []events.Event{{Kind: events.ResearchCompleted, OwnerID: idOf(1), LabID: idOf(3)}}; !slices.Equal(out.got, want) {
			t.Errorf("%s: told %+v, want %+v", name, out.got, want)
		}
	}
}

type refuses struct{}

func (refuses) Stream(context.Context, llm.Request, func(string) error) (llm.Response, error) {
	return llm.Response{}, llm.ErrAuth
}

func (refuses) Model() string { return "locked" }

// waits holds the planning call until its context ends.
type waits struct{ asked chan struct{} }

func (w waits) Stream(ctx context.Context, _ llm.Request, _ func(string) error) (llm.Response, error) {
	close(w.asked)
	<-ctx.Done()

	return llm.Response{}, ctx.Err()
}

func (waits) Model() string { return "slow" }

func TestARunAShutdownStoppedIsNotTold(t *testing.T) {
	lab := &fakeLabs{lab: labs.Detail{Lab: labs.Lab{ID: idOf(3), Name: "Go", Engines: []string{"brave"}}}}
	out, chat := &told{}, waits{asked: make(chan struct{})}
	s := NewService(zap.NewNop().Sugar(), newMemStore(), lab, &fakeSearch{}, nil, chat, testConfig()).WithEvents(out)

	if _, err := s.Start(context.Background(), idOf(1), idOf(3), Ask{}); err != nil {
		t.Fatal(err)
	}

	<-chat.asked

	if err := s.Shutdown(context.Background()); err != nil || len(out.got) != 0 {
		t.Errorf("told %+v, %v", out.got, err)
	}
}

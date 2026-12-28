package threads

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
	"web-crawler/internal/answer"
	"web-crawler/internal/brain"
	"web-crawler/internal/harness"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/retrieval"
	"web-crawler/internal/topicagent"
	"web-crawler/internal/weblookup"

	"github.com/google/uuid"
)

// Compile-time checks guaranteeing 100% signature compatibility with real services.
var (
	_ BrainService     = (*brain.Service)(nil)
	_ AnswerService    = (*answer.Service)(nil)
	_ Searcher         = (*retrieval.Retriever)(nil)
	_ WebLookupService = (*weblookup.Service)(nil)
	_ CounterService   = (*weblookup.Service)(nil)
	_ TopicCreator     = (*labs.Service)(nil)
	_ IntentSetter     = (*topicagent.Service)(nil)
)

type memStore struct {
	mu      sync.Mutex
	threads map[uuid.UUID]Thread
	turns   map[uuid.UUID][]Turn
}

func newMemStore() *memStore {
	return &memStore{
		threads: make(map[uuid.UUID]Thread),
		turns:   make(map[uuid.UUID][]Turn),
	}
}

func (m *memStore) ListThreads(_ context.Context, ownerID string, limit int) ([]Thread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := []Thread{}
	for _, t := range m.threads {
		if t.OwnerID != ownerID {
			continue
		}
		turns := m.turns[t.ID]
		t.TurnCount = len(turns)
		t.SourceCount = len(BuildEvidenceRail(turns).Sources)
		out = append(out, t)
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (m *memStore) CreateThread(_ context.Context, t Thread) (Thread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	t.IncludeTags = slices.Clone(nonNilStrings(t.IncludeTags))
	t.ExcludeTags = slices.Clone(nonNilStrings(t.ExcludeTags))
	m.threads[t.ID] = t
	return t, nil
}

func (m *memStore) GetThread(_ context.Context, ownerID string, threadID uuid.UUID) (Thread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	t, ok := m.threads[threadID]
	if !ok || t.OwnerID != ownerID {
		return Thread{}, ErrNotFound
	}
	t.IncludeTags = slices.Clone(nonNilStrings(t.IncludeTags))
	t.ExcludeTags = slices.Clone(nonNilStrings(t.ExcludeTags))
	return t, nil
}

func (m *memStore) DeleteThread(_ context.Context, ownerID string, threadID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	t, ok := m.threads[threadID]
	if !ok || t.OwnerID != ownerID {
		return ErrNotFound
	}
	delete(m.threads, threadID)
	delete(m.turns, threadID)
	return nil
}

func (m *memStore) UpdateThreadScope(_ context.Context, ownerID string, threadID uuid.UUID, scope ScopeUpdate) (Thread, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	t, ok := m.threads[threadID]
	if !ok || t.OwnerID != ownerID {
		return Thread{}, ErrNotFound
	}
	t.IncludeTags = slices.Clone(nonNilStrings(scope.IncludeTags))
	t.ExcludeTags = slices.Clone(nonNilStrings(scope.ExcludeTags))
	t.MatchMode = scope.MatchMode
	if scope.IncludeTopicIDs != nil {
		t.IncludeTopicIDs = slices.Clone(*scope.IncludeTopicIDs)
	}
	t.UpdatedAt = time.Now().UTC()
	m.threads[threadID] = t
	return t, nil
}

func (m *memStore) UpdateThreadTitle(_ context.Context, ownerID string, threadID uuid.UUID, title string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	t, ok := m.threads[threadID]
	if !ok || t.OwnerID != ownerID {
		return ErrNotFound
	}
	t.Title = title
	t.UpdatedAt = time.Now().UTC()
	m.threads[threadID] = t
	return nil
}

func (m *memStore) SetThreadTopic(_ context.Context, ownerID string, threadID uuid.UUID, topicID uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	t, ok := m.threads[threadID]
	if !ok || t.OwnerID != ownerID {
		return ErrNotFound
	}
	id := topicID
	t.TopicID = &id
	t.UpdatedAt = time.Now().UTC()
	m.threads[threadID] = t
	return nil
}

func (m *memStore) ListTurns(_ context.Context, threadID uuid.UUID) ([]Turn, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	list := m.turns[threadID]
	out := make([]Turn, len(list))
	copy(out, list)
	return out, nil
}

func (m *memStore) GetTurn(_ context.Context, threadID, turnID uuid.UUID) (Turn, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, turn := range m.turns[threadID] {
		if turn.ID == turnID {
			return turn, nil
		}
	}
	return Turn{}, ErrTurnNotFound
}

func (m *memStore) AppendTurn(_ context.Context, turn Turn) (Turn, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	t, ok := m.threads[turn.ThreadID]
	if !ok {
		return Turn{}, ErrNotFound
	}
	turn.Seq = len(m.turns[turn.ThreadID]) + 1
	if turn.CreatedAt.IsZero() {
		turn.CreatedAt = time.Now().UTC()
	}
	m.turns[turn.ThreadID] = append(m.turns[turn.ThreadID], turn)
	t.UpdatedAt = turn.CreatedAt
	m.threads[turn.ThreadID] = t
	return turn, nil
}

func (m *memStore) UpdateTurnCompare(_ context.Context, threadID, turnID uuid.UUID, cmp answer.CompareResult) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	list := m.turns[threadID]
	for i := range list {
		if list[i].ID == turnID {
			copied := cmp
			list[i].Compare = &copied
			m.turns[threadID] = list
			return nil
		}
	}
	return ErrTurnNotFound
}

func (m *memStore) UpdateTurnEpistemicStamp(_ context.Context, turnID uuid.UUID, stamp TurnEpistemicStamp) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for threadID, list := range m.turns {
		for i := range list {
			if list[i].ID == turnID {
				copied := stamp
				copied.SecondOpinions = slices.Clone(stamp.SecondOpinions)
				list[i].EpistemicStamp = &copied
				m.turns[threadID] = list
				return nil
			}
		}
	}
	return ErrTurnNotFound
}

type fakeBrain struct {
	mu           sync.Mutex
	resolution   brain.ScopeResolution
	lastFilter   brain.ScopeFilter
	pageTags     map[string][]string
	topicTags    map[uuid.UUID][]string
	taggedPages  map[uuid.UUID][]string
	resolveCalls int
}

func newFakeBrain(res brain.ScopeResolution) *fakeBrain {
	return &fakeBrain{
		resolution:  res,
		pageTags:    make(map[string][]string),
		topicTags:   make(map[uuid.UUID][]string),
		taggedPages: make(map[uuid.UUID][]string),
	}
}

func (f *fakeBrain) Resolve(_ context.Context, _ string, filter brain.ScopeFilter) (brain.ScopeResolution, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolveCalls++
	f.lastFilter = filter
	return f.resolution, nil
}

func (f *fakeBrain) SetPageTags(_ context.Context, _ string, pageURL string, tags []string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	norm := nonNilStrings(brain.NormalizeTags(tags))
	f.pageTags[pageURL] = norm
	return norm, nil
}

func (f *fakeBrain) SetTopicTags(_ context.Context, _ string, topicID uuid.UUID, tags []string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	norm := nonNilStrings(brain.NormalizeTags(tags))
	f.topicTags[topicID] = norm
	return norm, nil
}

func (f *fakeBrain) TagPage(_ context.Context, _ string, topicID uuid.UUID, pageURL, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.taggedPages[topicID] = append(f.taggedPages[topicID], pageURL)
	return nil
}

type fakeAnswer struct {
	mu             sync.Mutex
	res            answer.Result
	err            error
	verifying      bool
	verification   answer.Verification
	decomposeRes   answer.DecomposeResult
	decomposeErr   error
	compareRes     answer.CompareResult
	compareErr     error
	answerCalls    int
	decomposeCalls int
	compareCalls   int
	lastReq        answer.Request
	lastDriverID   string
}

func (f *fakeAnswer) Answer(ctx context.Context, req answer.Request, _ answer.Events) (answer.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answerCalls++
	f.lastReq = req
	f.lastDriverID = harness.DriverIDFrom(ctx)
	if f.err != nil {
		return answer.Result{}, f.err
	}
	return f.res, nil
}

func (f *fakeAnswer) Verify(_ context.Context, _ answer.Result, _ answer.VerifyEvents) (answer.Verification, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.verification, nil
}

func (f *fakeAnswer) Verifying() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.verifying
}

func (f *fakeAnswer) Decompose(ctx context.Context, req answer.Request) (answer.DecomposeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.decomposeCalls++
	f.lastReq = req
	f.lastDriverID = harness.DriverIDFrom(ctx)
	if f.decomposeErr != nil {
		return answer.DecomposeResult{}, f.decomposeErr
	}
	return f.decomposeRes, nil
}

func (f *fakeAnswer) Compare(_ context.Context, req answer.Request) (answer.CompareResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.compareCalls++
	f.lastReq = req
	if f.compareErr != nil {
		return answer.CompareResult{}, f.compareErr
	}
	return f.compareRes, nil
}

type fakeSearcher struct {
	mu      sync.Mutex
	results []retrieval.Result
	err     error
	calls   int
	lastReq retrieval.Request
}

func (f *fakeSearcher) Search(_ context.Context, req retrieval.Request) ([]retrieval.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.lastReq = req
	return f.results, f.err
}

type fakeWebLookup struct {
	mu           sync.Mutex
	urls         []string
	lookErr      error
	lookCalls    int
	lastQuery    string
	counterRes   weblookup.CounterResult
	counterErr   error
	counterCalls int
	lastCounter  weblookup.CounterRequest
}

func (f *fakeWebLookup) Look(_ context.Context, _, question string, _ weblookup.Events) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookCalls++
	f.lastQuery = question
	if f.lookErr != nil {
		return nil, f.lookErr
	}
	return f.urls, nil
}

func (f *fakeWebLookup) FindCounter(_ context.Context, _ string, req weblookup.CounterRequest) (weblookup.CounterResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counterCalls++
	f.lastCounter = req
	if f.counterErr != nil {
		return weblookup.CounterResult{}, f.counterErr
	}
	return f.counterRes, nil
}

type fakeTopics struct {
	mu             sync.Mutex
	createdID      uuid.UUID
	createCalls    int
	lastName       string
	lastDesc       string
	addSourcesErr  error
	addedSources   []labs.SourceRequest
	intentCalls    int
	lastIntent     string
	lastCustomText string
}

func (f *fakeTopics) Create(_ context.Context, _, name, topic string, _ []labs.SourceRequest, _ []string) (labs.Detail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.createCalls++
	f.lastName = name
	f.lastDesc = topic
	if f.createdID == uuid.Nil {
		f.createdID = uuid.New()
	}
	return labs.Detail{Lab: labs.Lab{ID: f.createdID.String(), Name: name, Topic: topic}}, nil
}

func (f *fakeTopics) AddSources(_ context.Context, _, _ string, sources []labs.SourceRequest) (labs.Detail, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.addedSources = append(f.addedSources, sources...)
	if f.addSourcesErr != nil {
		return labs.Detail{}, f.addSourcesErr
	}
	return labs.Detail{}, nil
}

func (f *fakeTopics) SetIntent(_ context.Context, _, _, preset, custom string) (topicagent.Intent, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.intentCalls++
	f.lastIntent = preset
	f.lastCustomText = custom
	return topicagent.NormalizeIntent(preset, custom)
}

type fakeChat struct {
	mu    sync.Mutex
	reply string
	calls int
}

func (f *fakeChat) Stream(_ context.Context, _ llm.Request, _ func(string) error) (llm.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return llm.Response{Text: f.reply}, nil
}

func (f *fakeChat) Model() string { return "fake-chat" }

func TestParseInlineTags(t *testing.T) {
	t.Parallel()

	clean, inc, exc := ParseInlineTags("What is Raft consensus? #Distributed, #systems -#draft.")
	if clean != "What is Raft consensus?" {
		t.Fatalf("clean = %q", clean)
	}
	if !slices.Equal(inc, []string{"distributed", "systems"}) {
		t.Fatalf("inc = %v", inc)
	}
	if !slices.Equal(exc, []string{"draft"}) {
		t.Fatalf("exc = %v", exc)
	}

	// Non-tag tokens like C# stay intact.
	clean2, inc2, exc2 := ParseInlineTags("How does C# async work?")
	if clean2 != "How does C# async work?" || len(inc2) != 0 || len(exc2) != 0 {
		t.Fatalf("got clean=%q inc=%v exc=%v", clean2, inc2, exc2)
	}
}

func TestThreadCRUDAndOwnership(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newMemStore()
	svc := NewService(Deps{Store: store})

	ownerA := uuid.NewString()
	ownerB := uuid.NewString()

	created, err := svc.Create(ctx, ownerA, CreateRequest{
		Title:       "  Consensus Study  ",
		IncludeTags: []string{"#Distributed", "raft"},
		ExcludeTags: []string{"Draft"},
		MatchMode:   "all",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Title != "Consensus Study" || created.MatchMode != brain.MatchAll {
		t.Fatalf("unexpected thread: %+v", created)
	}
	if !slices.Equal(created.IncludeTags, []string{"distributed", "raft"}) {
		t.Fatalf("IncludeTags = %v", created.IncludeTags)
	}

	// Ownership isolation: ownerB cannot read, update, or delete ownerA's thread.
	if _, err := svc.Get(ctx, ownerB, created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner Get err = %v, want ErrNotFound", err)
	}
	if _, err := svc.UpdateScope(ctx, ownerB, created.ID, ScopeUpdate{IncludeTags: []string{"x"}, MatchMode: "any"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner UpdateScope err = %v, want ErrNotFound", err)
	}
	if err := svc.Delete(ctx, ownerB, created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other owner Delete err = %v, want ErrNotFound", err)
	}

	updated, err := svc.UpdateScope(ctx, ownerA, created.ID, ScopeUpdate{IncludeTags: []string{"systems"}, ExcludeTags: []string{"old"}, MatchMode: "any"})
	if err != nil {
		t.Fatalf("UpdateScope: %v", err)
	}
	if !slices.Equal(updated.IncludeTags, []string{"systems"}) || !slices.Equal(updated.ExcludeTags, []string{"old"}) || updated.MatchMode != brain.MatchAny {
		t.Fatalf("updated scope mismatch: %+v", updated)
	}

	list, err := svc.List(ctx, ownerA, 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %d, err = %v", len(list), err)
	}

	if err := svc.Delete(ctx, ownerA, created.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := svc.Get(ctx, ownerA, created.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Delete err = %v, want ErrNotFound", err)
	}
}

func TestAskEmptyScopeZeroLLMAndNoAutoWebLookup(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newMemStore()
	br := newFakeBrain(brain.ScopeResolution{
		Scoped:        true,
		MatchingPages: 0,
		PageURLs:      []string{},
		Summary:       "#quantum · 0 sources",
	})
	ans := &fakeAnswer{}
	web := &fakeWebLookup{urls: []string{"https://example.com/should-not-fetch"}}
	chat := &fakeChat{reply: "should not rewrite"}
	topics := &fakeTopics{}

	svc := NewService(Deps{
		Store:     store,
		Brain:     br,
		Answer:    ans,
		WebLookup: web,
		Topics:    topics,
		Chat:      chat,
	})

	owner := uuid.NewString()
	th, err := svc.Create(ctx, owner, CreateRequest{IncludeTags: []string{"quantum"}})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	turn, err := svc.Ask(ctx, owner, th.ID, AskRequest{Question: "How does quantum error correction work? -#noise"})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}

	if !turn.Weak || !turn.Abstained || !turn.NeedsWebLookup {
		t.Fatalf("expected weak=true abstained=true needs_web_lookup=true, got %+v", turn)
	}
	if len(turn.SuggestedTags) == 0 {
		t.Fatalf("expected suggested_tags to be populated")
	}
	if ans.answerCalls != 0 || ans.decomposeCalls != 0 || chat.calls != 0 {
		t.Fatalf("expected ZERO LLM calls on empty scope, got answer=%d decompose=%d chat=%d", ans.answerCalls, ans.decomposeCalls, chat.calls)
	}
	if web.lookCalls != 0 || topics.createCalls != 0 {
		t.Fatalf("STRICT USER-CHOICE VIOLATION: web=%d topics=%d", web.lookCalls, topics.createCalls)
	}
	if !slices.Equal(br.lastFilter.IncludeTags, []string{"quantum"}) || !slices.Equal(br.lastFilter.ExcludeTags, []string{"noise"}) {
		t.Fatalf("expected merged inline tags in brain filter, got %+v", br.lastFilter)
	}

	// Untitled thread should be auto-titled from turn 1's cleaned question.
	loaded, err := svc.Get(ctx, owner, th.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if loaded.Title != "How does quantum error correction work?" {
		t.Fatalf("auto-title = %q", loaded.Title)
	}
}

func TestAskWeakAnswerNeverAutoFetchesWeb(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newMemStore()
	ans := &fakeAnswer{
		res: answer.Result{
			Answer: "Sources do not clearly cover this.",
			Weak:   true,
			Sources: []answer.Source{
				{N: 1, Result: retrieval.Result{URL: "https://example.com/weak", Title: "Weak", Snippet: "unrelated"}},
			},
			Cited: []int{},
			Model: "test-model",
		},
	}
	web := &fakeWebLookup{urls: []string{"https://example.com/web"}}
	svc := NewService(Deps{Store: store, Answer: ans, WebLookup: web})

	owner := uuid.NewString()
	th, _ := svc.Create(ctx, owner, CreateRequest{})

	turn, err := svc.Ask(ctx, owner, th.ID, AskRequest{Question: "Napoleon history"})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}
	if !turn.Weak || !turn.NeedsWebLookup {
		t.Fatalf("expected weak & needs_web_lookup=true, got %+v", turn)
	}
	if !slices.Equal(turn.SuggestedTags, []string{"napoleon", "history"}) {
		t.Fatalf("SuggestedTags = %v", turn.SuggestedTags)
	}
	if web.lookCalls != 0 {
		t.Fatalf("web lookup must NOT be called automatically on weak answer")
	}
}

func TestAskAutoRouteFollowUpAndSearchOnly(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newMemStore()
	br := newFakeBrain(brain.ScopeResolution{
		Scoped:        false,
		MatchingPages: 3,
		Summary:       "All knowledge (3 sources)",
	})
	pub := time.Date(2025, 3, 1, 0, 0, 0, 0, time.UTC)
	ans := &fakeAnswer{
		verifying: true,
		res: answer.Result{
			Answer: "Raft elects a leader using randomized timeouts [1].",
			Sources: []answer.Source{
				{
					N:         1,
					Published: &pub,
					Result:    retrieval.Result{URL: "https://raft.github.io/paper", Host: "raft.github.io", Title: "Raft Paper", Snippet: "Raft elects a leader using randomized timeouts."},
				},
			},
			Cited: []int{1},
			Model: "test-model",
		},
		verification: answer.Verification{
			Claims: []answer.Claim{
				{Text: "Raft elects a leader using randomized timeouts.", Cites: []int{1}, Verdict: answer.Supported},
			},
			Abstain: &answer.Abstain{Recommend: false, VerifiedShare: 1.0},
		},
		decomposeRes: answer.DecomposeResult{
			Question:   "Compare Raft and Paxos latency and fault tolerance",
			Decomposed: true,
			Answer:     "Raft is simpler [1] while Paxos allows flexible quorums [2].",
			Hops: []answer.SubHop{
				{Index: 1, Question: "How does Raft handle faults?", Status: answer.HopSupported, VerifiedCount: 2, SupportedCount: 2},
				{Index: 2, Question: "How does Paxos handle faults?", Status: answer.HopSupported, VerifiedCount: 1, SupportedCount: 1},
			},
			Sources: []answer.Source{
				{N: 1, Result: retrieval.Result{URL: "https://raft.github.io/paper", Host: "raft.github.io", Title: "Raft Paper"}},
				{N: 2, Result: retrieval.Result{URL: "https://paxos.example/spec", Host: "paxos.example", Title: "Paxos Spec"}},
			},
			Model: "test-model",
		},
	}
	searcher := &fakeSearcher{
		results: []retrieval.Result{
			{URL: "https://raft.github.io/notes", Host: "raft.github.io", Title: "Raft Notes", Snippet: "Consensus notes"},
		},
	}
	chat := &fakeChat{reply: "Raft leader election failover latency"}

	svc := NewService(Deps{
		Store:    store,
		Brain:    br,
		Answer:   ans,
		Searcher: searcher,
		Chat:     chat,
	})

	owner := uuid.NewString()
	th, _ := svc.Create(ctx, owner, CreateRequest{})

	// Turn 1: simple single-fact -> ModeAnswer, 0 rewrite calls.
	t1, err := svc.Ask(ctx, owner, th.ID, AskRequest{Question: "How does Raft elect a leader?"})
	if err != nil {
		t.Fatalf("Turn 1 Ask: %v", err)
	}
	if t1.RoutedMode != ModeAnswer || t1.NeedsWebLookup || chat.calls != 0 || ans.answerCalls != 1 || ans.lastReq.OwnerID != owner {
		t.Fatalf("Turn 1 unexpected: mode=%s needsWeb=%v chat=%d ans=%d owner=%q", t1.RoutedMode, t1.NeedsWebLookup, chat.calls, ans.answerCalls, ans.lastReq.OwnerID)
	}

	// Turn 2: anaphoric follow-up -> ContextualizeQuery triggers 1 chat call.
	t2, err := svc.Ask(ctx, owner, th.ID, AskRequest{Question: "What about its failover latency?"})
	if err != nil {
		t.Fatalf("Turn 2 Ask: %v", err)
	}
	if t2.ResolvedQuery != "Raft leader election failover latency" || chat.calls != 1 {
		t.Fatalf("Turn 2 rewrite failed: resolved=%q chatCalls=%d", t2.ResolvedQuery, chat.calls)
	}

	// Turn 3: comparative prompt -> auto-routed to ModeDecompose.
	t3, err := svc.Ask(ctx, owner, th.ID, AskRequest{Question: "Compare Raft and Paxos latency and fault tolerance"})
	if err != nil {
		t.Fatalf("Turn 3 Ask: %v", err)
	}
	if t3.RoutedMode != ModeDecompose || len(t3.Hops) != 2 || ans.decomposeCalls != 1 || ans.lastReq.OwnerID != owner {
		t.Fatalf("Turn 3 decompose unexpected: mode=%s hops=%d calls=%d owner=%q", t3.RoutedMode, len(t3.Hops), ans.decomposeCalls, ans.lastReq.OwnerID)
	}

	// Turn 4: SearchOnly -> KindSearch, ModeSearch, calls Searcher only.
	t4, err := svc.Ask(ctx, owner, th.ID, AskRequest{Question: "Raft implementation notes", SearchOnly: true})
	if err != nil {
		t.Fatalf("Turn 4 SearchOnly: %v", err)
	}
	if t4.Kind != KindSearch || t4.RoutedMode != ModeSearch || searcher.calls != 1 || len(t4.Sources) != 1 {
		t.Fatalf("Turn 4 search unexpected: %+v", t4)
	}

	// Verify deterministic EvidenceRail across all 4 turns.
	full, err := svc.Get(ctx, owner, th.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if full.TurnCount != 4 || full.SourceCount != 3 {
		t.Fatalf("TurnCount=%d SourceCount=%d, want 4 and 3", full.TurnCount, full.SourceCount)
	}
	// raft.github.io/paper was cited in turns 1, 2, and 3 -> must be first in rail!
	if full.Evidence.Sources[0].URL != "https://raft.github.io/paper" || !slices.Equal(full.Evidence.Sources[0].CitedInTurns, []int{1, 2, 3}) {
		t.Fatalf("top rail source = %+v", full.Evidence.Sources[0])
	}
	if full.Evidence.Sources[0].VerifiedCount != 2 {
		t.Fatalf("VerifiedCount = %d, want 2", full.Evidence.Sources[0].VerifiedCount)
	}
	// TotalVerified: turn 1 (1) + turn 2 (1) + turn 3 hops (2+1=3) = 5.
	if full.Evidence.TotalVerified != 5 || full.Evidence.TotalSupported != 5 {
		t.Fatalf("rail totals = verified:%d supported:%d", full.Evidence.TotalVerified, full.Evidence.TotalSupported)
	}
}

func TestFetchChallengeCompareAndPromote(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newMemStore()
	br := newFakeBrain(brain.ScopeResolution{Scoped: false})
	ans := &fakeAnswer{
		verifying: true,
		res: answer.Result{
			Answer: "Freshly fetched web evidence states X [1].",
			Sources: []answer.Source{
				{N: 1, Result: retrieval.Result{URL: "https://fresh.example/a", Host: "fresh.example", Title: "Fresh A"}},
			},
			Cited: []int{1},
			Model: "test-model",
		},
		verification: answer.Verification{
			Claims:  []answer.Claim{{Text: "Freshly fetched web evidence states X.", Cites: []int{1}, Verdict: answer.Supported}},
			Abstain: &answer.Abstain{Recommend: false},
		},
		compareRes: answer.CompareResult{
			Question: "Fresh topic",
			Baseline: answer.CompareArm{Mode: answer.CompareModeBaseline, Answer: "raw answer"},
			Harness:  answer.CompareArm{Mode: answer.CompareModeHarness, Answer: "verified answer", VerifiedClaims: 1, SupportedClaims: 1},
			Diff:     answer.CompareDiff{VerifiedSupportRate: 1.0, Summary: "Harness verified 1/1 claims supported (100%)"},
		},
	}
	web := &fakeWebLookup{
		urls: []string{"https://fresh.example/a", "https://fresh.example/b"},
		counterRes: weblookup.CounterResult{
			Claim: "X is always true",
			Findings: []weblookup.CounterFinding{
				{URL: "https://skeptic.example/1", Title: "Counter Study", Snippet: "Disputes X", Stance: weblookup.StanceChallenges, Reason: "Direct refutation"},
			},
		},
	}
	topics := &fakeTopics{addSourcesErr: labs.ErrCrawlingDisabled}

	svc := NewService(Deps{
		Store:     store,
		Brain:     br,
		Answer:    ans,
		WebLookup: web,
		Counter:   web,
		Topics:    topics,
		Intents:   topics,
	})

	owner := uuid.NewString()
	th, _ := svc.Create(ctx, owner, CreateRequest{IncludeTags: []string{"systems"}})

	// 1. Explicit FetchAndAnswer.
	fetched, err := svc.FetchAndAnswer(ctx, owner, th.ID, FetchRequest{
		Question: "Fresh topic",
		Tags:     []string{"#New-Tag", "fresh"},
	})
	if err != nil {
		t.Fatalf("FetchAndAnswer: %v", err)
	}
	if fetched.Turn.Kind != KindWebFetch || fetched.Turn.NeedsWebLookup {
		t.Fatalf("unexpected fetch turn: %+v", fetched.Turn)
	}
	if !ans.lastReq.Fresh || !ans.lastReq.LabOnly || ans.lastReq.OwnerID != owner || !slices.Equal(ans.lastReq.LabURLs, web.urls) {
		t.Fatalf("expected Fresh=true LabOnly=true OwnerID=owner LabURLs=fetchedURLs, got %+v", ans.lastReq)
	}
	if !slices.Equal(br.pageTags["https://fresh.example/a"], []string{"fresh", "new-tag"}) ||
		!slices.Equal(br.pageTags["https://fresh.example/b"], []string{"fresh", "new-tag"}) {
		t.Fatalf("expected every fetched URL to be tagged, got %+v", br.pageTags)
	}

	// 2. Explicit Challenge.
	counterTurn, err := svc.Challenge(ctx, owner, th.ID, ChallengeRequest{
		Claim:  "X is always true",
		TurnID: &fetched.Turn.ID,
	})
	if err != nil {
		t.Fatalf("Challenge: %v", err)
	}
	if counterTurn.Kind != KindCounter || len(counterTurn.Counter) != 1 || web.counterCalls != 1 {
		t.Fatalf("unexpected counter turn: %+v", counterTurn)
	}

	// 3. Explicit CompareTurn.
	cmpRes, err := svc.CompareTurn(ctx, owner, th.ID, fetched.Turn.ID)
	if err != nil {
		t.Fatalf("CompareTurn: %v", err)
	}
	if cmpRes.Diff.VerifiedSupportRate != 1.0 || ans.compareCalls != 1 || ans.lastReq.OwnerID != owner {
		t.Fatalf("unexpected compare result: %+v, asked as %q", cmpRes, ans.lastReq.OwnerID)
	}
	storedTurn, err := store.GetTurn(ctx, th.ID, fetched.Turn.ID)
	if err != nil || storedTurn.Compare == nil || storedTurn.Compare.Diff.Summary == "" {
		t.Fatalf("expected compare_json persisted on turn, got %+v err=%v", storedTurn.Compare, err)
	}

	// 4. Explicit PromoteToTopic.
	promoted, err := svc.PromoteToTopic(ctx, owner, th.ID, PromoteRequest{
		Name:         "Fresh Systems Topic",
		Description:  "Deep dive",
		Tags:         []string{"systems", "fresh"},
		IntentPreset: "frontier",
	})
	if err != nil {
		t.Fatalf("PromoteToTopic: %v", err)
	}
	if promoted.TopicID == uuid.Nil || promoted.Name != "Fresh Systems Topic" || promoted.SourcesLinked != 1 {
		t.Fatalf("unexpected PromoteResult: %+v", promoted)
	}
	if topics.intentCalls != 1 || topics.lastIntent != "frontier" {
		t.Fatalf("expected SetIntent(frontier), got calls=%d preset=%q", topics.intentCalls, topics.lastIntent)
	}
	if !slices.Equal(br.taggedPages[promoted.TopicID], []string{"https://fresh.example/a"}) {
		t.Fatalf("expected rail sources tagged to topic, got %v", br.taggedPages[promoted.TopicID])
	}

	// Thread must now be linked to promoted topic and carry counter findings in rail.
	reloaded, err := svc.Get(ctx, owner, th.ID)
	if err != nil {
		t.Fatalf("Get reloaded: %v", err)
	}
	if reloaded.TopicID == nil || *reloaded.TopicID != promoted.TopicID {
		t.Fatalf("expected thread.TopicID=%s, got %v", promoted.TopicID, reloaded.TopicID)
	}
	if len(reloaded.Evidence.Counters) != 1 || reloaded.Evidence.Counters[0].Stance != weblookup.StanceChallenges {
		t.Fatalf("expected counter in evidence rail, got %+v", reloaded.Evidence.Counters)
	}
}

func TestAutoTitleTruncatesTo72Runes(t *testing.T) {
	t.Parallel()

	longQ := strings.Repeat("consensus ", 15)
	title := autoTitle(longQ, autoTitleRunes)
	if utf8.RuneCountInString(title) > autoTitleRunes+1 {
		t.Fatalf("autoTitle too long (%d runes): %q", utf8.RuneCountInString(title), title)
	}
	if !strings.HasSuffix(title, "…") {
		t.Fatalf("expected ellipsis suffix, got %q", title)
	}
}

func TestConcurrentThreadAccessRaceFree(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newMemStore()
	ans := &fakeAnswer{
		res: answer.Result{
			Answer: "Concurrent answer [1].",
			Sources: []answer.Source{
				{N: 1, Result: retrieval.Result{URL: "https://example.com/race", Title: "Race"}},
			},
			Cited: []int{1},
			Model: "race-model",
		},
	}
	svc := NewService(Deps{Store: store, Answer: ans})
	owner := uuid.NewString()
	th, err := svc.Create(ctx, owner, CreateRequest{Title: "Race Thread"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			if n%2 == 0 {
				if _, err := svc.Ask(ctx, owner, th.ID, AskRequest{Question: "What is Go concurrency?"}); err != nil {
					t.Errorf("Ask: %v", err)
				}
			} else {
				if _, err := svc.Get(ctx, owner, th.ID); err != nil {
					t.Errorf("Get: %v", err)
				}
			}
		}(i)
	}
	wg.Wait()

	final, err := svc.Get(ctx, owner, th.ID)
	if err != nil || final.TurnCount != 4 {
		t.Fatalf("final TurnCount=%d err=%v, want 4", final.TurnCount, err)
	}
}

type fakeDriverChat struct {
	mu           sync.Mutex
	drivers      map[string]struct{ name, model, reply string }
	defaultID    string
	defaultName  string
	defaultModel string
	lastDriverID string
	lastPrompt   string
	calls        int
}

func (f *fakeDriverChat) Stream(ctx context.Context, req llm.Request, _ func(string) error) (llm.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	id := harness.DriverIDFrom(ctx)
	f.lastDriverID = id
	if len(req.Messages) > 0 {
		f.lastPrompt = req.Messages[0].Content
	}
	if spec, ok := f.drivers[id]; ok {
		return llm.Response{Text: spec.reply}, nil
	}
	return llm.Response{Text: "Default reply [1]."}, nil
}

func (f *fakeDriverChat) Model() string {
	return f.defaultModel
}

func (f *fakeDriverChat) ResolveDriverInfo(ctx context.Context) (driverID, driverName, model string) {
	id := harness.DriverIDFrom(ctx)
	if spec, ok := f.drivers[id]; ok {
		return id, spec.name, spec.model
	}
	return f.defaultID, f.defaultName, f.defaultModel
}

func TestAskAndAskStreamDriverSelectionAndEpistemicStamp(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newMemStore()
	drvUUID := uuid.NewString()
	chat := &fakeDriverChat{
		drivers: map[string]struct{ name, model, reply string }{
			drvUUID: {name: "Research Worker", model: "worker-model-v2", reply: "ok"},
		},
		defaultID:    harness.ServerDefaultDriverID,
		defaultName:  "Server Default",
		defaultModel: "server-model",
	}
	ans := &fakeAnswer{
		verifying: true,
		res: answer.Result{
			Answer: "Raft elects leaders [1] while Paxos uses quorums [2].",
			Sources: []answer.Source{
				{N: 1, Result: retrieval.Result{URL: "https://raft.github.io", Host: "raft.github.io", Title: "Raft", Snippet: "Raft elects leaders."}},
				{N: 2, Result: retrieval.Result{URL: "https://paxos.example", Host: "paxos.example", Title: "Paxos", Snippet: "Paxos uses quorums."}},
			},
			Cited: []int{1, 2},
			Model: "worker-model-v2",
		},
		verification: answer.Verification{
			Claims: []answer.Claim{
				{Text: "Raft elects leaders", Cites: []int{1}, Verdict: answer.Supported},
				{Text: "Paxos uses quorums", Cites: []int{2}, Verdict: answer.Unsupported},
			},
			Conflicts: []answer.Conflict{
				{A: 1, B: 2, About: "complexity", QuoteA: "understandable", QuoteB: "very simple"},
			},
		},
	}

	svc := NewService(Deps{Store: store, Answer: ans, Chat: chat})
	owner := uuid.NewString()
	th, err := svc.Create(ctx, owner, CreateRequest{Title: "Consensus"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	turn, err := svc.Ask(ctx, owner, th.ID, AskRequest{
		Question: "How does Raft elect a leader?",
		DriverID: drvUUID,
	})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}

	if ans.lastDriverID != drvUUID {
		t.Errorf("AnswerService saw driver_id = %q, want %q", ans.lastDriverID, drvUUID)
	}
	if turn.DriverID != drvUUID || turn.DriverName != "Research Worker" {
		t.Errorf("turn driver = (%q, %q), want (%q, Research Worker)", turn.DriverID, turn.DriverName, drvUUID)
	}
	if turn.EpistemicStamp == nil {
		t.Fatal("expected non-nil EpistemicStamp")
	}
	stamp := turn.EpistemicStamp
	if stamp.DriverID != drvUUID || stamp.DriverName != "Research Worker" || stamp.Model != "worker-model-v2" {
		t.Errorf("stamp provenance = %+v", stamp)
	}
	if stamp.CitedSources != 2 || stamp.IndependentTexts != 2 || stamp.GroundedRate != 0.5 || stamp.ConflictsFlagged != 1 {
		t.Errorf("stamp metrics = %+v, want cited=2 independent=2 rate=0.5 conflicts=1", stamp)
	}
	if stamp.VerifiedAt.IsZero() {
		t.Error("expected non-zero stamp.VerifiedAt")
	}

	// AskStream must also propagate driver_id and stamp the emitted turn.
	var finalEv *StreamEvent
	streamed, err := svc.AskStream(ctx, owner, th.ID, AskRequest{
		Question: "How does Raft log replication work?",
		DriverID: drvUUID,
	}, func(ev StreamEvent) {
		if ev.Type == EventTurn {
			evCopy := ev
			finalEv = &evCopy
		}
	})
	if err != nil {
		t.Fatalf("AskStream: %v", err)
	}
	if streamed.DriverID != drvUUID || streamed.DriverName != "Research Worker" || streamed.EpistemicStamp == nil {
		t.Errorf("streamed turn driver/stamp = %+v", streamed)
	}
	if finalEv == nil || finalEv.Turn == nil || finalEv.Turn.DriverID != drvUUID || finalEv.Turn.EpistemicStamp == nil {
		t.Errorf("emitted final turn event missing driver/stamp: %+v", finalEv)
	}
}

func TestSecondOpinionAppendsAndPersistsOnFrozenPack(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := newMemStore()
	drvA := uuid.NewString()
	drvB := uuid.NewString()
	chat := &fakeDriverChat{
		drivers: map[string]struct{ name, model, reply string }{
			drvA: {name: "Driver A", model: "model-a", reply: "Agree with [1] and note conflict with [2]."},
			drvB: {name: "Driver B", model: "model-b", reply: "Only [1] is decisive; [9] is invalid."},
		},
		defaultID:    harness.ServerDefaultDriverID,
		defaultName:  "Server Default",
		defaultModel: "server-model",
	}
	ans := &fakeAnswer{
		res: answer.Result{
			Answer: "Initial synthesis [1].",
			Sources: []answer.Source{
				{N: 1, Result: retrieval.Result{URL: "https://one.example", Host: "one.example", Title: "Source One", Snippet: "Snippet one."}},
				{N: 2, Result: retrieval.Result{URL: "https://two.example", Host: "two.example", Title: "Source Two", Snippet: "Snippet two."}},
			},
			Cited: []int{1},
			Model: "server-model",
		},
		verifying: true,
		verification: answer.Verification{
			Conflicts: []answer.Conflict{
				{A: 1, B: 2, About: "latency", QuoteA: "10ms", QuoteB: "50ms"},
			},
		},
	}

	svc := NewService(Deps{Store: store, Answer: ans, Chat: chat})
	owner := uuid.NewString()
	otherOwner := uuid.NewString()

	th, err := svc.Create(ctx, owner, CreateRequest{Title: "Frozen Test"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	turn, err := svc.Ask(ctx, owner, th.ID, AskRequest{Question: "What is the latency?"})
	if err != nil {
		t.Fatalf("Ask: %v", err)
	}

	// Non-owner must be rejected with ErrNotFound.
	if _, err := svc.SecondOpinion(ctx, otherOwner, th.ID.String(), turn.ID.String(), drvA); !errors.Is(err, ErrNotFound) {
		t.Fatalf("non-owner SecondOpinion err = %v, want ErrNotFound", err)
	}

	op1, err := svc.SecondOpinion(ctx, owner, th.ID.String(), turn.ID.String(), drvA)
	if err != nil {
		t.Fatalf("SecondOpinion 1: %v", err)
	}
	if op1.DriverID != drvA || op1.DriverName != "Driver A" || op1.Model != "model-a" {
		t.Errorf("op1 provenance = %+v", op1)
	}
	if op1.CitedSources != 2 || op1.GroundedRate != 1.0 || op1.ConflictsFlagged != 1 {
		t.Errorf("op1 metrics = %+v", op1)
	}
	if !strings.Contains(chat.lastPrompt, "Snippet one.") || !strings.Contains(chat.lastPrompt, "10ms") {
		t.Errorf("expected frozen evidence pack in prompt, got:\n%s", chat.lastPrompt)
	}

	op2, err := svc.SecondOpinion(ctx, owner, th.ID.String(), turn.ID.String(), drvB)
	if err != nil {
		t.Fatalf("SecondOpinion 2: %v", err)
	}
	if op2.DriverID != drvB || op2.CitedSources != 1 || op2.GroundedRate != 0.5 {
		t.Errorf("op2 = %+v", op2)
	}

	reloaded, err := svc.Get(ctx, owner, th.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(reloaded.Turns) != 1 || reloaded.Turns[0].EpistemicStamp == nil {
		t.Fatalf("reloaded turn missing epistemic stamp: %+v", reloaded.Turns)
	}
	opinions := reloaded.Turns[0].EpistemicStamp.SecondOpinions
	if len(opinions) != 2 || opinions[0].ID != op1.ID || opinions[1].ID != op2.ID {
		t.Fatalf("persisted second opinions = %+v, want [op1, op2]", opinions)
	}
}

func TestNullableDriverUUID(t *testing.T) {
	t.Parallel()

	valid := uuid.NewString()
	cases := []struct {
		in   string
		want any
	}{
		{"", nil},
		{"   ", nil},
		{"default", nil},
		{harness.ServerDefaultDriverID, nil},
		{"not-a-uuid", nil},
		{uuid.Nil.String(), nil},
		{valid, valid},
	}

	for _, tc := range cases {
		if got := nullableDriverUUID(tc.in); got != tc.want {
			t.Errorf("nullableDriverUUID(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

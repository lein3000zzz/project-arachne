package threads

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"web-crawler/internal/answer"
	"web-crawler/internal/brain"
	"web-crawler/internal/llm"
	"web-crawler/internal/retrieval"
)

type streamingFakeAnswer struct {
	mu             sync.Mutex
	res            answer.Result
	deltas         []string
	err            error
	verifying      bool
	verification   answer.Verification
	decomposeRes   answer.DecomposeResult
	decomposeErr   error
	answerCalls    int
	decomposeCalls int
	verifyCalls    int
	lastReq        answer.Request
	onDeltaHook    func(i int)
}

func (f *streamingFakeAnswer) Answer(ctx context.Context, req answer.Request, events answer.Events) (answer.Result, error) {
	f.mu.Lock()
	f.answerCalls++
	f.lastReq = req
	res := f.res
	deltas := slices.Clone(f.deltas)
	err := f.err
	hook := f.onDeltaHook
	f.mu.Unlock()

	if err != nil {
		return answer.Result{}, err
	}

	if events.Sources != nil {
		if cbErr := events.Sources(res.Sources); cbErr != nil {
			return answer.Result{}, cbErr
		}
	}

	var b strings.Builder
	for i, chunk := range deltas {
		if hook != nil {
			hook(i)
		}
		if err := ctx.Err(); err != nil {
			return answer.Result{}, err
		}
		b.WriteString(chunk)
		if events.Delta != nil {
			if cbErr := events.Delta(chunk); cbErr != nil {
				return answer.Result{}, cbErr
			}
		}
	}

	if len(deltas) > 0 && res.Answer == "" {
		res.Answer = b.String()
	}
	return res, nil
}

func (f *streamingFakeAnswer) Verify(_ context.Context, _ answer.Result, _ answer.VerifyEvents) (answer.Verification, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verifyCalls++
	return f.verification, nil
}

func (f *streamingFakeAnswer) Verifying() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.verifying
}

func (f *streamingFakeAnswer) Decompose(_ context.Context, req answer.Request) (answer.DecomposeResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.decomposeCalls++
	f.lastReq = req
	if f.decomposeErr != nil {
		return answer.DecomposeResult{}, f.decomposeErr
	}
	return f.decomposeRes, nil
}

func (f *streamingFakeAnswer) Compare(_ context.Context, _ answer.Request) (answer.CompareResult, error) {
	return answer.CompareResult{}, nil
}

type fakeStreamChat struct {
	mu    sync.Mutex
	reply string
	calls int
}

func (c *fakeStreamChat) Model() string { return "fake-chat" }

func (c *fakeStreamChat) Stream(_ context.Context, _ llm.Request, onDelta func(string) error) (llm.Response, error) {
	c.mu.Lock()
	c.calls++
	reply := c.reply
	c.mu.Unlock()

	if onDelta != nil && reply != "" {
		if err := onDelta(reply); err != nil {
			return llm.Response{}, err
		}
	}
	return llm.Response{Text: reply}, nil
}

func TestAskStreamFullLifecycleAndEvidenceRail(t *testing.T) {
	t.Parallel()

	store := newMemStore()
	br := newFakeBrain(brain.ScopeResolution{
		Scoped:        true,
		MatchingPages: 2,
		PageURLs:      []string{"https://raft.github.io/paper", "https://mit.edu/raft"},
		Summary:       "2 pages tagged #distributed",
	})
	ans := &streamingFakeAnswer{
		res: answer.Result{
			Answer: "Raft elects a leader via randomized timeouts [1] and replicates logs [2].",
			Model:  "test-llm",
			Cited:  []int{1, 2},
			Sources: []answer.Source{
				{N: 1, InLab: true, Result: retrieval.Result{URL: "https://raft.github.io/paper", Title: "Raft Paper", Host: "raft.github.io"}},
				{N: 2, InLab: true, Result: retrieval.Result{URL: "https://mit.edu/raft", Title: "MIT Raft Notes", Host: "mit.edu"}},
			},
		},
		deltas:    []string{"Raft elects ", "a leader via randomized timeouts [1] ", "and replicates logs [2]."},
		verifying: true,
		verification: answer.Verification{
			Claims: []answer.Claim{
				{Text: "Raft elects a leader via randomized timeouts [1].", Cites: []int{1}, Verdict: answer.Supported},
				{Text: "Raft replicates logs [2].", Cites: []int{2}, Verdict: answer.Supported},
			},
		},
	}
	wl := &fakeWebLookup{}

	svc := NewService(Deps{
		Store:     store,
		Brain:     br,
		Answer:    ans,
		WebLookup: wl,
	})

	thread, err := svc.Create(context.Background(), "u1", CreateRequest{IncludeTags: []string{"distributed"}})
	if err != nil {
		t.Fatal(err)
	}

	var events []StreamEvent
	turn, err := svc.AskStream(context.Background(), "u1", thread.ID, AskRequest{
		Question: "How does Raft elect a leader?",
	}, func(ev StreamEvent) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("AskStream: %v", err)
	}

	if wl.lookCalls != 0 {
		t.Fatalf("web lookup must never auto-run; got %d calls", wl.lookCalls)
	}

	// Verify exact event ordering: retrieving -> answering -> 3 tokens -> verifying -> turn.
	wantTypes := []string{EventStage, EventStage, EventToken, EventToken, EventToken, EventStage, EventTurn}
	if len(events) != len(wantTypes) {
		t.Fatalf("got %d events (%+v), want %d", len(events), events, len(wantTypes))
	}
	for i, wt := range wantTypes {
		if events[i].Type != wt {
			t.Errorf("event[%d].Type = %q, want %q", i, events[i].Type, wt)
		}
	}

	if events[0].Stage != StageRetrieving || !strings.Contains(events[0].Detail, "2 pages tagged #distributed") {
		t.Errorf("retrieving stage = %+v", events[0])
	}
	if events[1].Stage != StageAnswering || events[1].Detail != "Reading 2 sources" {
		t.Errorf("answering stage = %+v", events[1])
	}
	joined := events[2].Text + events[3].Text + events[4].Text
	if joined != turn.AnswerText {
		t.Errorf("streamed text %q != turn.AnswerText %q", joined, turn.AnswerText)
	}
	if events[5].Stage != StageVerifying {
		t.Errorf("verifying stage = %+v", events[5])
	}

	finalEv := events[6]
	if finalEv.Turn == nil || finalEv.Rail == nil {
		t.Fatalf("final turn event missing turn or evidence rail: %+v", finalEv)
	}
	if finalEv.Turn.ID != turn.ID || finalEv.Turn.NeedsWebLookup {
		t.Errorf("final turn = %+v", finalEv.Turn)
	}
	if len(finalEv.Rail.Sources) != 2 || finalEv.Rail.TotalVerified != 2 || finalEv.Rail.TotalSupported != 2 {
		t.Errorf("final evidence rail = %+v", finalEv.Rail)
	}
}

func TestAskStreamFollowUpContextualizingStage(t *testing.T) {
	t.Parallel()

	store := newMemStore()
	chat := &fakeStreamChat{reply: "What are the latency tradeoffs of Raft consensus?"}
	ans := &streamingFakeAnswer{
		res: answer.Result{
			Answer: "Raft requires one RTT per log entry [1].",
			Model:  "test-llm",
			Cited:  []int{1},
			Sources: []answer.Source{
				{N: 1, Result: retrieval.Result{URL: "https://raft.github.io/paper", Title: "Raft Paper"}},
			},
		},
		deltas:    []string{"Raft requires ", "one RTT per log entry [1]."},
		verifying: false,
	}

	svc := NewService(Deps{Store: store, Answer: ans, Chat: chat})
	thread, err := svc.Create(context.Background(), "u1", CreateRequest{})
	if err != nil {
		t.Fatal(err)
	}

	// Turn 1: standalone question -> no contextualizing stage.
	var turn1Stages []string
	_, err = svc.AskStream(context.Background(), "u1", thread.ID, AskRequest{Question: "Explain Raft consensus"}, func(ev StreamEvent) {
		if ev.Type == EventStage {
			turn1Stages = append(turn1Stages, ev.Stage)
		}
	})
	if err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	if slices.Contains(turn1Stages, StageContextualizing) {
		t.Errorf("turn 1 should not emit contextualizing; stages=%v", turn1Stages)
	}
	if slices.Contains(turn1Stages, StageVerifying) {
		t.Errorf("verifying=false should not emit verifying stage; stages=%v", turn1Stages)
	}

	// Turn 2: pronoun follow-up -> emits contextualizing before retrieving.
	var turn2Stages []string
	var finalEv StreamEvent
	turn2, err := svc.AskStream(context.Background(), "u1", thread.ID, AskRequest{Question: "What about its latency?"}, func(ev StreamEvent) {
		if ev.Type == EventStage {
			turn2Stages = append(turn2Stages, ev.Stage)
		}
		if ev.Type == EventTurn {
			finalEv = ev
		}
	})
	if err != nil {
		t.Fatalf("turn 2: %v", err)
	}

	wantStages := []string{StageContextualizing, StageRetrieving, StageAnswering}
	if !slices.Equal(turn2Stages, wantStages) {
		t.Errorf("turn 2 stages = %v, want %v", turn2Stages, wantStages)
	}
	if turn2.ResolvedQuery != "What are the latency tradeoffs of Raft consensus?" {
		t.Errorf("turn2.ResolvedQuery = %q", turn2.ResolvedQuery)
	}
	if finalEv.Rail == nil || len(finalEv.Rail.Sources) != 1 || !slices.Equal(finalEv.Rail.Sources[0].CitedInTurns, []int{1, 2}) {
		t.Errorf("expected cumulative evidence rail across turns 1 and 2; got %+v", finalEv.Rail)
	}
}

func TestAskStreamDecomposeRouting(t *testing.T) {
	t.Parallel()

	store := newMemStore()
	ans := &streamingFakeAnswer{
		decomposeRes: answer.DecomposeResult{
			Answer: "Raft uses strong leaders while Paxos is leaderless [1][2].",
			Model:  "test-llm",
			Sources: []answer.Source{
				{N: 1, Result: retrieval.Result{URL: "https://raft.dev", Title: "Raft"}},
				{N: 2, Result: retrieval.Result{URL: "https://paxos.dev", Title: "Paxos"}},
			},
			Hops: []answer.SubHop{
				{Index: 1, Question: "How does Raft work?", Status: answer.HopSupported, VerifiedCount: 1, SupportedCount: 1},
				{Index: 2, Question: "How does Paxos work?", Status: answer.HopSupported, VerifiedCount: 1, SupportedCount: 1},
			},
		},
	}

	svc := NewService(Deps{Store: store, Answer: ans})
	thread, err := svc.Create(context.Background(), "u1", CreateRequest{})
	if err != nil {
		t.Fatal(err)
	}

	var stages []string
	var finalEv StreamEvent
	turn, err := svc.AskStream(context.Background(), "u1", thread.ID, AskRequest{
		Question: "Compare Raft vs Paxos consensus algorithms",
	}, func(ev StreamEvent) {
		if ev.Type == EventStage {
			stages = append(stages, ev.Stage)
		}
		if ev.Type == EventTurn {
			finalEv = ev
		}
	})
	if err != nil {
		t.Fatalf("AskStream decompose: %v", err)
	}

	if turn.RoutedMode != ModeDecompose || ans.decomposeCalls != 1 || ans.answerCalls != 0 {
		t.Fatalf("expected decompose routing; mode=%q decomposeCalls=%d answerCalls=%d", turn.RoutedMode, ans.decomposeCalls, ans.answerCalls)
	}
	if !slices.Equal(stages, []string{StageRetrieving, StageDecomposing}) {
		t.Errorf("decompose stages = %v, want [retrieving decomposing]", stages)
	}
	if finalEv.Turn == nil || len(finalEv.Turn.Hops) != 2 || finalEv.Rail == nil || len(finalEv.Rail.Sources) != 2 {
		t.Errorf("final decompose event = %+v", finalEv)
	}
}

func TestAskStreamEmptyScopeZeroLLMCalls(t *testing.T) {
	t.Parallel()

	store := newMemStore()
	br := newFakeBrain(brain.ScopeResolution{
		Scoped:        true,
		MatchingPages: 0,
		Summary:       "0 pages tagged #quantum",
	})
	ans := &streamingFakeAnswer{}
	chat := &fakeStreamChat{reply: "should not run"}
	wl := &fakeWebLookup{}

	svc := NewService(Deps{
		Store:     store,
		Brain:     br,
		Answer:    ans,
		Chat:      chat,
		WebLookup: wl,
	})

	thread, err := svc.Create(context.Background(), "u1", CreateRequest{IncludeTags: []string{"quantum"}})
	if err != nil {
		t.Fatal(err)
	}

	var events []StreamEvent
	turn, err := svc.AskStream(context.Background(), "u1", thread.ID, AskRequest{
		Question: "How does surface code error correction work?",
	}, func(ev StreamEvent) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("AskStream empty scope: %v", err)
	}

	if ans.answerCalls != 0 || ans.decomposeCalls != 0 || chat.calls != 0 || wl.lookCalls != 0 {
		t.Fatalf("expected 0 LLM and 0 web calls; got answer=%d decompose=%d chat=%d web=%d",
			ans.answerCalls, ans.decomposeCalls, chat.calls, wl.lookCalls)
	}
	if len(events) != 1 || events[0].Type != EventTurn {
		t.Fatalf("expected single turn event for empty scope; got %+v", events)
	}
	if !turn.NeedsWebLookup || !turn.Weak || !turn.Abstained || len(turn.SuggestedTags) == 0 {
		t.Errorf("empty scope turn missing gap card flags: %+v", turn)
	}
	if events[0].Turn == nil || !events[0].Turn.NeedsWebLookup || len(events[0].Turn.SuggestedTags) == 0 || events[0].Rail == nil {
		t.Errorf("empty scope turn event = %+v", events[0])
	}
}

func TestAskStreamNoSourcesSetsNeedsWebLookup(t *testing.T) {
	t.Parallel()

	store := newMemStore()
	ans := &streamingFakeAnswer{err: answer.ErrNoSources}
	wl := &fakeWebLookup{}

	svc := NewService(Deps{Store: store, Answer: ans, WebLookup: wl})
	thread, err := svc.Create(context.Background(), "u1", CreateRequest{})
	if err != nil {
		t.Fatal(err)
	}

	var events []StreamEvent
	turn, err := svc.AskStream(context.Background(), "u1", thread.ID, AskRequest{
		Question: "What is the boiling point of unobtainium?",
	}, func(ev StreamEvent) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("AskStream no sources: %v", err)
	}
	if wl.lookCalls != 0 {
		t.Fatalf("expected 0 web lookup calls; got %d", wl.lookCalls)
	}
	if !turn.NeedsWebLookup || !turn.Weak || !turn.Abstained || len(turn.SuggestedTags) == 0 {
		t.Errorf("expected gap card flags on ErrNoSources; got %+v", turn)
	}
	if len(events) != 2 || events[0].Stage != StageRetrieving || events[1].Type != EventTurn {
		t.Errorf("unexpected events on ErrNoSources: %+v", events)
	}
}

func TestAskStreamSearchOnly(t *testing.T) {
	t.Parallel()

	store := newMemStore()
	searcher := &fakeSearcher{
		results: []retrieval.Result{
			{URL: "https://go.dev/ref/mem", Title: "Go Memory Model", Host: "go.dev"},
		},
	}

	svc := NewService(Deps{Store: store, Searcher: searcher})
	thread, err := svc.Create(context.Background(), "u1", CreateRequest{})
	if err != nil {
		t.Fatal(err)
	}

	var events []StreamEvent
	turn, err := svc.AskStream(context.Background(), "u1", thread.ID, AskRequest{
		Question:   "Go memory model happens-before",
		SearchOnly: true,
	}, func(ev StreamEvent) {
		events = append(events, ev)
	})
	if err != nil {
		t.Fatalf("AskStream search only: %v", err)
	}

	if turn.Kind != KindSearch || turn.RoutedMode != ModeSearch || len(turn.Sources) != 1 || turn.NeedsWebLookup {
		t.Errorf("unexpected search turn: %+v", turn)
	}
	if len(events) != 2 || events[0].Stage != StageRetrieving || events[1].Type != EventTurn {
		t.Errorf("unexpected search events: %+v", events)
	}
	if events[1].Rail == nil || len(events[1].Rail.Sources) != 1 {
		t.Errorf("expected search source in evidence rail; got %+v", events[1].Rail)
	}

	// Empty search results set NeedsWebLookup + SuggestedTags.
	searcher.results = nil
	turn2, err := svc.AskStream(context.Background(), "u1", thread.ID, AskRequest{
		Question:   "nonexistent topic xyz",
		SearchOnly: true,
	}, nil)
	if err != nil {
		t.Fatalf("AskStream empty search: %v", err)
	}
	if !turn2.NeedsWebLookup || !turn2.Weak || len(turn2.SuggestedTags) == 0 {
		t.Errorf("empty search turn should set gap flags: %+v", turn2)
	}
}

func TestAskStreamCancellationAndConcurrency(t *testing.T) {
	t.Parallel()

	t.Run("context cancel stops streaming", func(t *testing.T) {
		store := newMemStore()
		ctx, cancel := context.WithCancel(context.Background())

		ans := &streamingFakeAnswer{
			res: answer.Result{
				Sources: []answer.Source{{N: 1, Result: retrieval.Result{URL: "https://a.dev"}}},
			},
			deltas: []string{"chunk-1 ", "chunk-2 ", "chunk-3"},
			onDeltaHook: func(i int) {
				if i == 1 {
					cancel()
				}
			},
		}

		svc := NewService(Deps{Store: store, Answer: ans})
		thread, err := svc.Create(context.Background(), "u1", CreateRequest{})
		if err != nil {
			t.Fatal(err)
		}

		var tokens []string
		_, err = svc.AskStream(ctx, "u1", thread.ID, AskRequest{Question: "Tell me about Go"}, func(ev StreamEvent) {
			if ev.Type == EventToken {
				tokens = append(tokens, ev.Text)
			}
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if len(tokens) != 1 || tokens[0] != "chunk-1 " {
			t.Errorf("expected streaming to stop after first chunk; got %v", tokens)
		}
	})

	t.Run("concurrent AskStream calls are race-free", func(t *testing.T) {
		store := newMemStore()
		ans := &streamingFakeAnswer{
			res: answer.Result{
				Cited:   []int{1},
				Sources: []answer.Source{{N: 1, Result: retrieval.Result{URL: "https://a.dev", Title: "A"}}},
			},
			deltas:    []string{"Hello ", "world [1]."},
			verifying: true,
			verification: answer.Verification{
				Claims: []answer.Claim{{Text: "Hello world [1].", Cites: []int{1}, Verdict: answer.Supported}},
			},
		}
		svc := NewService(Deps{Store: store, Answer: ans})
		thread, err := svc.Create(context.Background(), "u1", CreateRequest{})
		if err != nil {
			t.Fatal(err)
		}

		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				var gotTurn bool
				_, err := svc.AskStream(context.Background(), "u1", thread.ID, AskRequest{Question: "Concurrent question"}, func(ev StreamEvent) {
					if ev.Type == EventTurn && ev.Turn != nil && ev.Rail != nil {
						gotTurn = true
					}
				})
				if err != nil {
					t.Errorf("concurrent AskStream error: %v", err)
				}
				if !gotTurn {
					t.Errorf("concurrent AskStream missed final turn event")
				}
			}()
		}
		wg.Wait()
	})
}

package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/auth"
	"web-crawler/internal/llm"
	"web-crawler/internal/questions"
	"web-crawler/internal/retrieval"
)

type fakeAnswerer struct {
	err       error
	got       answer.Request
	verifying bool
	abstain   *answer.Abstain
}

func (f *fakeAnswerer) Verifying() bool { return f.verifying }

func (f *fakeAnswerer) Verify(_ context.Context, res answer.Result, events answer.VerifyEvents) (answer.Verification, error) {
	parts := []answer.Part{{Text: res.Answer, Claim: 0}}
	claims := []answer.Claim{{Text: "Use channels.", Cites: []int{1}}}

	if events.Claims != nil {
		_ = events.Claims(parts, claims)
	}

	claims[0].Verdict = answer.Supported
	if events.Claim != nil {
		_ = events.Claim(0, claims[0])
	}

	conflicts := []answer.Conflict{{A: 1, B: 2, About: "speed", QuoteA: "Zig is faster here", QuoteB: "Rust is faster here"}}
	if events.Conflicts != nil {
		_ = events.Conflicts(conflicts)
	}

	return answer.Verification{Parts: parts, Claims: claims, Conflicts: conflicts, Abstain: f.abstain, Model: "checker"}, nil
}

func (f *fakeAnswerer) Answer(_ context.Context, req answer.Request, events answer.Events) (answer.Result, error) {
	f.got = req

	sources := []answer.Source{{N: 1, Result: retrieval.Result{URL: "https://go.dev/", Title: "Go"}}}
	if events.Results != nil && req.Results > 0 {
		_ = events.Results([]answer.Found{{Source: 1, Result: sources[0].Result}})
	}

	if events.Sources != nil {
		_ = events.Sources(sources)
	}

	if f.err != nil {
		return answer.Result{}, f.err
	}

	for _, d := range []string{"Use ", "channels\n", "[1]."} {
		if events.Delta != nil {
			_ = events.Delta(d)
		}
	}

	return answer.Result{Answer: "Use channels\n[1].", Sources: sources, Cited: []int{1}, Model: "m", Usage: llm.Usage{OutputTokens: 3}}, nil
}

func serveAnswer(answerer Answerer, target string) *httptest.ResponseRecorder {
	services := Services{Searcher: &fakeSearcher{}}
	if answerer != nil {
		services.Answerer = answerer
	}

	handler := newTestHandler(services, Config{DefaultLimit: 10, MaxLimit: 50, RequestTimeout: time.Second, AnswerTimeout: time.Second})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, target, nil)))

	return rec
}

func TestAnswerJSON(t *testing.T) {
	answerer := &fakeAnswerer{}

	rec := serveAnswer(answerer, "/answer?q=goroutines&host=go.dev&mode=bm25")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}

	if !reflect.DeepEqual(answerer.got, answer.Request{Query: "goroutines", Host: "go.dev", OwnerID: testUser.ID, Mode: retrieval.ModeBM25}) {
		t.Errorf("request = %+v", answerer.got)
	}

	var res struct {
		answer.Result
		HTML string `json:"html"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || res.Answer != "Use channels\n[1]." || len(res.Sources) != 1 ||
		!strings.Contains(res.HTML, `<a href="#src-1"`) {
		t.Errorf("result %+v, %v", res, err)
	}
}

func TestAnswerStream(t *testing.T) {
	rec := serveAnswer(&fakeAnswerer{}, "/answer/stream?q=goroutines")

	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}

	body := rec.Body.String()

	var events []string
	for _, block := range strings.Split(strings.TrimSpace(body), "\n\n") {
		events = append(events, strings.TrimPrefix(strings.SplitN(block, "\n", 2)[0], "event: "))
	}

	// The first delta is rendered at once, the next two fall inside htmlEvery,
	// and the whole answer is rendered before done.
	if strings.Join(events, ",") != "sources,delta,html,delta,delta,html,done" {
		t.Errorf("events = %v\n%s", events, body)
	}

	if !strings.Contains(body, `\u003ca href=\"#src-1\"`) {
		t.Errorf("the last rendering links the citation to its source:\n%s", body)
	}

	rec = serveAnswer(&fakeAnswerer{}, "/answer/stream?q=goroutines&results=10")
	if body := rec.Body.String(); !strings.HasPrefix(body, "event: results\ndata: [{") || !strings.Contains(body, `"source":1`) {
		t.Errorf("with results asked for, they come first:\n%s", body)
	}

	for _, bad := range []string{"results=-1", "results=51", "results=ten"} {
		if rec := serveAnswer(&fakeAnswerer{}, "/answer/stream?q=x&"+bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}

	if !strings.Contains(body, `data: {"text":"channels\n"}`) {
		t.Errorf("a newline inside a delta must be JSON-escaped, not break the event:\n%s", body)
	}
}

func eventNames(body string) string {
	var events []string
	for _, block := range strings.Split(strings.TrimSpace(body), "\n\n") {
		events = append(events, strings.TrimPrefix(strings.SplitN(block, "\n", 2)[0], "event: "))
	}

	return strings.Join(events, ",")
}

func TestACheckedAnswerGoesOnAfterDone(t *testing.T) {
	rec := serveAnswer(&fakeAnswerer{verifying: true}, "/answer/stream?q=goroutines")
	if got := eventNames(rec.Body.String()); got != "sources,delta,html,delta,delta,html,done,claims,claim,conflicts,verified" ||
		!strings.Contains(rec.Body.String(), `"quote_b":"Rust is faster here"`) {
		t.Errorf("events = %s\n%s", got, rec.Body)
	}

	if !strings.Contains(rec.Body.String(), `"verifying":true`) || !strings.Contains(rec.Body.String(), `"verdict":"supported"`) {
		t.Errorf("done says a check follows, claim carries the verdict:\n%s", rec.Body)
	}

	if got := eventNames(serveAnswer(&fakeAnswerer{verifying: true}, "/answer/stream?q=goroutines&verify=0").Body.String()); got != "sources,delta,html,delta,delta,html,done" {
		t.Errorf("verify=0: %s", got)
	}

	var res struct {
		Answer       string               `json:"answer"`
		Verification *answer.Verification `json:"verification"`
	}

	rec = serveAnswer(&fakeAnswerer{verifying: true}, "/answer?q=goroutines")
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || res.Answer == "" || res.Verification == nil ||
		res.Verification.Claims[0].Verdict != answer.Supported {
		t.Errorf("JSON: %s, %v", rec.Body, err)
	}

	res.Verification = nil
	rec = serveAnswer(&fakeAnswerer{verifying: true}, "/answer?q=goroutines&verify=0")
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || res.Verification != nil {
		t.Errorf("JSON with verify=0: %s, %v", rec.Body, err)
	}
}

func TestCheckedAnswerSurfacesAbstainInJSONAndSSE(t *testing.T) {
	abstain := &answer.Abstain{
		Recommend:     true,
		Weak:          true,
		VerifiedShare: 0.25,
		TermCoverage:  0.2,
		Reasons:       []string{"weak_retrieval", "low_term_coverage", "low_verification"},
	}

	rec := serveAnswer(&fakeAnswerer{verifying: true, abstain: abstain}, "/answer/stream?q=goroutines")
	body := rec.Body.String()
	if !strings.Contains(body, "event: verified\n") || !strings.Contains(body, `"abstain":{"recommend":true`) || !strings.Contains(body, `"weak_retrieval"`) {
		t.Errorf("SSE verified event missing abstain:\n%s", body)
	}

	recNoAbstain := serveAnswer(&fakeAnswerer{verifying: true}, "/answer/stream?q=goroutines")
	if strings.Contains(recNoAbstain.Body.String(), `"abstain"`) {
		t.Errorf("SSE verified event should omit nil abstain:\n%s", recNoAbstain.Body)
	}

	var res struct {
		Verification *answer.Verification `json:"verification"`
	}

	rec = serveAnswer(&fakeAnswerer{verifying: true, abstain: abstain}, "/answer?q=goroutines")
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || res.Verification == nil || res.Verification.Abstain == nil ||
		!reflect.DeepEqual(res.Verification.Abstain, abstain) {
		t.Errorf("JSON abstain = %+v, err = %v\n%s", res.Verification, err, rec.Body)
	}
}

func TestAnswerFailures(t *testing.T) {
	if rec := serveAnswer(nil, "/answer?q=x"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no chat model: %d", rec.Code)
	}

	if rec := serveAnswer(&fakeAnswerer{}, "/answer?q="); rec.Code != http.StatusBadRequest {
		t.Errorf("empty query: %d", rec.Code)
	}

	if rec := serveAnswer(&fakeAnswerer{err: answer.ErrNoSources}, "/answer?q=x"); rec.Code != http.StatusNotFound {
		t.Errorf("nothing found: %d", rec.Code)
	}

	rec := serveAnswer(&fakeAnswerer{err: errors.New("ollama down")}, "/answer/stream?q=x")
	if body := rec.Body.String(); !strings.Contains(body, "event: sources") || !strings.Contains(body, "event: error\ndata: {\"error\":\"answering failed\"}") {
		t.Errorf("stream failure:\n%s", body)
	}
}

func TestIndexPageIsServed(t *testing.T) {
	rec := serveAnswer(nil, "/")

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<title>arachne</title>") {
		t.Errorf("status %d", rec.Code)
	}

	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'self'") {
		t.Errorf("CSP = %q", csp)
	}

	if rec := serveAnswer(nil, "/favicon.svg"); rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/svg+xml" {
		t.Errorf("favicon: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}

	if rec := serveAnswer(nil, "/nope"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown path: %d", rec.Code)
	}
}

func TestAnAnswerFromLabsSaysHowWellTheyCoverIt(t *testing.T) {
	answerer, coverage := &fakeAnswerer{}, &fakeResearch{}
	handler := newTestHandler(Services{Searcher: &fakeSearcher{}, Answerer: answerer, Labs: &fakeLabs{}, Research: coverage},
		Config{DefaultLimit: 10, MaxLimit: 50, RequestTimeout: time.Second, AnswerTimeout: time.Second})

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/answer/stream?q=how+are+they+trained&labs="+tid(3), nil)))

	body := rec.Body.String()
	if !strings.Contains(body, "event: coverage") || !strings.Contains(body, `"name":"Training"`) || coverage.request != "how are they trained" {
		t.Errorf("no coverage: %s", body)
	}

	if strings.Index(body, "event: coverage") > strings.Index(body, "event: done") {
		t.Error("coverage came after the answer")
	}

	if !strings.Contains(answerer.got.Note, `"Training" (at most about 12% of what exists found, 1 of its documents read)`) {
		t.Errorf("the model was not told the lab holds little: %q", answerer.got.Note)
	}

	// Without labs, nothing is said of coverage.
	answerer, coverage = &fakeAnswerer{}, &fakeResearch{}
	handler = newTestHandler(Services{Searcher: &fakeSearcher{}, Answerer: answerer, Research: coverage},
		Config{DefaultLimit: 10, MaxLimit: 50, RequestTimeout: time.Second, AnswerTimeout: time.Second})
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, "/answer/stream?q=x", nil)))

	if strings.Contains(rec.Body.String(), "event: coverage") || answerer.got.Note != "" {
		t.Errorf("coverage without labs: %s", rec.Body)
	}
}

func TestAQuestionsConditionsAreSetPerRequest(t *testing.T) {
	answerer := &fakeAnswerer{}
	handler := newTestHandler(Services{Searcher: &fakeSearcher{}, Answerer: answerer, Labs: &fakeLabs{}, Research: &fakeResearch{}},
		Config{DefaultLimit: 10, MaxLimit: 50, RequestTimeout: time.Second, AnswerTimeout: time.Second})
	get := func(target string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, target, nil)))

		return rec
	}

	rec := get("/answer?q=x&facts=0&dates=0&lab_only=1&excerpt=1500&temperature=0&labs=" + tid(3))
	got := answerer.got
	if rec.Code != http.StatusOK || !got.Passages || !got.NoDates || !got.LabOnly || got.SourceRunes != 1500 || got.Temperature == nil || *got.Temperature != 0 {
		t.Errorf("%d %s; %+v", rec.Code, rec.Body, got)
	}

	if !strings.Contains(got.Note, `"Training"`) || !strings.Contains(rec.Body.String(), `"coverage":[`) {
		t.Errorf("a JSON answer gets the coverage note too: %q %s", got.Note, rec.Body)
	}

	if get("/answer?q=x&facts=only&note=0&labs=" + tid(3)); !answerer.got.FactsOnly || answerer.got.Passages {
		t.Errorf("facts=only: %+v", answerer.got)
	}

	get("/answer?q=x&note=0&labs=" + tid(3))
	if answerer.got.Note != "" || answerer.got.Passages || answerer.got.FactsOnly || answerer.got.NoDates || answerer.got.Temperature != nil {
		t.Errorf("note=0 and defaults: %+v", answerer.got)
	}

	for _, bad := range []string{"excerpt=50", "excerpt=x", "temperature=3", "temperature=-1"} {
		if rec := get("/answer?q=x&" + bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
}

type fakeQuestions struct {
	asked            []string
	owner, lab, gone string
	gaps             []questions.Question
}

func (f *fakeQuestions) Asked(_ context.Context, labIDs []string, question, gap string) error {
	f.asked = append(f.asked, strings.Join(labIDs, ",")+" "+question+" "+gap)
	return nil
}

func (f *fakeQuestions) Gaps(_ context.Context, owner, lab string) ([]questions.Question, error) {
	f.owner, f.lab = owner, lab
	return f.gaps, nil
}

func (f *fakeQuestions) Dismiss(_ context.Context, owner, lab, question string) error {
	f.owner, f.lab, f.gone = owner, lab, question
	return nil
}

func TestWhatALabCouldNotAnswerIsKeptAsItsGap(t *testing.T) {
	answerer, log := &fakeAnswerer{}, &fakeQuestions{gaps: []questions.Question{{Question: "who coined it?", Gap: questions.GapWeak}}}
	handler := newTestHandler(Services{Searcher: &fakeSearcher{}, Answerer: answerer, Labs: &fakeLabs{}, Questions: log},
		Config{DefaultLimit: 10, MaxLimit: 50, RequestTimeout: time.Second, AnswerTimeout: time.Second})
	do := func(method, target, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, signedIn(httptest.NewRequest(method, target, strings.NewReader(body))))

		return rec
	}

	do(http.MethodGet, "/answer?q=how+do+goroutines+talk&note=0&labs="+tid(3), "")
	do(http.MethodGet, "/answer?q=no+labs+asked", "")
	do(http.MethodGet, "/answer?q=answered+by+two+labs&note=0&labs="+tid(3)+","+tid(4), "")

	answerer.err = answer.ErrNoSources
	do(http.MethodGet, "/answer/stream?q=nothing+on+it&labs="+tid(3), "")

	answerer.err = errors.New("model down")
	do(http.MethodGet, "/answer?q=failed&note=0&labs="+tid(3), "")

	if want := []string{tid(3) + " how do goroutines talk ", tid(3) + " nothing on it " + questions.GapNothing}; strings.Join(log.asked, "|") != strings.Join(want, "|") {
		t.Errorf("asked %q", log.asked)
	}

	if rec := do(http.MethodGet, "/api/labs/"+tid(3)+"/questions", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"gap":"weak"`) || log.owner != testUser.ID || log.lab != tid(3) {
		t.Errorf("gaps: %d %s", rec.Code, rec.Body)
	}

	if rec := do(http.MethodPost, "/api/labs/"+tid(3)+"/questions/dismiss", `{"question":"who coined it?"}`); rec.Code != http.StatusOK || log.gone != "who coined it?" {
		t.Errorf("dismiss: %d %s", rec.Code, rec.Body)
	}
}

// fakeTurns holds as main's does: not for the user whose calls go to their
// own endpoint.
type fakeTurns struct {
	own string

	mu             sync.Mutex
	held, released int
}

func (f *fakeTurns) Hold(ctx context.Context) func() {
	if user, ok := auth.UserFrom(ctx); ok && user.ID == f.own {
		return func() {}
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	f.held++

	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()

		f.released++
	}
}

func (f *fakeTurns) counts() (held, released int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.held, f.released
}

// heldAnswerer answers like fakeAnswerer, noting whether the model was held.
type heldAnswerer struct {
	*fakeAnswerer
	turns *fakeTurns
	held  []bool
}

func (h *heldAnswerer) Answer(ctx context.Context, req answer.Request, events answer.Events) (answer.Result, error) {
	held, released := h.turns.counts()
	h.held = append(h.held, held > released)

	return h.fakeAnswerer.Answer(ctx, req, events)
}

// askEveryWay asks once as JSON, once streamed and once over MCP.
func askEveryWay(t *testing.T, turns *fakeTurns) *heldAnswerer {
	t.Helper()

	answerer := &heldAnswerer{fakeAnswerer: &fakeAnswerer{}, turns: turns}
	services := Services{Searcher: &fakeSearcher{}, Answerer: answerer, Turns: turns}
	handler := newTestHandler(services, testConfig())

	for _, target := range []string{"/answer?q=chiefs&note=0", "/answer/stream?q=chiefs"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, signedIn(httptest.NewRequest(http.MethodGet, target, nil)))
	}

	session, _, err := connect(t, mcpServer(t, services), testToken)
	if err != nil {
		t.Fatal(err)
	}

	if res, text := call(t, session, "ask", map[string]any{"question": "chiefs"}, false); res.IsError {
		t.Fatal(text)
	}

	return answerer
}

func TestAnAnswerHoldsTheModelFromItsFirstStep(t *testing.T) {
	turns := &fakeTurns{}
	answerer := askEveryWay(t, turns)

	if held, released := turns.counts(); !reflect.DeepEqual(answerer.held, []bool{true, true, true}) || held != 3 || released != 3 {
		t.Errorf("held while answering %v; held %d, released %d", answerer.held, held, released)
	}
}

func TestAnAnswerFromTheUsersOwnEndpointHoldsNothing(t *testing.T) {
	turns := &fakeTurns{own: testUser.ID}
	answerer := askEveryWay(t, turns)

	if held, released := turns.counts(); len(answerer.held) != 3 || held != 0 || released != 0 {
		t.Errorf("answered %d times; held %d, released %d", len(answerer.held), held, released)
	}
}

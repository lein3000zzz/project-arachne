package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"web-crawler/internal/harness"
	"web-crawler/internal/knowledge"
	"web-crawler/internal/threads"

	"github.com/google/uuid"
)

var (
	_ QuestionLedgerService = (*knowledge.Service)(nil)
	_ harness.ConceptWriter = (*knowledge.Service)(nil)
	_ harness.LeadSource    = (*knowledge.Service)(nil)
	_ threads.LeadSource    = (*knowledge.Service)(nil)
)

type fakeLedger struct {
	fakeKnowledgeService
	ledger   knowledge.QuestionLedger
	question knowledge.LedgerQuestion
	fail     error
	filter   knowledge.LedgerFilter
	request  knowledge.ResolveRequest
	resolved []string
	reopened []string
	accepted []knowledge.Edge
}

func (f *fakeLedger) QuestionLedger(_ context.Context, _ string, filter knowledge.LedgerFilter) (knowledge.QuestionLedger, error) {
	f.filter = filter
	return f.ledger, f.fail
}

func (f *fakeLedger) ResolveQuestion(_ context.Context, _, id string, req knowledge.ResolveRequest) (knowledge.LedgerQuestion, error) {
	f.resolved, f.request = append(f.resolved, id), req
	return f.question, f.fail
}

func (f *fakeLedger) ReopenQuestion(_ context.Context, _, id string) (knowledge.LedgerQuestion, error) {
	f.reopened = append(f.reopened, id)
	return f.question, f.fail
}

func (f *fakeLedger) AcceptAnswer(_ context.Context, _ string, edge knowledge.Edge) error {
	f.accepted = append(f.accepted, edge)
	return f.fail
}

func someLedger() *fakeLedger {
	q := knowledge.LedgerQuestion{
		ID: "gap:" + tid(9) + ":ab12", Question: "Why drift?", Source: knowledge.QuestionFromLabGap, Status: knowledge.QuestionOpen,
		Topics: []knowledge.TopicRef{{ID: tid(9), Name: "Optics"}}, Origins: []knowledge.QuestionOrigin{},
		Answers: []knowledge.QuestionAnswer{{ConceptID: tid(8), Title: "Heat", Authorship: knowledge.AuthorshipAgentVerified}},
	}
	return &fakeLedger{question: q, ledger: knowledge.QuestionLedger{Questions: []knowledge.LedgerQuestion{q}, Total: 3, BySource: map[string]int{knowledge.QuestionFromLabGap: 3}}}
}

func request(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	h.ServeHTTP(rec, req)
	return rec
}

func TestQuestionLedgerEndpoints(t *testing.T) {
	svc := someLedger()
	h := newTestHandler(Services{Knowledge: svc}, testConfig())

	rec := request(h, http.MethodGet, "/api/knowledge/questions/ledger?lab_id="+tid(9)+"&status=resolved&include_resolved=true&limit=7", "")
	var got knowledge.QuestionLedger
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil || got.Total != 3 || len(got.Questions) != 1 {
		t.Fatalf("ledger: %d %s", rec.Code, rec.Body)
	}
	if want := (knowledge.LedgerFilter{TopicID: tid(9), Status: "resolved", IncludeResolved: true, Limit: 7}); svc.filter != want {
		t.Errorf("filter = %+v", svc.filter)
	}
	if request(h, http.MethodGet, "/api/knowledge/questions/ledger?topic_id=a&lab_id=b", ""); svc.filter.TopicID != "a" {
		t.Errorf("topic_id goes first: %+v", svc.filter)
	}
	for _, bad := range []string{"limit=0", "limit=x", "include_resolved=perhaps"} {
		if rec := request(h, http.MethodGet, "/api/knowledge/questions/ledger?"+bad, ""); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}

	id := svc.question.ID
	path := "/api/knowledge/questions/" + strings.ReplaceAll(id, ":", "%3A")
	if rec := request(h, http.MethodPost, path+"/resolve", `{"thread_id":"th","turn_id":"tu"}`); rec.Code != http.StatusOK || svc.request.TurnID != "tu" || svc.request.ThreadID != "th" {
		t.Errorf("resolve: %d %s, %+v", rec.Code, rec.Body, svc.request)
	}
	if rec := request(h, http.MethodPost, path+"/resolve", ""); rec.Code != http.StatusOK || svc.request != (knowledge.ResolveRequest{}) {
		t.Errorf("resolve without a body: %d, %+v", rec.Code, svc.request)
	}
	if rec := request(h, http.MethodPost, path+"/resolve", `{"nope":1}`); rec.Code != http.StatusBadRequest {
		t.Errorf("an unknown field: %d", rec.Code)
	}
	if rec := request(h, http.MethodPost, path+"/reopen", ""); rec.Code != http.StatusOK {
		t.Errorf("reopen: %d", rec.Code)
	}
	if !slices.Equal(svc.resolved, []string{id, id}) || !slices.Equal(svc.reopened, []string{id}) {
		t.Errorf("resolved %v, reopened %v", svc.resolved, svc.reopened)
	}

	for err, status := range map[error]int{
		knowledge.ErrNotFound: http.StatusNotFound, knowledge.ErrInvalid: http.StatusBadRequest, knowledge.ErrUngrounded: http.StatusUnprocessableEntity,
		knowledge.ErrUnavailable: http.StatusServiceUnavailable, errors.New("boom"): http.StatusInternalServerError,
	} {
		svc.fail = err
		if rec := request(h, http.MethodPost, path+"/resolve", "{}"); rec.Code != status {
			t.Errorf("%v: %d, want %d", err, rec.Code, status)
		}
	}

	without := newTestHandler(Services{Knowledge: &fakeKnowledgeService{}}, testConfig())
	if rec := request(without, http.MethodGet, "/api/knowledge/questions/ledger", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("without a ledger: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	if h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/knowledge/questions/ledger", nil)); rec.Code != http.StatusUnauthorized {
		t.Errorf("signed out: %d", rec.Code)
	}
}

func TestAnAnswerDrawnByTheUserIsAccepted(t *testing.T) {
	svc := someLedger()
	svc.createdEdge = knowledge.Edge{ID: tid(7), Relation: knowledge.RelAnswers}
	h := newTestHandler(Services{Knowledge: svc}, testConfig())
	if rec := request(h, http.MethodPost, "/api/knowledge/edges", `{"from_concept_id":"a","to_concept_id":"b","relation":"answers"}`); rec.Code != http.StatusCreated {
		t.Fatalf("edge: %d %s", rec.Code, rec.Body)
	}
	if len(svc.accepted) != 1 || svc.accepted[0].ID != tid(7) {
		t.Errorf("accepted %+v", svc.accepted)
	}
}

func TestThreadScopesTakeTopics(t *testing.T) {
	svc := &fakeThreadsService{}
	h := newTestHandler(Services{Threads: svc}, testConfig())
	a, b := uuid.MustParse(tid(11)), uuid.MustParse(tid(12))

	if rec := request(h, http.MethodPost, "/api/threads", `{"include_topic_ids":["`+tid(11)+`","`+tid(12)+`"]}`); rec.Code != http.StatusCreated || !slices.Equal(svc.lastCreate.IncludeTopicIDs, []uuid.UUID{a, b}) {
		t.Errorf("create: %d %s, %+v", rec.Code, rec.Body, svc.lastCreate)
	}
	if request(h, http.MethodPut, "/api/threads/"+tid(13)+"/scope", `{"include_tags":["x"]}`); svc.lastTopics != nil {
		t.Errorf("topics not named are left alone, got %v", *svc.lastTopics)
	}
	if request(h, http.MethodPut, "/api/threads/"+tid(13)+"/scope", `{"include_topic_ids":[]}`); svc.lastTopics == nil || len(*svc.lastTopics) != 0 {
		t.Errorf("topics cleared: %v", svc.lastTopics)
	}
	svc.err = threads.ErrTopicNotFound
	if rec := request(h, http.MethodPost, "/api/threads", `{"include_topic_ids":["`+tid(11)+`"]}`); rec.Code != http.StatusNotFound {
		t.Errorf("another's topic: %d", rec.Code)
	}
}

func TestSubmitConceptsEndpoint(t *testing.T) {
	svc := &fakeHarnessService{conceptRes: harness.ConceptGateResult{Rejected: 1, Concepts: []harness.ConceptDecision{{Title: "A", InvalidFactIDs: []string{"f9"}, Reason: "unknown"}}, Relations: []harness.RelationDecision{}}}
	h := newTestHandler(Services{Harness: svc}, testConfig())

	rec := request(h, http.MethodPost, "/api/harness/concepts", `{"agent_name":"ann","concepts":[{"ref":"a","title":"A","fact_ids":["f9"]}],"relations":[{"from":"a","to":"b","relation":"answers"}]}`)
	var got harness.ConceptGateResult
	if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil || got.Rejected != 1 || got.Concepts[0].InvalidFactIDs[0] != "f9" {
		t.Fatalf("concepts: %d %s", rec.Code, rec.Body)
	}
	if s := svc.lastConcepts; svc.lastUserID != testUser.ID || s.AgentName != "ann" || s.Concepts[0].Ref != "a" || s.Relations[0].Relation != "answers" {
		t.Errorf("handed on %+v", s)
	}
	if rec := request(h, http.MethodPost, "/api/harness/concepts", `{"concepts":[{"title":"A","authorship":"verified"}]}`); rec.Code != http.StatusBadRequest {
		t.Errorf("an agent naming its own authorship: %d", rec.Code)
	}
	svc.err = harness.ErrUnavailable
	if rec := request(h, http.MethodPost, "/api/harness/concepts", `{}`); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("without a knowledge graph: %d", rec.Code)
	}
}

func TestMCPReadsTheLedgerAndTheLeads(t *testing.T) {
	svc := someLedger()
	cfg := testConfig()
	cfg.MCP = true
	brief := harness.Brief{Snippets: []harness.BriefSnippet{}, Facts: []harness.BriefFact{}, Conflicts: []harness.BriefConflict{},
		Leads: &knowledge.Leads{Notice: knowledge.LeadsNotice, Concepts: []knowledge.LeadConcept{}, HiddenBridges: []knowledge.LeadBridge{}, OpenQuestions: []knowledge.LeadQuestion{}}}
	srv := httptest.NewServer(newTestHandler(Services{Knowledge: svc, Harness: &fakeHarnessService{brief: brief}}, cfg))
	defer srv.Close()

	session := connectProfile(t, srv, testToken, "profile=harness")
	res, text := call(t, session, "harness_atlas", map[string]any{"action": "questions", "topic_id": tid(9), "status": "all", "limit": 1}, false)
	if res.IsError || !strings.Contains(text, "Why drift?") || !strings.Contains(text, "proposed answer: Heat") || !strings.Contains(text, "2 more not shown") {
		t.Errorf("questions: %s", text)
	}
	if svc.filter.TopicID != tid(9) || svc.filter.Status != "all" || svc.filter.Limit != 1 {
		t.Errorf("filter = %+v", svc.filter)
	}

	res, text = call(t, session, "harness_brief", map[string]any{"query": "drift"}, false)
	if res.IsError || !strings.Contains(text, `"citable":false`) || !strings.Contains(text, "NOT citable") {
		t.Errorf("brief: %s", text)
	}
}

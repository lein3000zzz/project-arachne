package searchapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"web-crawler/internal/answer"
	"web-crawler/internal/artifacts"
	"web-crawler/internal/auth"
	"web-crawler/internal/retrieval"

	"go.uber.org/zap"
)

type fakeArtifacts struct {
	ArtifactService

	owner   string
	lab     string
	outline artifacts.Outline
	saved   artifacts.SavedAnswer
	section   int
	planned   artifacts.Planned
	proposals artifacts.ProposalReport
	err       error
}

func (f *fakeArtifacts) Rewrite(_ context.Context, owner, id string, section int) (artifacts.Artifact, error) {
	f.owner, f.section = owner, section
	return artifacts.Artifact{ID: id}, f.err
}

func (f *fakeArtifacts) DraftSection(_ context.Context, owner, _, request string) (artifacts.Planned, error) {
	f.owner = owner
	return artifacts.Planned{Heading: request, Focus: request}, f.err
}

func (f *fakeArtifacts) Extend(_ context.Context, owner, id string, p artifacts.Planned) (artifacts.Artifact, error) {
	f.owner, f.planned = owner, p
	return artifacts.Artifact{ID: id}, f.err
}

func (f *fakeArtifacts) Draft(_ context.Context, owner, lab, request string) (artifacts.Outline, error) {
	f.owner, f.lab = owner, lab
	return artifacts.Outline{Title: request, Sections: []artifacts.Planned{{Heading: "A", Focus: "a"}}}, f.err
}

func (f *fakeArtifacts) Build(_ context.Context, owner, lab, _ string, o artifacts.Outline) (artifacts.Artifact, error) {
	f.owner, f.lab, f.outline = owner, lab, o
	return artifacts.Artifact{ID: tid(9), LabID: lab, Title: o.Title}, f.err
}

func fakeVersion() artifacts.Version {
	return artifacts.Version{Number: 2, Status: artifacts.StatusDone, Markdown: "# T\n",
		Sections: []artifacts.Section{{Heading: "A", State: artifacts.StateDone, Text: "Text [1]."}},
		Sources:  []artifacts.Source{{N: 1, URL: "https://go.dev/", Title: "Go"}}}
}

func (f *fakeArtifacts) Get(_ context.Context, owner, id string, version int) (artifacts.Artifact, artifacts.Version, []int, error) {
	f.owner = owner
	return artifacts.Artifact{ID: id, Title: "T"}, fakeVersion(), []int{1, 2}, f.err
}

func (f *fakeArtifacts) Export(_ context.Context, owner, id string, version int) (artifacts.Artifact, artifacts.Version, error) {
	f.owner = owner
	v := fakeVersion()
	published, fetched := time.Date(2009, 11, 10, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	v.Sources[0].Published, v.Sources[0].Fetched = &published, &fetched
	v.Sources = append(v.Sources, artifacts.Source{N: 2, URL: "https://uploads.arachne.invalid/" + strings.Repeat("ab", 20), Title: "notes.md"})

	return artifacts.Artifact{ID: id, Title: "T"}, v, f.err
}

func (f *fakeArtifacts) SaveAnswer(_ context.Context, owner, lab string, saved artifacts.SavedAnswer) (artifacts.Artifact, error) {
	f.owner, f.lab, f.saved = owner, lab, saved
	return artifacts.Artifact{ID: tid(5), LabID: lab, Kind: artifacts.KindAnswer, Title: saved.Question}, f.err
}

func (f *fakeArtifacts) ProposeUpdates(_ context.Context, owner, id string) (artifacts.ProposalReport, error) {
	f.owner = owner
	if f.err != nil {
		return artifacts.ProposalReport{}, f.err
	}

	report := f.proposals
	if report.ArtifactID == "" {
		report.ArtifactID = id
	}

	if report.Proposals == nil {
		report.Proposals = []artifacts.Proposal{}
	}

	return report, nil
}

func serveArtifacts(service ArtifactService, recent *recentAnswers, method, target, body string) *httptest.ResponseRecorder {
	h := &artifactsHandler{logger: zap.NewNop().Sugar(), service: service, recent: recent, draftTimeout: time.Second}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/labs/{id}/artifacts/outline", h.draft)
	mux.HandleFunc("POST /api/labs/{id}/artifacts", h.build)
	mux.HandleFunc("POST /api/labs/{id}/artifacts/answers", h.saveAnswer)
	mux.HandleFunc("GET /api/artifacts/{id}", h.get)
	mux.HandleFunc("GET /api/artifacts/{id}/markdown", h.markdown)
	mux.HandleFunc("GET /api/artifacts/{id}/bibtex", h.bibtex)
	mux.HandleFunc("POST /api/artifacts/{id}/sections/plan", h.draftSection)
	mux.HandleFunc("POST /api/artifacts/{id}/sections", h.extend)
	mux.HandleFunc("POST /api/artifacts/{id}/sections/{section}/rewrite", h.rewrite)
	mux.HandleFunc("POST /api/artifacts/{id}/proposals", h.proposeUpdates)

	req := httptest.NewRequest(method, target, strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req.WithContext(auth.WithUser(req.Context(), testUser)))

	return rec
}

func TestReportsAreDraftedAndBuiltAsTheSignedInUser(t *testing.T) {
	service := &fakeArtifacts{}

	if rec := serveArtifacts(service, nil, http.MethodPost, "/api/labs/"+tid(4)+"/artifacts/outline", `{"request":"residual networks"}`); rec.Code != http.StatusOK ||
		service.owner != testUser.ID || service.lab != tid(4) || !strings.Contains(rec.Body.String(), `"title":"residual networks"`) {
		t.Errorf("draft: %d %s", rec.Code, rec.Body)
	}

	rec := serveArtifacts(service, nil, http.MethodPost, "/api/labs/"+tid(4)+"/artifacts",
		`{"request":"r","outline":{"title":"T","sections":[{"heading":"B","focus":"b"},{"heading":"A","focus":"a"}]}}`)
	if rec.Code != http.StatusAccepted || service.outline.Sections[0].Heading != "B" {
		t.Errorf("build: %d %s, outline %+v", rec.Code, rec.Body, service.outline)
	}

	for err, want := range map[error]int{artifacts.ErrBuilding: http.StatusConflict, artifacts.ErrInvalid: http.StatusBadRequest,
		artifacts.ErrNotFound: http.StatusNotFound, artifacts.ErrUnavailable: http.StatusServiceUnavailable} {
		if rec := serveArtifacts(&fakeArtifacts{err: err}, nil, http.MethodPost, "/api/labs/"+tid(4)+"/artifacts/outline", `{"request":"r"}`); rec.Code != want {
			t.Errorf("%v: %d, want %d", err, rec.Code, want)
		}
	}
}

func TestAnArtifactComesRendered(t *testing.T) {
	rec := serveArtifacts(&fakeArtifacts{}, nil, http.MethodGet, "/api/artifacts/"+tid(7)+"?version=2", "")

	var got struct {
		HTML     string              `json:"html"`
		TOC      []artifacts.Heading `json:"toc"`
		Versions []int               `json:"versions"`
		Version  artifacts.Version   `json:"version"`
	}

	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK || !strings.Contains(got.HTML, `<a href="#ref-1"`) ||
		len(got.TOC) != 2 || len(got.Versions) != 2 || got.Version.Markdown != "" {
		t.Errorf("get: %d %s, %v", rec.Code, rec.Body, err)
	}

	rec = serveArtifacts(&fakeArtifacts{}, nil, http.MethodGet, "/api/artifacts/"+tid(7)+"/markdown", "")
	if rec.Code != http.StatusOK || rec.Body.String() != "# T\n" || !strings.Contains(rec.Header().Get("Content-Disposition"), "artifact-"+tid(7)+"-v2.md") {
		t.Errorf("markdown: %d %v %q", rec.Code, rec.Header(), rec.Body)
	}

	if rec := serveArtifacts(&fakeArtifacts{}, nil, http.MethodGet, "/api/artifacts/"+tid(7)+"?version=0", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("version 0: %d", rec.Code)
	}
}

func TestAReportsSourcesComeAsBibTeX(t *testing.T) {
	service := &fakeArtifacts{}

	rec := serveArtifacts(service, nil, http.MethodGet, "/api/artifacts/"+tid(7)+"/bibtex?version=2", "")
	if rec.Code != http.StatusOK || service.owner != testUser.ID || rec.Header().Get("Content-Type") != "text/x-bibtex; charset=utf-8" ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), `filename="artifact-`+tid(7)+`-v2.bib"`) {
		t.Fatalf("bibtex: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}

	for _, want := range []string{
		"@online{go2009go,\n  title = {Go},\n  url = {https://go.dev/},\n  urldate = {2026-11-30},\n  year = {2009},\n  date = {2009-11-10},\n}\n",
		"@online{uploadnotesmd,\n  title = {notes.md},\n  note = {uploaded file},\n}\n",
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("missing %q in:\n%s", want, rec.Body)
		}
	}

	for target, want := range map[string]int{
		"/api/artifacts/" + tid(7) + "/bibtex?version=0": http.StatusBadRequest,
		"/api/artifacts/not-an-id/bibtex":                http.StatusNotFound,
	} {
		if rec := serveArtifacts(service, nil, http.MethodGet, target, ""); rec.Code != want {
			t.Errorf("%s: %d, want %d", target, rec.Code, want)
		}
	}

	for err, want := range map[error]int{artifacts.ErrNotFound: http.StatusNotFound, errors.New("down"): http.StatusInternalServerError} {
		for _, format := range []string{"bibtex", "markdown"} {
			if rec := serveArtifacts(&fakeArtifacts{err: err}, nil, http.MethodGet, "/api/artifacts/"+tid(7)+"/"+format, ""); rec.Code != want ||
				rec.Header().Get("Content-Disposition") != "" {
				t.Errorf("%s, %v: %d %v", format, err, rec.Code, rec.Header())
			}
		}
	}

	if rec := serveArtifacts(nil, nil, http.MethodGet, "/api/artifacts/"+tid(7)+"/bibtex", ""); rec.Code != http.StatusNotFound {
		t.Errorf("without artifacts: %d", rec.Code)
	}
}

func TestASavedAnswerIsTheServersOwn(t *testing.T) {
	recent := newRecentAnswers(10, time.Hour)
	res := answer.Result{Answer: "The degradation problem [1].", Model: "m",
		Sources: []answer.Source{{N: 1, Result: retrieval.Result{URL: "https://arxiv.org/abs/1512.03385"}}}}

	checking := recent.add(testUser.ID, "what do residual connections solve", res, false)
	theirs := recent.add(tid(2), "someone else's question", res, true)

	service := &fakeArtifacts{}

	if rec := serveArtifacts(service, recent, http.MethodPost, "/api/labs/"+tid(4)+"/artifacts/answers", `{"answer":"`+checking+`"}`); rec.Code != http.StatusConflict {
		t.Errorf("still being checked: %d %s", rec.Code, rec.Body)
	}

	for _, id := range []string{theirs, "made-up"} {
		if rec := serveArtifacts(service, recent, http.MethodPost, "/api/labs/"+tid(4)+"/artifacts/answers", `{"answer":"`+id+`"}`); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", id, rec.Code)
		}
	}

	recent.check(checking, answer.Verification{
		Claims:    []answer.Claim{{Text: "The degradation problem.", Verdict: answer.Supported}},
		Conflicts: []answer.Conflict{{A: 1, B: 2, About: "depth", QuoteA: "152 layers", QuoteB: "34 layers"}},
	})

	// Whatever else the body carries is refused; the text is the server's.
	if rec := serveArtifacts(service, recent, http.MethodPost, "/api/labs/"+tid(4)+"/artifacts/answers",
		`{"answer":"`+checking+`","text":"Residual connections were invented by me."}`); rec.Code != http.StatusBadRequest {
		t.Errorf("a text in the body: %d", rec.Code)
	}

	rec := serveArtifacts(service, recent, http.MethodPost, "/api/labs/"+tid(4)+"/artifacts/answers", `{"answer":"`+checking+`"}`)
	if rec.Code != http.StatusCreated || service.lab != tid(4) || service.saved.Text != res.Answer ||
		service.saved.Question != "what do residual connections solve" || service.saved.Claims[0].Verdict != answer.Supported ||
		len(service.saved.Conflicts) != 1 || service.saved.Conflicts[0].About != "depth" {
		t.Errorf("save: %d %s, saved %+v", rec.Code, rec.Body, service.saved)
	}
}

func TestAnAnsweredQuestionCanBeNamed(t *testing.T) {
	rec := serveAnswer(&fakeAnswerer{}, "/answer/stream?q=goroutines")
	if !strings.Contains(rec.Body.String(), `"id":"`) {
		t.Errorf("done carries no id:\n%s", rec.Body)
	}

	var res struct {
		ID string `json:"id"`
	}

	if err := json.Unmarshal(serveAnswer(&fakeAnswerer{}, "/answer?q=goroutines").Body.Bytes(), &res); err != nil || len(res.ID) != 40 {
		t.Errorf("JSON id %q, %v", res.ID, err)
	}
}

func TestRecentAnswersAreBounded(t *testing.T) {
	r := newRecentAnswers(2, time.Hour)
	first := r.add(tid(1), "a", answer.Result{}, true)
	r.add(tid(1), "b", answer.Result{}, true)
	r.add(tid(1), "c", answer.Result{}, true)

	if _, ok := r.get(tid(1), first); ok {
		t.Error("the oldest past the limit is kept")
	}

	stale := newRecentAnswers(10, -time.Second)
	if _, ok := stale.get(tid(1), stale.add(tid(1), "a", answer.Result{}, true)); ok {
		t.Error("an expired answer is kept")
	}
}

func TestAReportIsExtendedByAsking(t *testing.T) {
	service := &fakeArtifacts{}

	if rec := serveArtifacts(service, nil, http.MethodPost, "/api/artifacts/"+tid(7)+"/sections/3/rewrite", ""); rec.Code != http.StatusAccepted ||
		service.section != 3 || service.owner != testUser.ID {
		t.Errorf("rewrite: %d %s", rec.Code, rec.Body)
	}

	if rec := serveArtifacts(service, nil, http.MethodPost, "/api/artifacts/"+tid(7)+"/sections/x/rewrite", ""); rec.Code != http.StatusNotFound {
		t.Errorf("a section that is no number: %d", rec.Code)
	}

	if rec := serveArtifacts(service, nil, http.MethodPost, "/api/artifacts/"+tid(7)+"/sections/plan", `{"request":"bottlenecks"}`); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"heading":"bottlenecks"`) {
		t.Errorf("plan: %d %s", rec.Code, rec.Body)
	}

	if rec := serveArtifacts(service, nil, http.MethodPost, "/api/artifacts/"+tid(7)+"/sections", `{"heading":"Bottlenecks","focus":"1x1 convolutions"}`); rec.Code != http.StatusAccepted ||
		service.planned.Heading != "Bottlenecks" || service.planned.Focus != "1x1 convolutions" {
		t.Errorf("extend: %d %s, %+v", rec.Code, rec.Body, service.planned)
	}

	if rec := serveArtifacts(&fakeArtifacts{err: artifacts.ErrBuilding}, nil, http.MethodPost, "/api/artifacts/"+tid(7)+"/sections/1/rewrite", ""); rec.Code != http.StatusConflict {
		t.Errorf("while building: %d", rec.Code)
	}
}

func TestDriftedClaimUpdateProposalsAreServed(t *testing.T) {
	service := &fakeArtifacts{
		proposals: artifacts.ProposalReport{
			Version: 2,
			Model:   "qwen3:4b-instruct",
			Proposals: []artifacts.Proposal{{
				Section:        1,
				SectionHeading: "Accuracy",
				Claim:          0,
				OldClaim:       "ResNet-152 reached 3.57% error.",
				URL:            "https://arxiv.org/abs/1512.03385",
				SourceTitle:    "Deep Residual Learning",
				CurrentExcerpt: "ResNet-152 now achieves 3.21% error.",
				Status:         artifacts.ProposalUpdated,
				Suggestion:     "Update the error rate from 3.57% to 3.21%.",
			}},
		},
	}

	rec := serveArtifacts(service, nil, http.MethodPost, "/api/artifacts/"+tid(7)+"/proposals", "")
	if rec.Code != http.StatusOK || service.owner != testUser.ID {
		t.Fatalf("proposals: %d %s", rec.Code, rec.Body)
	}

	var got artifacts.ProposalReport
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.ArtifactID != tid(7) || got.Version != 2 ||
		len(got.Proposals) != 1 || got.Proposals[0].Status != artifacts.ProposalUpdated || got.Model != "qwen3:4b-instruct" {
		t.Errorf("decoded = %+v, err = %v", got, err)
	}

	for err, want := range map[error]int{
		artifacts.ErrNotFound:    http.StatusNotFound,
		artifacts.ErrUnavailable: http.StatusServiceUnavailable,
		context.DeadlineExceeded: http.StatusGatewayTimeout,
	} {
		if rec := serveArtifacts(&fakeArtifacts{err: err}, nil, http.MethodPost, "/api/artifacts/"+tid(7)+"/proposals", ""); rec.Code != want {
			t.Errorf("%v: %d, want %d", err, rec.Code, want)
		}
	}

	if rec := serveArtifacts(service, nil, http.MethodPost, "/api/artifacts/not-an-id/proposals", ""); rec.Code != http.StatusNotFound {
		t.Errorf("invalid id: %d", rec.Code)
	}

	if rec := serveArtifacts(nil, nil, http.MethodPost, "/api/artifacts/"+tid(7)+"/proposals", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("nil service: %d", rec.Code)
	}
}

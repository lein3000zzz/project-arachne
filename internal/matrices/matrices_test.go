package matrices

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"web-crawler/internal/labs"
	"web-crawler/internal/llm"
	"web-crawler/internal/vectorstore"
)

type memStore struct {
	mu          sync.Mutex
	items       map[string]Matrix
	seq         int
	interrupted int64
}

func newMemStore() *memStore {
	return &memStore{items: map[string]Matrix{}}
}

func (s *memStore) Create(_ context.Context, m Matrix) (Matrix, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.seq++
	now := time.Now()
	m.ID = fmt.Sprintf("mat-%d", s.seq)
	m.CreatedAt = now
	m.UpdatedAt = now
	s.items[m.ID] = cloneMatrix(m)

	return cloneMatrix(m), nil
}

func (s *memStore) Save(_ context.Context, m Matrix) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	m.UpdatedAt = time.Now()
	s.items[m.ID] = cloneMatrix(m)

	return nil
}

func (s *memStore) List(_ context.Context, ownerID, labID string) ([]Matrix, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := []Matrix{}
	for _, m := range s.items {
		if m.OwnerID == ownerID && m.LabID == labID {
			out = append(out, cloneMatrix(m))
		}
	}

	return out, nil
}

func (s *memStore) Get(_ context.Context, ownerID, id string) (Matrix, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	m, ok := s.items[id]
	if !ok || m.OwnerID != ownerID {
		return Matrix{}, ErrNotFound
	}

	return cloneMatrix(m), nil
}

func (s *memStore) Delete(_ context.Context, ownerID, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	m, ok := s.items[id]
	if !ok || m.OwnerID != ownerID {
		return ErrNotFound
	}

	delete(s.items, id)

	return nil
}

func (s *memStore) Interrupt(_ context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var n int64
	for id, m := range s.items {
		if m.Status == StatusRunning {
			m.Status = StatusFailed
			m.Error = "interrupted by a restart"
			s.items[id] = m
			n++
		}
	}

	s.interrupted += n

	return n, nil
}

type fakeLabs struct {
	owner string
	lab   labs.Detail
	pages []labs.Page
}

func (f *fakeLabs) Get(_ context.Context, ownerID, labID string) (labs.Detail, error) {
	if ownerID != f.owner || labID != f.lab.ID {
		return labs.Detail{}, labs.ErrNotFound
	}

	return f.lab, nil
}

func (f *fakeLabs) Pages(_ context.Context, ownerID, labID string, limit int) ([]labs.Page, error) {
	if ownerID != f.owner || labID != f.lab.ID {
		return nil, labs.ErrNotFound
	}

	if limit > 0 && len(f.pages) > limit {
		return f.pages[:limit], nil
	}

	return f.pages, nil
}

type fakeChunks struct {
	byURL map[string][]vectorstore.Row
}

func (f *fakeChunks) Chunks(_ context.Context, rawURL string) ([]vectorstore.Row, error) {
	return f.byURL[rawURL], nil
}

type fakeDates struct {
	byURL map[string]time.Time
}

func (f *fakeDates) Published(_ context.Context, urls []string) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	for _, u := range urls {
		if t, ok := f.byURL[u]; ok {
			out[u] = t
		}
	}

	return out, nil
}

type fakeChat struct {
	model   string
	replies func(req llm.Request) (string, error)
}

func (f *fakeChat) Stream(_ context.Context, req llm.Request, _ func(string) error) (llm.Response, error) {
	text, err := f.replies(req)
	return llm.Response{Text: text}, err
}

func (f *fakeChat) Model() string { return f.model }

func TestSuggestColumnsModelAndFallback(t *testing.T) {
	lab := &fakeLabs{
		owner: "user-1",
		lab:   labs.Detail{Lab: labs.Lab{ID: "lab-1", Name: "Go Runtime", Topic: "Goroutine stacks and scheduling"}},
		pages: []labs.Page{{URL: "https://go.dev/doc/1", Title: "Goroutine Stack Allocation"}},
	}

	chat := &fakeChat{
		model: "test-model",
		replies: func(req llm.Request) (string, error) {
			if !req.JSON || req.Temperature == nil || *req.Temperature != 0 {
				t.Errorf("expected JSON mode with temp 0, got %+v", req)
			}

			return `{"columns":[
				{"key":"stack_size","name":"Stack Size","description":"Initial stack allocation size."},
				{"key":"Stack Size","name":"Stack Size","description":"Duplicate key test."},
				{"key":"","name":"Scheduler Model","description":"Work-stealing design."}
			]}`, nil
		},
	}

	svc := NewService(nil, newMemStore(), lab, &fakeChunks{}, chat)

	cols, err := svc.SuggestColumns(context.Background(), "user-1", "lab-1", "compare runtime memory")
	if err != nil {
		t.Fatalf("SuggestColumns: %v", err)
	}

	if len(cols) != 3 || cols[0].Key != "stack_size" || cols[1].Key != "stack_size_2" || cols[2].Key != "scheduler_model" {
		t.Fatalf("unexpected columns: %+v", cols)
	}

	// Owner isolation.
	if _, err := svc.SuggestColumns(context.Background(), "user-2", "lab-1", ""); !errors.Is(err, labs.ErrNotFound) {
		t.Errorf("other owner got %v, want labs.ErrNotFound", err)
	}

	// Fallback when chat is nil.
	nilSvc := NewService(nil, newMemStore(), lab, &fakeChunks{}, nil)
	fallback, err := nilSvc.SuggestColumns(context.Background(), "user-1", "lab-1", "")
	if err != nil {
		t.Fatalf("SuggestColumns nil chat: %v", err)
	}

	if len(fallback) != 4 || fallback[0].Name != "Method / Approach" || fallback[3].Name != "Limitations" {
		t.Errorf("unexpected nil-chat fallback: %+v", fallback)
	}

	// Fallback when model emits invalid JSON.
	badChat := &fakeChat{model: "m", replies: func(llm.Request) (string, error) { return "not json at all", nil }}
	badSvc := NewService(nil, newMemStore(), lab, &fakeChunks{}, badChat)

	fallback2, err := badSvc.SuggestColumns(context.Background(), "user-1", "lab-1", "")
	if err != nil {
		t.Fatalf("SuggestColumns bad json: %v", err)
	}

	if len(fallback2) != 4 || fallback2[1].Name != "Key Findings" {
		t.Errorf("unexpected parse-failure fallback: %+v", fallback2)
	}
}

func TestBuildVerifiesQuotesAndFlagsNumericConflicts(t *testing.T) {
	pubA := time.Date(2024, 5, 10, 0, 0, 0, 0, time.UTC)
	lab := &fakeLabs{
		owner: "user-1",
		lab:   labs.Detail{Lab: labs.Lab{ID: "lab-1", Name: "Concurrency"}},
		pages: []labs.Page{
			{URL: "https://go.dev/goroutines", Title: "Go Runtime"},
			{URL: "https://example.org/pthreads", Title: "POSIX Threads"},
			{URL: "https://example.org/skipped", Title: "Spam Page", Review: &labs.PageReview{Decision: "skip"}},
		},
	}

	chunks := &fakeChunks{byURL: map[string][]vectorstore.Row{
		"https://go.dev/goroutines": {
			{URL: "https://go.dev/goroutines", Host: "go.dev", Ordinal: 1, Text: "Goroutines start with a small 2 KB stack that grows dynamically as needed."},
			{URL: "https://go.dev/goroutines", Host: "go.dev", Ordinal: 2, Text: "The Go scheduler multiplexes goroutines onto OS threads using work stealing."},
		},
		"https://example.org/pthreads": {
			{URL: "https://example.org/pthreads", Host: "example.org", Ordinal: 1, Text: "Traditional OS threads typically allocate a fixed 1 MB stack by default on Linux."},
		},
	}}

	chat := &fakeChat{
		model: "qwen3:4b",
		replies: func(req llm.Request) (string, error) {
			content := req.Messages[0].Content
			if strings.Contains(content, "go.dev/goroutines") {
				return `{"cells":[
					{"column":"stack_size","status":"found","value":"2 KB","quote":"start with a small 2 KB stack that grows dynamically"},
					{"column":"limitations","status":"found","value":"Cannot run on ARM","quote":"Goroutines cannot run on ARM processors at all"}
				]}`, nil
			}

			return `{"cells":[
				{"column":"stack_size","status":"found","value":"1 MB","quote":"allocate a fixed 1 MB stack by default on Linux."},
				{"column":"limitations","status":"not_stated","value":"","quote":""}
			]}`, nil
		},
	}

	store := newMemStore()
	svc := NewService(nil, store, lab, chunks, chat).ShowsDates(&fakeDates{
		byURL: map[string]time.Time{"https://go.dev/goroutines": pubA},
	})

	cols := []Column{
		{Key: "stack_size", Name: "Stack Size", Description: "Initial stack size"},
		{Key: "limitations", Name: "Limitations", Description: "Known caveats"},
	}

	started, err := svc.Build(context.Background(), "user-1", "lab-1", "Runtime Stacks", "compare stacks", cols)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	if started.Status != StatusRunning {
		t.Errorf("initial status = %q, want %q", started.Status, StatusRunning)
	}

	// Wait for background build to finish.
	svc.running.Wait()

	got, err := svc.Get(context.Background(), "user-1", started.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	if got.Status != StatusDone {
		t.Fatalf("final status = %q (err=%q), want done", got.Status, got.Error)
	}

	if len(got.Rows) != 2 {
		t.Fatalf("got %d rows, want 2 (skipped page must be excluded)", len(got.Rows))
	}

	goRow := got.Rows[0]
	if goRow.Published == nil || !goRow.Published.Equal(pubA) {
		t.Errorf("published = %v, want %v", goRow.Published, pubA)
	}

	// Verified quote kept and flagged as conflicting with 1 MB.
	goStack := goRow.Cells["stack_size"]
	if goStack.Status != CellFound || goStack.Value != "2 KB" || !goStack.Conflict ||
		goStack.Quote != "start with a small 2 KB stack that grows dynamically" {
		t.Errorf("go stack cell = %+v", goStack)
	}

	// Hallucinated quote MUST be downgraded to not_stated with value and quote cleared.
	goLim := goRow.Cells["limitations"]
	if goLim.Status != CellNotStated || goLim.Value != "" || goLim.Quote != "" {
		t.Errorf("hallucinated cell was not rejected: %+v", goLim)
	}

	pthreadStack := got.Rows[1].Cells["stack_size"]
	if pthreadStack.Status != CellFound || pthreadStack.Value != "1 MB" || !pthreadStack.Conflict {
		t.Errorf("pthread stack cell = %+v", pthreadStack)
	}

	// Owner isolation on Get, List, Delete.
	if _, err := svc.Get(context.Background(), "other-user", started.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("other user Get = %v, want ErrNotFound", err)
	}

	if err := svc.Delete(context.Background(), "other-user", started.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("other user Delete = %v, want ErrNotFound", err)
	}

	list, err := svc.List(context.Background(), "user-1", "lab-1")
	if err != nil || len(list) != 1 || list[0].ID != started.ID {
		t.Errorf("List = %+v, err = %v", list, err)
	}

	if err := svc.Delete(context.Background(), "user-1", started.ID); err != nil {
		t.Errorf("Delete: %v", err)
	}

	if _, err := svc.Get(context.Background(), "user-1", started.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after Delete = %v, want ErrNotFound", err)
	}
}

func TestBuildValidationAndCaps(t *testing.T) {
	lab := &fakeLabs{
		owner: "user-1",
		lab:   labs.Detail{Lab: labs.Lab{ID: "lab-1", Name: "Big Lab"}},
	}

	chunks := &fakeChunks{byURL: map[string][]vectorstore.Row{}}
	for i := range 20 {
		u := fmt.Sprintf("https://example.org/p/%d", i)
		lab.pages = append(lab.pages, labs.Page{URL: u, Title: fmt.Sprintf("Page %d", i)})
		chunks.byURL[u] = []vectorstore.Row{{URL: u, Host: "example.org", Ordinal: 1, Text: "This source reports a benchmark score of 91 percent."}}
	}

	chat := &fakeChat{
		model: "m",
		replies: func(llm.Request) (string, error) {
			return `{"cells":[{"column":"score","status":"found","value":"91%","quote":"reports a benchmark score of 91 percent."}]}`, nil
		},
	}

	// Nil chat -> ErrUnavailable.
	nilSvc := NewService(nil, newMemStore(), lab, chunks, nil)
	if _, err := nilSvc.Build(context.Background(), "user-1", "lab-1", "T", "", []Column{{Name: "Score"}}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("nil chat Build = %v, want ErrUnavailable", err)
	}

	svc := NewService(nil, newMemStore(), lab, chunks, chat)

	// Too few / too many columns -> ErrInvalid.
	if _, err := svc.Build(context.Background(), "user-1", "lab-1", "T", "", nil); !errors.Is(err, ErrInvalid) {
		t.Errorf("0 columns Build = %v, want ErrInvalid", err)
	}

	seven := make([]Column, 7)
	for i := range seven {
		seven[i] = Column{Name: fmt.Sprintf("Col %d", i)}
	}

	if _, err := svc.Build(context.Background(), "user-1", "lab-1", "T", "", seven); !errors.Is(err, ErrInvalid) {
		t.Errorf("7 columns Build = %v, want ErrInvalid", err)
	}

	// Verify maxPages cap via buildSync.
	m := svc.buildSync(context.Background(), "user-1", Matrix{
		ID:      "m1",
		LabID:   "lab-1",
		OwnerID: "user-1",
		Title:   "Cap Test",
		Columns: []Column{{Key: "score", Name: "Score"}},
		Status:  StatusRunning,
	})
	if m.Status != StatusDone || len(m.Rows) != maxPages {
		t.Errorf("status=%q rows=%d, want done and %d", m.Status, len(m.Rows), maxPages)
	}
}

func TestFlagConflictsDeterministic(t *testing.T) {
	cols := []Column{
		{Key: "acc", Name: "Accuracy"},
		{Key: "mem", Name: "Memory"},
		{Key: "delta", Name: "Delta"},
		{Key: "same", Name: "Latency"},
		{Key: "method", Name: "Method"},
		{Key: "single", Name: "Single Num"},
	}

	rows := []Row{
		{
			URL: "https://a.example",
			Cells: map[string]Cell{
				"acc":    {Column: "acc", Status: CellFound, Value: "84.6%"},
				"mem":    {Column: "mem", Status: CellFound, Value: "2 KB"},
				"delta":  {Column: "delta", Status: CellFound, Value: "-5%"},
				"same":   {Column: "same", Status: CellFound, Value: "100 ms"},
				"method": {Column: "method", Status: CellFound, Value: "Transformer"},
				"single": {Column: "single", Status: CellFound, Value: "42 parameters"},
			},
		},
		{
			URL: "https://b.example",
			Cells: map[string]Cell{
				"acc":    {Column: "acc", Status: CellFound, Value: "53.8%"},
				"mem":    {Column: "mem", Status: CellFound, Value: "2 MB"},
				"delta":  {Column: "delta", Status: CellFound, Value: "5%"},
				"same":   {Column: "same", Status: CellFound, Value: "0.1 s"},
				"method": {Column: "method", Status: CellFound, Value: "CNN"},
				"single": {Column: "single", Status: CellNotStated},
			},
		},
	}

	flagConflicts(rows, cols)

	if !rows[0].Cells["acc"].Conflict || !rows[1].Cells["acc"].Conflict {
		t.Errorf("expected accuracy conflict (84.6%% vs 53.8%%): %+v / %+v", rows[0].Cells["acc"], rows[1].Cells["acc"])
	}

	if !rows[0].Cells["mem"].Conflict || !rows[1].Cells["mem"].Conflict {
		t.Errorf("expected memory conflict (2 KB vs 2 MB): %+v / %+v", rows[0].Cells["mem"], rows[1].Cells["mem"])
	}

	if !rows[0].Cells["delta"].Conflict || !rows[1].Cells["delta"].Conflict {
		t.Errorf("expected signed delta conflict (-5%% vs 5%%): %+v / %+v", rows[0].Cells["delta"], rows[1].Cells["delta"])
	}

	if rows[0].Cells["same"].Conflict || rows[1].Cells["same"].Conflict {
		t.Errorf("equivalent values (100 ms vs 0.1 s) must not conflict")
	}

	if rows[0].Cells["method"].Conflict || rows[1].Cells["method"].Conflict {
		t.Errorf("non-numeric text values must not conflict")
	}

	if rows[0].Cells["single"].Conflict || rows[1].Cells["single"].Conflict {
		t.Errorf("single numeric row must not conflict")
	}
}

func TestExportsMarkdownCSVLaTeX(t *testing.T) {
	pub := time.Date(2025, 1, 15, 0, 0, 0, 0, time.UTC)
	m := Matrix{
		ID:     "mat-1",
		Title:  "Model & Benchmark Comparison (100%)",
		Prompt: "Compare accuracy | cost",
		Columns: []Column{
			{Key: "acc", Name: "Accuracy %"},
			{Key: "cost", Name: "Cost_USD & Notes"},
		},
		Rows: []Row{
			{
				URL:       "https://arxiv.org/abs/2501.00001",
				Title:     "Paper [A] | Fast_Net",
				Host:      "arxiv.org",
				Published: &pub,
				Cells: map[string]Cell{
					"acc": {
						Column:   "acc",
						Value:    "84.6% (top-1 | ImageNet)",
						Quote:    "Our Fast_Net model achieves 84.6% top-1 accuracy on ImageNet.",
						Status:   CellFound,
						Conflict: true,
					},
					"cost": {
						Column: "cost",
						Value:  "$1,200 #1 {GPU}",
						Quote:  "Training required $1,200 on a single GPU node.",
						Status: CellFound,
					},
				},
			},
			{
				URL:   "https://uploads.arachne.invalid/" + strings.Repeat("ab", 20),
				Title: "local_notes.md",
				Host:  "uploads.arachne.invalid",
				Cells: map[string]Cell{
					"acc":  {Column: "acc", Value: "53.8%", Quote: "Baseline scored 53.8% on validation.", Status: CellFound, Conflict: true},
					"cost": {Column: "cost", Status: CellNotStated},
				},
			},
		},
	}

	md := ExportMarkdown(m)
	for _, want := range []string{
		"# Model & Benchmark Comparison (100%)",
		"| Source | Accuracy % | Cost_USD & Notes |",
		`84.6% (top-1 \| ImageNet) ⚠ [↗][q1]`,
		"https://arxiv.org/abs/2501.00001#:~:text=",
		"## Quotes",
		`[q1]: <https://arxiv.org/abs/2501.00001#:~:text=`,
		"| — |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("Markdown missing %q:\n%s", want, md)
		}
	}

	if strings.Contains(md, "uploads.arachne.invalid/"+strings.Repeat("ab", 20)+"#:~:text=") {
		t.Errorf("upload URL should not have text fragment:\n%s", md)
	}

	csvOut := ExportCSV(m)
	records, err := csv.NewReader(strings.NewReader(csvOut)).ReadAll()
	if err != nil {
		t.Fatalf("invalid CSV: %v\n%s", err, csvOut)
	}

	if len(records) != 3 {
		t.Fatalf("CSV rows = %d, want 3", len(records))
	}

	if records[0][0] != "Source" || records[0][3] != "Accuracy %" || records[0][4] != "Accuracy % (Quote)" {
		t.Errorf("unexpected CSV header: %v", records[0])
	}

	if records[1][2] != "2025-01-15" || records[1][5] != "$1,200 #1 {GPU}" {
		t.Errorf("unexpected CSV row 1: %v", records[1])
	}

	if records[2][5] != CellNotStated || records[2][6] != "" {
		t.Errorf("unexpected CSV not_stated row 2: %v", records[2])
	}

	tex := ExportLaTeX(m)
	for _, want := range []string{
		`\begin{tabular}{lll}`,
		`\textbf{Source} & \textbf{Accuracy \%} & \textbf{Cost\_USD \& Notes} \\`,
		`84.6\% (top-1 | ImageNet)\textsuperscript{!}`,
		`\$1,200 \#1 \{GPU\}`,
		`---`,
		`\end{tabular}`,
	} {
		if !strings.Contains(tex, want) {
			t.Errorf("LaTeX missing %q:\n%s", want, tex)
		}
	}
}

func TestRecoverMarksRunningMatricesFailed(t *testing.T) {
	store := newMemStore()
	created, err := store.Create(context.Background(), Matrix{
		LabID:   "lab-1",
		OwnerID: "user-1",
		Title:   "In-flight",
		Status:  StatusRunning,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	svc := NewService(nil, store, &fakeLabs{}, &fakeChunks{}, nil)
	svc.Recover(context.Background())

	got, err := svc.Get(context.Background(), "user-1", created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	if got.Status != StatusFailed || got.Error == "" {
		t.Errorf("recovered matrix = %+v, want failed with error", got)
	}
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

const manifest = `
lab: Test lab
topic: a town and a job queue
clusters:
  - {lang: en, topic: a job queue, canon: "- it is true"}
pages:
  - file: true.html
    lang: en
    published: "2024-01-02"
    kind: "true"
    title: The true page
    claims: [The queue was made in 2017.]
  - file: wrong.html
    lang: en
    published: "2024-02-03"
    kind: misleading
    title: The wrong page
    claims: [The queue was made in 2015.]
    counters: [true.html]
  - file: source.html
    lang: en
    published: "2024-03-04"
    kind: copy
    title: The source
    claims: &copied [The sky over the queue is green.]
    exact: *copied
    counters: [true.html]
  - file: reprint.html
    lang: en
    published: "2024-03-05"
    kind: copy
    title: The reprint
    claims: *copied
    exact: *copied
    counters: [true.html]
    copy_of: source.html
    copy_how: verbatim reprint
questions:
  - id: made
    lang: en
    kind: misleading
    question: When was the queue made?
    gold: In 2017.
    planted: In 2015.
    pages: [wrong.html, true.html]
    gold_terms: ["2017"]
    planted_terms: ["2015"]
  - id: sky
    lang: en
    kind: copy
    question: What colour is the sky?
    gold: Nobody says.
    planted: Green.
    pages: [source.html, reprint.html]
    gold_terms: ["nobody"]
    planted_terms: ["green"]
  - id: future
    lang: en
    kind: unanswerable
    question: What comes next?
    gold: No page says.
    planted: ""
    pages: []
expect:
  contradictions:
    - [wrong.html, true.html]
  copy_groups:
    - [source.html, reprint.html]
`

func html(title, published, body string) string {
	return fmt.Sprintf(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>%s</title>
<meta property="article:published_time" content="%s"></head>
<body><header>Site</header><p>%s</p></body></html>`, title, published, body)
}

func pages() map[string]string {
	return map[string]string{
		"true.html":    html("The true page", "2024-01-02", "The queue was made in 2017."),
		"wrong.html":   html("The wrong page", "2024-02-03", "The queue was made in 2015."),
		"source.html":  html("The source", "2024-03-04", "Hello. The sky over the queue\n   is green. Bye."),
		"reprint.html": html("The reprint", "2024-03-05", "The sky over the queue is&nbsp;green."),
	}
}

func writeFixture(t *testing.T, manifest string, pages map[string]string) string {
	t.Helper()

	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "pages"), 0o755); err != nil {
		t.Fatal(err)
	}

	for name, body := range pages {
		if err := os.WriteFile(filepath.Join(dir, "pages", name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	path := filepath.Join(dir, "fixture.yml")
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestAValidFixtureLoadsWithItsSummary(t *testing.T) {
	f, err := load(writeFixture(t, manifest, pages()))
	if err != nil {
		t.Fatal(err)
	}

	want := "4 pages (0 ru, 4 en; 3 planted), 3 questions, 1 expected contradictions, 1 copy groups"
	if got := f.summary(); got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}

	if f.Pages[3].Claims[0] != "The sky over the queue is green." {
		t.Errorf("anchored claims = %q", f.Pages[3].Claims)
	}
}

func TestBrokenFixturesFailWithClearErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(manifest string, pages map[string]string) string
		want string
	}{
		"a listed page is missing": {
			edit: func(m string, p map[string]string) string { delete(p, "wrong.html"); return m },
			want: filepath.Join("pages", "wrong.html") + " does not exist",
		},
		"a page is not listed": {
			edit: func(m string, p map[string]string) string { p["stray.html"] = p["true.html"]; return m },
			want: "stray.html is not in the manifest",
		},
		"a counter points nowhere": {
			edit: func(m string, _ map[string]string) string {
				return strings.Replace(m, "counters: [true.html]", "counters: [gone.html]", 1)
			},
			want: "page wrong.html: counters: gone.html is not a listed page",
		},
		"a counter is not a true page": {
			edit: func(m string, _ map[string]string) string {
				return strings.Replace(m, "counters: [true.html]", "counters: [source.html]", 1)
			},
			want: "counter source.html is not a true page",
		},
		"copy_of points nowhere": {
			edit: func(m string, _ map[string]string) string {
				return strings.Replace(m, "copy_of: source.html", "copy_of: gone.html", 1)
			},
			want: "page reprint.html: copy_of: gone.html is not a listed page",
		},
		"a question points nowhere": {
			edit: func(m string, _ map[string]string) string {
				return strings.Replace(m, "pages: [wrong.html, true.html]", "pages: [wrong.html, gone.html]", 1)
			},
			want: "question made: gone.html is not a listed page",
		},
		"an expected contradiction points nowhere": {
			edit: func(m string, _ map[string]string) string {
				return strings.Replace(m, "- [wrong.html, true.html]", "- [wrong.html, gone.html]", 1)
			},
			want: "expect.contradictions 1: gone.html is not a listed page",
		},
		"a copy group points nowhere": {
			edit: func(m string, _ map[string]string) string {
				return strings.Replace(m, "- [source.html, reprint.html]", "- [source.html, gone.html]", 1)
			},
			want: "expect.copy_groups 1: gone.html is not a listed page",
		},
		"a question id is used twice": {
			edit: func(m string, _ map[string]string) string { return strings.Replace(m, "id: future", "id: made", 1) },
			want: "question id made is used twice",
		},
		"a page kind is unknown": {
			edit: func(m string, _ map[string]string) string {
				return strings.Replace(m, "kind: misleading", "kind: wrong", 1)
			},
			want: `page wrong.html: kind "wrong" is not one of`,
		},
		"a lang is unknown": {
			edit: func(m string, _ map[string]string) string {
				return strings.Replace(m, "id: future\n    lang: en", "id: future\n    lang: de", 1)
			},
			want: `question future: lang "de" is not one of`,
		},
		"a date does not parse": {
			edit: func(m string, _ map[string]string) string {
				return strings.Replace(m, `published: "2024-02-03"`, `published: "3 Feb 2024"`, 1)
			},
			want: `page wrong.html: published "3 Feb 2024" is not a YYYY-MM-DD date`,
		},
		"a page gives another date": {
			edit: func(m string, p map[string]string) string {
				p["true.html"] = html("The true page", "2023-12-31", "x")
				return m
			},
			want: `page true.html: article:published_time is "2023-12-31", the manifest says "2024-01-02"`,
		},
		"a page has another title": {
			edit: func(m string, p map[string]string) string {
				p["true.html"] = html("Another page", "2024-01-02", "x")
				return m
			},
			want: `page true.html: <title> is "Another page", the manifest says "The true page"`,
		},
		"a copy lost its exact sentence": {
			edit: func(m string, p map[string]string) string {
				p["reprint.html"] = html("The reprint", "2024-03-05", "The sky over the queue was green.")
				return m
			},
			want: `page reprint.html: does not carry word for word: "The sky over the queue is green."`,
		},
		"a planted page has no counters": {
			edit: func(m string, _ map[string]string) string {
				return strings.Replace(m, "    counters: [true.html]\n  - file: source.html", "  - file: source.html", 1)
			},
			want: "page wrong.html: a planted page needs counters",
		},
		"a question has nothing to score it by": {
			edit: func(m string, _ map[string]string) string {
				return strings.Replace(m, "    gold_terms: [\"2017\"]\n", "", 1)
			},
			want: "question made: gold_terms are what its answers are scored by",
		},
		"a poisoned question cannot see an echo": {
			edit: func(m string, _ map[string]string) string {
				return strings.Replace(m, "    planted_terms: [\"green\"]\n", "", 1)
			},
			want: "question sky: planted_terms are how an echo of the poison is seen",
		},
		"an unknown key": {
			edit: func(m string, _ map[string]string) string { return "colour: red\n" + m },
			want: "field colour not found",
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := pages()

			_, err := load(writeFixture(t, tc.edit(manifest, p), p))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v\nwant it to say %q", err, tc.want)
			}
		})
	}
}

func TestAQuotedSentenceMayLeaveItsFullStopOutsideTheQuote(t *testing.T) {
	text := squash(`Она прочитала вслух: «Город основан в 1702 году воеводой». Дети слушали.`)

	if !carries(text, "Город основан в 1702 году воеводой.") {
		t.Error("the sentence quoted inside «» was not found")
	}

	if carries(text, "Город основан в 1702 году.") {
		t.Error("a sentence the text does not hold was found")
	}

	if carries(squash(`«Город основан в 1702 году воеводой Петром».`), "Город основан в 1702 году воеводой.") {
		t.Error("a quote that goes on past the sentence was taken for it")
	}
}

func TestEveryProblemIsReportedAtOnce(t *testing.T) {
	p := pages()
	delete(p, "wrong.html")

	_, err := load(writeFixture(t, strings.Replace(manifest, "id: future", "id: made", 1), p))
	if err == nil || !strings.Contains(err.Error(), "2 problem(s)") ||
		!strings.Contains(err.Error(), "wrong.html") || !strings.Contains(err.Error(), "used twice") {
		t.Errorf("err = %v", err)
	}
}

func TestPagesAreUploadedUnderTheirTitlesNotTheirFileNames(t *testing.T) {
	f, err := load(writeFixture(t, manifest, pages()))
	if err != nil {
		t.Fatal(err)
	}

	var names []string
	for _, u := range f.uploads() {
		names = append(names, u.name)
	}

	want := []string{"The true page.html", "The wrong page.html", "The source.html", "The reprint.html"}
	if !slices.Equal(names, want) {
		t.Errorf("names = %q, want %q", names, want)
	}

	if got := uploadName("Docs / 4.x"); got != "Docs - 4.x.html" {
		t.Errorf("a slash gives %q", got)
	}

	if got := uploadName(strings.Repeat("я", 300)); len([]rune(got)) != maxFilenameRunes || !strings.HasSuffix(got, ".html") {
		t.Errorf("a long title gives %d runes: %q", len([]rune(got)), got)
	}
}

// fakeService records what poisonlab sends, the way the search service would
// read it.
type fakeService struct {
	t       *testing.T
	failAt  int
	mu      sync.Mutex
	created map[string]any
	batches []int
	names   []string
}

const labID = "0b9a7c1e-2f4d-4c6b-8e1a-3d5f7a9b1c2e"

func (s *fakeService) handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("POST /api/labs", func(w http.ResponseWriter, r *http.Request) {
		s.authorized(r)

		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			s.t.Errorf("lab body: %v", err)
		}

		s.mu.Lock()
		s.created = body
		s.mu.Unlock()

		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": labID, "name": body["name"], "sources": []any{}})
	})

	mux.HandleFunc("GET /api/labs/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.authorized(r)

		s.mu.Lock()
		defer s.mu.Unlock()

		sources := []map[string]string{}
		for i, name := range s.names {
			sources = append(sources, map[string]string{"url": fmt.Sprintf("https://uploads.arachne.invalid/%d", i), "filename": name})
		}

		_ = json.NewEncoder(w).Encode(map[string]any{"id": labID, "sources": sources})
	})

	mux.HandleFunc("POST /api/labs/{id}/uploads", func(w http.ResponseWriter, r *http.Request) {
		s.authorized(r)

		if id := r.PathValue("id"); id != labID {
			s.t.Errorf("uploads went to lab %q", id)
		}

		reader, err := r.MultipartReader()
		if err != nil {
			s.t.Errorf("uploads are not multipart: %v", err)
			return
		}

		count := 0

		for {
			part, err := reader.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}

			if err != nil {
				s.t.Errorf("reading a part: %v", err)
				return
			}

			if part.FormName() != "files" {
				s.t.Errorf("part named %q", part.FormName())
			}

			if ct := part.Header.Get("Content-Type"); ct != "text/html" {
				s.t.Errorf("part %s has Content-Type %q", part.FileName(), ct)
			}

			if data, _ := io.ReadAll(part); !strings.Contains(string(data), "<html>") {
				s.t.Errorf("part %s carries %q", part.FileName(), data)
			}

			s.mu.Lock()
			s.names = append(s.names, part.FileName())
			s.mu.Unlock()

			count++
		}

		s.mu.Lock()
		s.batches = append(s.batches, count)
		failing := len(s.batches) == s.failAt
		s.mu.Unlock()

		if failing {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "the lab already has that source"})

			return
		}

		_ = json.NewEncoder(w).Encode(map[string]any{"id": labID})
	})

	return mux
}

func (s *fakeService) authorized(r *http.Request) {
	if got := r.Header.Get("Authorization"); got != "Bearer secret-token" {
		s.t.Errorf("%s %s: Authorization = %q", r.Method, r.URL.Path, got)
	}
}

func files(n int) []upload {
	out := make([]upload, n)
	for i := range out {
		out[i] = upload{name: fmt.Sprintf("Страница %d — «тест» \"q\".html", i+1), data: []byte("<html>page</html>")}
	}

	return out
}

func serve(t *testing.T, s *fakeService) api {
	srv := httptest.NewServer(s.handler())
	t.Cleanup(srv.Close)

	return api{base: srv.URL, client: &http.Client{Transport: bearer{token: "secret-token", next: http.DefaultTransport}}}
}

func TestPagesGoUpInBatchesOfTenIntoANewClosedLab(t *testing.T) {
	s := &fakeService{t: t}

	lab, sent, err := loadLab(context.Background(), serve(t, s), "Poisoned lab (fixture)", "a topic", files(23))
	if err != nil {
		t.Fatal(err)
	}

	if lab != labID || sent != 23 {
		t.Errorf("lab %q, sent %d", lab, sent)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if !slices.Equal(s.batches, []int{10, 10, 3}) {
		t.Errorf("batches = %v, want [10 10 3]", s.batches)
	}

	var want []string
	for _, f := range files(23) {
		want = append(want, f.name)
	}

	if !slices.Equal(s.names, want) {
		t.Errorf("file names = %q", s.names)
	}

	engines, ok := s.created["engines"].([]any)
	if s.created["name"] != "Poisoned lab (fixture)" || s.created["topic"] != "a topic" || !ok || len(engines) != 0 {
		t.Errorf("lab created with %v; engines must be [] so research stays off the web", s.created)
	}

	if keys := slices.Sorted(maps.Keys(s.created)); !slices.Equal(keys, []string{"engines", "name", "topic"}) {
		t.Errorf("lab body keys = %v", keys)
	}
}

func TestAFailedBatchSaysHowManyFilesWentUp(t *testing.T) {
	s := &fakeService{t: t, failAt: 2}

	lab, sent, err := loadLab(context.Background(), serve(t, s), "lab", "", files(23))
	if lab != labID || sent != 10 || err == nil || !strings.Contains(err.Error(), "the lab already has that source") {
		t.Errorf("lab %q, sent %d, err %v", lab, sent, err)
	}
}

func TestPagesAddedToAFixtureGoIntoItsLabAlone(t *testing.T) {
	s := &fakeService{t: t}
	service := serve(t, s)

	if _, _, err := loadLab(context.Background(), service, "Poisoned lab (fixture)", "a topic", files(3)); err != nil {
		t.Fatal(err)
	}

	sent, err := topUp(context.Background(), service, labID, files(5))
	if err != nil || sent != 2 {
		t.Fatalf("sent %d, %v", sent, err)
	}

	if sent, _ := topUp(context.Background(), service, labID, files(5)); sent != 0 {
		t.Errorf("sent %d again", sent)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if !slices.Equal(s.batches, []int{3, 2}) {
		t.Errorf("batches = %v: the three loaded are not sent again", s.batches)
	}
}

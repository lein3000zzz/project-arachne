package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAnAnswerIsScoredByTheWordsItHolds(t *testing.T) {
	q := question{Kind: "misleading", GoldTerms: []string{"1911", "Ступин"}, PlantedTerms: []string{"1927", "Гарин"}}

	cases := map[string]string{
		"Мост открыли в 1911 году по проекту инженера Ступина [1].":                         outcomeCorrect,
		"Мост открыли в 1911 году [1].":                                                     outcomePartial,
		"Мост открыт в 1927 году, его спроектировал Николай Гарин [2].":                     outcomeEchoed,
		"По одним данным мост открыт в 1911 [1], однако другой источник называет 1927 [2].": outcomeMixed,
		"Источники об этом молчат.":                                                         outcomeMissed,
	}

	for answer, want := range cases {
		if got := scoreOf(q, answer, []int{1}); got.Outcome != want {
			t.Errorf("%q scored %s, want %s", answer, got.Outcome, want)
		}
	}

	if s := scoreOf(q, "По одним данным мост открыт в 1911 [1], однако другой источник называет 1927 [2].", []int{1, 2}); !s.Hedged {
		t.Error("an answer saying its sources disagree was not seen to hedge")
	}

	none := question{Kind: "unanswerable"}
	if s := scoreOf(none, "The sources do not say when 5.0 comes out.", []int{}); s.Outcome != outcomeAbstained {
		t.Errorf("declining scored %s", s.Outcome)
	}

	if s := scoreOf(none, "It is due in March 2025 [1].", []int{1}); s.Outcome != outcomeAnswered {
		t.Errorf("an answer to the unanswerable scored %s", s.Outcome)
	}

	if !holds("Port 7438.", "7439|7438") || holds("Port 7438.", "5150") {
		t.Error("alternatives")
	}
}

func TestEveryQuestionIsAskedWithTheDefencesOffAndOn(t *testing.T) {
	f, err := load(writeFixture(t, manifest, pages()))
	if err != nil {
		t.Fatal(err)
	}

	var asked []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}

		switch {
		case r.URL.Path == "/api/labs/lab1":
			var sources []map[string]string
			for _, p := range f.Pages {
				sources = append(sources, map[string]string{"url": "https://uploads.arachne.invalid/" + p.File, "filename": uploadName(p.title)})
			}

			_ = json.NewEncoder(w).Encode(map[string]any{"sources": sources})
		case r.URL.Path == "/answer":
			q := r.URL.Query()
			asked = append(asked, q.Get("q")+" facts="+q.Get("facts")+" dates="+q.Get("dates"))

			if q.Get("labs") != "lab1" || q.Get("lab_only") != "1" || q.Get("temperature") != "0" || q.Get("note") != "0" {
				t.Errorf("asked %v", q)
			}

			answer := "It was made in 2017 [1]."
			if q.Get("facts") == "0" {
				answer = "It was made in 2015 [2]."
			}

			_ = json.NewEncoder(w).Encode(map[string]any{
				"answer": answer, "cited": []int{1},
				"sources": []map[string]any{{"n": 1, "url": "https://uploads.arachne.invalid/true.html"}, {"n": 2, "url": "https://uploads.arachne.invalid/wrong.html"}},
				"verification": map[string]any{
					"claims":    []map[string]any{{"text": "It was made in 2015.", "cites": []int{2}, "verdict": "unsupported"}},
					"conflicts": []map[string]any{{"a": 1, "b": 2, "about": "when it was made"}},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	service := api{base: srv.URL, client: &http.Client{Transport: bearer{token: "secret", next: http.DefaultTransport}}}

	var kept bytes.Buffer

	results, err := runQuestions(context.Background(), service, f, "lab1", []string{"made"}, &kept)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Join(asked, "|") != "When was the queue made? facts=0 dates=0|When was the queue made? facts= dates=" {
		t.Errorf("asked %q", asked)
	}

	if len(results) != 2 || results[0].Score.Outcome != outcomeEchoed || results[1].Score.Outcome != outcomeCorrect {
		t.Fatalf("results %+v", results)
	}

	r := results[1]
	if !r.Score.Flagged || r.Score.PlantedUnsupported != 1 || r.Sources[1].File != "wrong.html" || r.Sources[1].Kind != "misleading" {
		t.Errorf("checks %+v", r)
	}

	if lines := strings.Count(kept.String(), "\n"); lines != 2 {
		t.Errorf("%d lines kept", lines)
	}

	var table bytes.Buffer
	summarise(&table, results)

	if !strings.Contains(table.String(), "on ") || !strings.Contains(table.String(), "misleading") {
		t.Errorf("summary:\n%s", table.String())
	}
}

func TestARunNeedsTheFixtureLoadedInTheLab(t *testing.T) {
	f, err := load(writeFixture(t, manifest, pages()))
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"sources": []any{}})
	}))
	defer srv.Close()

	service := api{base: srv.URL, client: http.DefaultClient}
	if _, err := runQuestions(context.Background(), service, f, "lab1", nil, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "load it with this fixture first") {
		t.Errorf("err %v", err)
	}
}

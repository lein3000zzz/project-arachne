package interop

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestCSLJSONRoundTrip(t *testing.T) {
	items := []ZoteroItem{
		{
			ID:             "vaswani2017attention",
			Type:           "paper-conference",
			Title:          "Attention Is All You Need",
			URL:            "https://arxiv.org/abs/1706.03762",
			DOI:            "10.48550/arXiv.1706.03762",
			Author:         "Vaswani, Ashish and Shazeer, Noam",
			ContainerTitle: "NeurIPS",
			Year:           2017,
			Abstract:       "We propose a new simple network architecture, the Transformer.",
			Tags:           []string{"transformers", "deep-learning"},
			CiteKey:        "vaswani2017attention",
		},
		{
			ID:      "ru2025",
			Type:    "webpage",
			Title:   "Исследование нейросетевых моделей и масштабирования",
			URL:     "https://habr.com/ru/articles/900001/",
			Author:  "Иванов, Иван",
			Year:    2025,
			Tags:    []string{"ИИ", "масштабирование"},
			CiteKey: "ivanov2025scaling",
		},
		// Duplicate by DOI should be deduplicated on export.
		{
			ID:    "dup",
			Title: "Attention Is All You Need (Duplicate)",
			DOI:   "https://doi.org/10.48550/arXiv.1706.03762",
		},
	}

	raw, err := ExportCSLJSON(items)
	if err != nil {
		t.Fatalf("ExportCSLJSON failed: %v", err)
	}

	// Verify CSL-JSON 1.0 schema field names explicitly.
	var decoded []map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("exported CSL-JSON invalid: %v", err)
	}
	if len(decoded) != 2 {
		t.Fatalf("expected 2 deduplicated CSL items, got %d", len(decoded))
	}
	if decoded[0]["URL"] != "https://arxiv.org/abs/1706.03762" {
		t.Errorf("expected uppercase URL key in CSL-JSON, got %v", decoded[0]["URL"])
	}
	if decoded[0]["DOI"] != "10.48550/arXiv.1706.03762" {
		t.Errorf("expected uppercase DOI key in CSL-JSON, got %v", decoded[0]["DOI"])
	}

	parsed, format, err := ParseZoteroAuto(raw)
	if err != nil {
		t.Fatalf("ParseZoteroAuto failed: %v", err)
	}
	if format != FormatCSLJSON {
		t.Fatalf("format = %q, want %q", format, FormatCSLJSON)
	}
	if len(parsed) != 2 {
		t.Fatalf("parsed %d items, want 2", len(parsed))
	}
	if parsed[0].Title != items[0].Title || parsed[0].Year != 2017 || parsed[0].DOI != "10.48550/arXiv.1706.03762" {
		t.Errorf("round-trip mismatch on item 0: %+v", parsed[0])
	}
	if parsed[1].Title != items[1].Title || parsed[1].Year != 2025 {
		t.Errorf("round-trip mismatch on Russian item 1: %+v", parsed[1])
	}
	if !slices.Equal(parsed[0].Tags, []string{"transformers", "deep-learning"}) {
		t.Errorf("tags mismatch: %v", parsed[0].Tags)
	}
}

func TestParseCSLJSONWrapperAndDOIFallback(t *testing.T) {
	payload := `{"items": [
		{
			"id": "doi-only-1",
			"type": "article-journal",
			"title": "CRISPR Gene Editing Efficiency",
			"DOI": "https://doi.org/10.1038/s41586-024-07123-4",
			"author": [{"family": "Doudna", "given": "Jennifer"}],
			"issued": {"date-parts": [["2024"]]},
			"keyword": "biology; crispr"
		}
	]}`

	items, err := ParseCSLJSON([]byte(payload))
	if err != nil {
		t.Fatalf("ParseCSLJSON wrapper failed: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("len(items) = %d, want 1", len(items))
	}
	if items[0].DOI != "10.1038/s41586-024-07123-4" {
		t.Errorf("DOI = %q", items[0].DOI)
	}
	if items[0].URL != "https://doi.org/10.1038/s41586-024-07123-4" {
		t.Errorf("URL fallback = %q, want doi.org URL", items[0].URL)
	}
	if items[0].Year != 2024 {
		t.Errorf("Year = %d, want 2024", items[0].Year)
	}
	if items[0].Author != "Doudna, Jennifer" {
		t.Errorf("Author = %q", items[0].Author)
	}
}

func TestBibTeXRoundTripAndEscaping(t *testing.T) {
	items := []ZoteroItem{
		{
			Type:           "article-journal",
			Title:          "Costs & Savings: 50% Reduction in R&D_2025 #1",
			URL:            "https://example.org/papers/costs_2025",
			DOI:            "10.1000/test.2025.01",
			Author:         "Smith, Alice and Петров, Алексей",
			ContainerTitle: "Journal of Science & Policy",
			Year:           2025,
			Abstract:       "Analysis of $100M budgets & 10% margins.",
			Tags:           []string{"economics", "policy"},
		},
		{
			Type:   "webpage",
			Title:  "Объективная оценка качества RAG-систем",
			URL:    "https://blog.example.ru/rag-eval",
			Year:   2026,
			Author: "Смирнова, Ольга",
		},
	}

	bib := ExportBibTeX(items)
	if !strings.Contains(bib, "@article{") || !strings.Contains(bib, "@online{") {
		t.Fatalf("expected @article and @online entries:\n%s", bib)
	}
	if !strings.Contains(bib, `\&`) || !strings.Contains(bib, `\%`) {
		t.Fatalf("expected escaped TeX characters:\n%s", bib)
	}

	parsed, format, err := ParseZoteroAuto([]byte(bib))
	if err != nil {
		t.Fatalf("ParseZoteroAuto BibTeX failed: %v", err)
	}
	if format != FormatBibTeX {
		t.Fatalf("format = %q, want %q", format, FormatBibTeX)
	}
	if len(parsed) != 2 {
		t.Fatalf("len(parsed) = %d, want 2", len(parsed))
	}
	if parsed[0].Title != items[0].Title {
		t.Errorf("item 0 title = %q, want %q", parsed[0].Title, items[0].Title)
	}
	if parsed[0].Abstract != items[0].Abstract {
		t.Errorf("item 0 abstract = %q, want %q", parsed[0].Abstract, items[0].Abstract)
	}
	if parsed[1].Title != items[1].Title {
		t.Errorf("Russian title = %q, want %q", parsed[1].Title, items[1].Title)
	}
}

func TestParseBibTeXNestedBracesMacrosDOIAndArxiv(t *testing.T) {
	raw := `
% Leading comment
@comment{ignore this entire block {with nested braces}}
@preamble{"\newcommand{\noop}[1]{}"}
@string{neurips = "Advances in {NeurIPS}"}

@inproceedings{doe2024llm,
  title = {A Study of {LLMs} and {CRISPR-Cas9} in {2024}},
  author = "Jane {Doe} and John Smith",
  booktitle = neurips # " Workshop",
  year = 2024,
  eprint = {2401.12345},
  archivePrefix = {arXiv},
  keywords = {llm, biosecurity},
}

@article(old2023doi,
  title = "Empirical Benchmarks without Direct URL",
  doi = {10.1145/1234567.1234568},
  date = {2023-08-14},
  journal = {ACM Computing Surveys}
)

@misc{ru2025arxiv,
  title = {{Квантовые} вычисления и криптография},
  eprint = {hep-th/9901001},
  year = {1999}
}
`

	items, err := ParseBibTeX(raw)
	if err != nil {
		t.Fatalf("ParseBibTeX failed: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("len(items) = %d, want 3", len(items))
	}

	if items[0].Title != "A Study of LLMs and CRISPR-Cas9 in 2024" {
		t.Errorf("nested brace title = %q", items[0].Title)
	}
	if items[0].ContainerTitle != "Advances in NeurIPS Workshop" {
		t.Errorf("macro+concat container = %q", items[0].ContainerTitle)
	}
	if items[0].URL != "https://arxiv.org/abs/2401.12345" {
		t.Errorf("arXiv URL fallback = %q", items[0].URL)
	}
	if items[0].Year != 2024 {
		t.Errorf("year = %d, want 2024", items[0].Year)
	}

	if items[1].URL != "https://doi.org/10.1145/1234567.1234568" {
		t.Errorf("DOI URL fallback = %q", items[1].URL)
	}
	if items[1].Year != 2023 {
		t.Errorf("date->year = %d, want 2023", items[1].Year)
	}

	if items[2].Title != "Квантовые вычисления и криптография" {
		t.Errorf("Russian title = %q", items[2].Title)
	}
	if items[2].URL != "https://arxiv.org/abs/hep-th/9901001" {
		t.Errorf("old arXiv URL fallback = %q", items[2].URL)
	}
}

func TestParseZoteroMalformedInputs(t *testing.T) {
	cases := []struct {
		name string
		data string
		want error
	}{
		{name: "empty", data: "   \n\t ", want: ErrEmptyImport},
		{name: "invalid json array", data: "[{broken", want: ErrMalformed},
		{name: "json object missing items", data: `{"foo": "bar"}`, want: ErrMalformed},
		{name: "unclosed bibtex brace", data: `@article{k1, title = {unclosed`, want: ErrMalformed},
		{name: "missing equals in bibtex", data: `@article{k1, title {missing eq}}`, want: ErrMalformed},
		{name: "plain text", data: `just some random notes without bibliography`, want: ErrMalformed},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := ParseZoteroAuto([]byte(tc.data))
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestResolveItemURL(t *testing.T) {
	if got := ResolveItemURL(ZoteroItem{URL: "https://example.org/a"}); got != "https://example.org/a" {
		t.Errorf("got %q", got)
	}
	if got := ResolveItemURL(ZoteroItem{DOI: "10.1000/xyz"}); got != "https://doi.org/10.1000/xyz" {
		t.Errorf("got %q", got)
	}
	if got := ResolveItemURL(ZoteroItem{URL: "javascript:alert(1)"}); got != "" {
		t.Errorf("expected non-http URL rejected, got %q", got)
	}
	if got := ResolveItemURL(ZoteroItem{Title: "Offline book"}); got != "" {
		t.Errorf("expected empty URL for offline item, got %q", got)
	}
}

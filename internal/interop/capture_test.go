package interop

import (
	"slices"
	"testing"
)

func TestSniffCaptureDOIsAndArXiv(t *testing.T) {
	cases := []struct {
		name           string
		input          string
		wantKind       string
		wantNormalized string
		wantURLs       []string
		wantCount      int
	}{
		{
			name:           "bare DOI",
			input:          "10.1145/3591296",
			wantKind:       CaptureKindDOI,
			wantNormalized: "https://doi.org/10.1145/3591296",
			wantURLs:       []string{"https://doi.org/10.1145/3591296"},
			wantCount:      1,
		},
		{
			name:           "prefixed DOI with trailing period",
			input:          "doi:10.1038/s41586-024-00001-1.",
			wantKind:       CaptureKindDOI,
			wantNormalized: "https://doi.org/10.1038/s41586-024-00001-1",
			wantURLs:       []string{"https://doi.org/10.1038/s41586-024-00001-1"},
			wantCount:      1,
		},
		{
			name:           "arxiv prefixed ID",
			input:          "arXiv:2506.18096",
			wantKind:       CaptureKindArXiv,
			wantNormalized: "https://arxiv.org/abs/2506.18096",
			wantURLs:       []string{"https://arxiv.org/abs/2506.18096"},
			wantCount:      1,
		},
		{
			name:           "bare arxiv ID with version stripped",
			input:          "2506.18096v2",
			wantKind:       CaptureKindArXiv,
			wantNormalized: "https://arxiv.org/abs/2506.18096",
			wantURLs:       []string{"https://arxiv.org/abs/2506.18096"},
			wantCount:      1,
		},
		{
			name:           "arxiv pdf url normalized to abs",
			input:          "https://arxiv.org/pdf/2506.18096v3.pdf",
			wantKind:       CaptureKindArXiv,
			wantNormalized: "https://arxiv.org/abs/2506.18096",
			wantURLs:       []string{"https://arxiv.org/abs/2506.18096"},
			wantCount:      1,
		},
		{
			name:           "single standard URL",
			input:          "https://rust-lang.org/learn",
			wantKind:       CaptureKindURL,
			wantNormalized: "https://rust-lang.org/learn",
			wantURLs:       []string{"https://rust-lang.org/learn"},
			wantCount:      1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SniffCapture(tc.input)
			if got.Kind != tc.wantKind {
				t.Errorf("Kind = %q, want %q", got.Kind, tc.wantKind)
			}
			if got.Normalized != tc.wantNormalized {
				t.Errorf("Normalized = %q, want %q", got.Normalized, tc.wantNormalized)
			}
			if !slices.Equal(got.URLs, tc.wantURLs) {
				t.Errorf("URLs = %v, want %v", got.URLs, tc.wantURLs)
			}
			if got.ItemCount != tc.wantCount {
				t.Errorf("ItemCount = %d, want %d", got.ItemCount, tc.wantCount)
			}
			if got.Label == "" {
				t.Errorf("expected non-empty Label")
			}
		})
	}
}

func TestSniffCaptureMultiLineURLsBibTeXCSLAndQuestions(t *testing.T) {
	// Multi-line URL list with duplicates and markdown bullets.
	multi := "- https://example.org/a\n- https://example.org/b\nhttps://example.org/a\n10.1145/3591296\n"
	got := SniffCapture(multi)
	if got.Kind != CaptureKindURL || got.ItemCount != 3 {
		t.Fatalf("multi-line URLs: %+v", got)
	}
	wantMulti := []string{"https://example.org/a", "https://example.org/b", "https://doi.org/10.1145/3591296"}
	if !slices.Equal(got.URLs, wantMulti) {
		t.Errorf("multi URLs = %v, want %v", got.URLs, wantMulti)
	}

	// BibTeX.
	bib := `@article{vaswani2017,
  title = {Attention Is All You Need},
  author = {Vaswani, Ashish},
  year = {2017},
  eprint = {1706.03762},
  archivePrefix = {arXiv}
}`
	gotBib := SniffCapture(bib)
	if gotBib.Kind != CaptureKindBibTeX || gotBib.ItemCount != 1 {
		t.Fatalf("BibTeX sniff: %+v", gotBib)
	}
	if !slices.Equal(gotBib.URLs, []string{"https://arxiv.org/abs/1706.03762"}) {
		t.Errorf("BibTeX URLs = %v", gotBib.URLs)
	}

	// CSL-JSON.
	csl := `[{"type":"article-journal","title":"Raft Consensus","DOI":"10.1145/1234567"},{"type":"webpage","title":"Go Docs","URL":"https://go.dev/doc/"}]`
	gotCSL := SniffCapture(csl)
	if gotCSL.Kind != CaptureKindCSLJSON || gotCSL.ItemCount != 2 {
		t.Fatalf("CSL-JSON sniff: %+v", gotCSL)
	}
	wantCSL := []string{"https://doi.org/10.1145/1234567", "https://go.dev/doc/"}
	if !slices.Equal(gotCSL.URLs, wantCSL) {
		t.Errorf("CSL URLs = %v, want %v", gotCSL.URLs, wantCSL)
	}

	// Plain question (including multi-line question).
	gotQ := SniffCapture("How do Rust arena allocators compare\nwith Go's garbage collector?")
	if gotQ.Kind != CaptureKindQuestion || gotQ.ItemCount != 0 || len(gotQ.URLs) != 0 {
		t.Fatalf("question sniff: %+v", gotQ)
	}
	if gotQ.Normalized != "How do Rust arena allocators compare with Go's garbage collector?" {
		t.Errorf("question Normalized = %q", gotQ.Normalized)
	}
}

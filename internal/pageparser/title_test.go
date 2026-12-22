package pageparser

import (
	"testing"

	"go.uber.org/zap"
)

func TestCleanTitlePreservesValidTitles(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{raw: "  Memory Safety\n\tin Systems   Programming  ", want: "Memory Safety in Systems Programming"},
		{raw: "Civil Engineering Handbook", want: "Civil Engineering Handbook"},
		{raw: "How Cloudflare's Just a Moment Challenge Works", want: "How Cloudflare's Just a Moment Challenge Works"},
		{raw: "The Art of War: Volume IV", want: "The Art of War: Volume IV"},
	}

	for _, tc := range cases {
		if got := CleanTitle(tc.raw, "Fallback Heading From Body", "https://example.org/fallback-slug.html"); got != tc.want {
			t.Errorf("CleanTitle(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestCleanTitleRejectsGarbageAndUsesFallbackOrder(t *testing.T) {
	garbageTitles := []string{
		"",
		"   \n\t ",
		"i",
		"1",
		"-",
		"pdf",
		"ii",
		"IV",
		"VIII",
		"12345",
		"Untitled",
		"Document",
		"Index",
		"Home",
		"Microsoft Word - draft_final.docx",
		"Just a moment...",
		"Attention Required! | Cloudflare",
		"DDoS-Guard",
	}

	body := "Skip to main content\nhttps://example.org/banner\nPage 1 of 12\n\n## Scalable Region-Based Memory Management\nDetails follow."
	rawURL := "https://systems.example.org/papers/region_memory.pdf"

	for _, raw := range garbageTitles {
		got := CleanTitle(raw, body, rawURL)
		if got != "Scalable Region-Based Memory Management" {
			t.Errorf("CleanTitle(%q, body, url) = %q, want body heading fallback", raw, got)
		}
	}
}

func TestCleanTitleURLPathAndHostFallbacks(t *testing.T) {
	// Fallback 2: cleaned last meaningful path segment.
	cases := []struct {
		name string
		raw  string
		body string
		url  string
		want string
	}{
		{
			name: "pdf filename slug",
			raw:  "i",
			body: "short\nPage 1\nPrivacy policy for visitors",
			url:  "https://research.example.org/2025/borrow-checker_notes.pdf",
			want: "borrow checker notes",
		},
		{
			name: "skips generic index.html to parent segment",
			raw:  "Index",
			body: "",
			url:  "https://docs.example.org/memory-allocators/index.html",
			want: "memory allocators",
		},
		{
			name: "percent decoded segment",
			raw:  "Untitled",
			body: "",
			url:  "https://example.org/papers/Distributed%20Consensus%20Notes.html",
			want: "Distributed Consensus Notes",
		},
		{
			name: "falls back to hostname when path has no meaningful segment",
			raw:  "1",
			body: "",
			url:  "https://www.arxiv.org/abs/2506.18096",
			want: "arxiv.org",
		},
		{
			name: "root url falls back to hostname",
			raw:  "Home",
			body: "",
			url:  "https://www.rust-lang.org/",
			want: "rust-lang.org",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CleanTitle(tc.raw, tc.body, tc.url); got != tc.want {
				t.Errorf("CleanTitle(%q, ..., %q) = %q, want %q", tc.raw, tc.url, got, tc.want)
			}
		})
	}
}

func TestParserBasicExtractTitle(t *testing.T) {
	p := NewParserRepo(zap.NewNop().Sugar())

	htmlGarbageTitle := []byte(`<!doctype html>
<html>
<head><title>i</title></head>
<body>
  <nav>Home About Docs</nav>
  <main>
    <h1>Lock-Free Ring Buffers in Go</h1>
    <p>Detailed analysis of single-producer single-consumer queues.</p>
  </main>
</body>
</html>`)

	if got := p.ExtractTitle(htmlGarbageTitle, "https://systems.example.org/p/1"); got != "Lock-Free Ring Buffers in Go" {
		t.Errorf("ExtractTitle(garbage <title>) = %q, want h1 heading", got)
	}

	htmlInterstitialTitle := []byte(`<html><head><title>Just a moment...</title></head><body><p>tiny</p></body></html>`)
	if got := p.ExtractTitle(htmlInterstitialTitle, "https://journal.example.org/papers/sparse-attention.pdf"); got != "sparse attention" {
		t.Errorf("ExtractTitle(interstitial <title>) = %q, want URL slug fallback", got)
	}

	htmlGoodTitle := []byte("<html><head><title>  Zero-Copy\n  Parsing  </title></head><body><h1>Other</h1></body></html>")
	if got := p.ExtractTitle(htmlGoodTitle, "https://example.org/a"); got != "Zero-Copy Parsing" {
		t.Errorf("ExtractTitle(good <title>) = %q, want %q", got, "Zero-Copy Parsing")
	}
}

func TestCleanTitleReturnsEmptyForJunkWithoutFallbacks(t *testing.T) {
	junk := []string{
		"",
		"146",
		"1057",
		"146.pdf",
		"1057.pdf",
		"Untitled",
		"Untitled document",
		"Untitled-1",
		"Untitled 2.docx",
		"Microsoft Word - chapter1.docx",
		"Microsoft Excel - metrics.xlsx",
		"document",
		"document.pdf",
		"No Title",
	}

	for _, raw := range junk {
		if got := CleanTitle(raw, "", ""); got != "" {
			t.Errorf("CleanTitle(%q, \"\", \"\") = %q, want empty string", raw, got)
		}
	}
}

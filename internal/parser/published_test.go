package parser

import (
	"bytes"
	"testing"
	"time"

	"github.com/PuerkitoBio/goquery"
)

func TestDatesAreReadInTheFormsPagesUse(t *testing.T) {
	for in, want := range map[string]string{
		"2016-05-01":                "2016-05-01",
		"2016-05-01T10:20:30Z":      "2016-05-01",
		"2016-05-01T10:20:30+03:00": "2016-05-01",
		"2016/05/01":                "2016-05-01",
		"01.05.2016":                "2016-05-01",
		"May 1, 2016":               "2016-05-01",
		"2016":                      "2016-01-01",
	} {
		got, ok := ParseDate(in)
		if !ok || got.Format(time.DateOnly) != want {
			t.Errorf("%q: %v %v, want %s", in, got, ok, want)
		}
	}

	for _, bad := range []string{"", "yesterday", "1066-10-14", "2999-01-01", "12345"} {
		if got, ok := ParseDate(bad); ok {
			t.Errorf("%q read as %v", bad, got)
		}
	}
}

func TestAPagesPublicationDateComesFromItsMetadata(t *testing.T) {
	doc := func(html string) *goquery.Document {
		d, _ := goquery.NewDocumentFromReader(bytes.NewReader([]byte(html)))
		return d
	}

	cases := map[string]string{
		`<meta name="citation_publication_date" content="2015/12/10"><meta property="article:published_time" content="2020-01-01">`:     "2015-12-10",
		`<meta property="article:published_time" content="2021-03-04T08:00:00Z">`:                                                       "2021-03-04",
		`<script type="application/ld+json">{"@graph":[{"@type":"WebPage"},{"@type":"Article","datePublished":"2019-07-02"}]}</script>`: "2019-07-02",
	}

	for html, want := range cases {
		if got := publishedDate(doc("<html><head>" + html + "</head><body>x</body></html>")); got.Format(time.DateOnly) != want {
			t.Errorf("%s: %v, want %s", html, got, want)
		}
	}

	if got := publishedDate(doc(`<html><body><p>Updated 2024-01-01</p></body></html>`)); !got.IsZero() {
		t.Errorf("a date in the text taken: %v", got)
	}
}

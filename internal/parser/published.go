package parser

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
)

// Where a page says when it was published, most specific first: scholarly
// tags, then article and schema.org ones. A page's own dates in its text are
// not read - "updated", "accessed", a footer's year - they mislead more than
// they tell.
var publishedMeta = []string{
	`meta[name="citation_publication_date"]`,
	`meta[name="citation_date"]`,
	`meta[name="citation_online_date"]`,
	`meta[property="article:published_time"]`,
	`meta[name="article:published_time"]`,
	`meta[itemprop="datePublished"]`,
	`meta[name="dc.date.issued"]`,
	`meta[name="DC.date.issued"]`,
	`meta[name="dcterms.issued"]`,
	`meta[name="dc.date"]`,
	`meta[name="DC.date"]`,
	`meta[name="date"]`,
	`meta[name="pubdate"]`,
}

// publishedDate is when the HTML page says it was published, or the zero time.
func publishedDate(doc *goquery.Document) time.Time {
	if doc == nil {
		return time.Time{}
	}

	for _, selector := range publishedMeta {
		if v, ok := doc.Find(selector).First().Attr("content"); ok {
			if t, ok := ParseDate(v); ok {
				return t
			}
		}
	}

	var found time.Time

	doc.Find(`script[type="application/ld+json"]`).EachWithBreak(func(_ int, s *goquery.Selection) bool {
		found = jsonLDDate([]byte(s.Text()))
		return found.IsZero()
	})

	return found
}

// jsonLDDate looks for datePublished in a JSON-LD block, at its top, in a
// list, or in an @graph.
func jsonLDDate(raw []byte) time.Time {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return time.Time{}
	}

	var walk func(v any, depth int) time.Time
	walk = func(v any, depth int) time.Time {
		if depth > 4 {
			return time.Time{}
		}

		switch x := v.(type) {
		case map[string]any:
			if s, ok := x["datePublished"].(string); ok {
				if t, ok := ParseDate(s); ok {
					return t
				}
			}

			if g, ok := x["@graph"]; ok {
				return walk(g, depth+1)
			}
		case []any:
			for _, item := range x {
				if t := walk(item, depth+1); !t.IsZero() {
					return t
				}
			}
		}

		return time.Time{}
	}

	return walk(v, 0)
}

var dateLayouts = []string{
	time.RFC3339,
	"2006-01-02T15:04:05Z0700",
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
	"2006-01-02",
	"2006/01/02",
	"2006/1/2",
	"02.01.2006",
	"2.1.2006",
	"January 2, 2006",
	"Jan 2, 2006",
	"2 January 2006",
	"2 Jan 2006",
	"Mon, 02 Jan 2006 15:04:05 -0700",
	"2006-01",
	"2006",
}

// ParseDate reads a publication date in the forms pages and document
// metadata use. Dates before 1800 or after next year are taken for noise.
func ParseDate(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 64 {
		return time.Time{}, false
	}

	for _, layout := range dateLayouts {
		t, err := time.Parse(layout, s)
		if err != nil {
			continue
		}

		if t.Year() < 1800 || t.Year() > time.Now().Year()+1 {
			return time.Time{}, false
		}

		return t.UTC(), true
	}

	return time.Time{}, false
}

package artifacts

import (
	"net/url"
	"strings"
	"testing"
)

func TestATextFragmentOpensThePageAtTheQuote(t *testing.T) {
	for _, c := range []struct{ name, url, quote, want string }{
		{"short", "https://arxiv.org/abs/1512.03385", "residual learning framework",
			"https://arxiv.org/abs/1512.03385#:~:text=residual%20learning%20framework"},
		{"commas and dashes", "https://d2l.ai/resnet.html", "deeper networks, however, are harder-to-train",
			"https://d2l.ai/resnet.html#:~:text=deeper%20networks%2C%20however%2C%20are%20harder%2Dto%2Dtrain"},
		{"a dash at an end is not context", "https://a.dev/", "- the list item -",
			"https://a.dev/#:~:text=%2D%20the%20list%20item%20%2D"},
		{"ampersand and percent", "https://a.dev/", "R&D spending rose 5% in 2020",
			"https://a.dev/#:~:text=R%26D%20spending%20rose%205%25%20in%202020"},
		{"one word", "https://a.dev/", "  ResNet  ", "https://a.dev/#:~:text=ResNet"},
		{"spacing", "https://a.dev/", "residual\n\t learning", "https://a.dev/#:~:text=residual%20learning"},
		{"Russian", "https://habr.com/ru/articles/1/", "Глубокие сети",
			"https://habr.com/ru/articles/1/#:~:text=%D0%93%D0%BB%D1%83%D0%B1%D0%BE%D0%BA%D0%B8%D0%B5%20%D1%81%D0%B5%D1%82%D0%B8"},
		{"ten words stay whole", "https://a.dev/", "one two three four five six seven eight nine ten",
			"https://a.dev/#:~:text=one%20two%20three%20four%20five%20six%20seven%20eight%20nine%20ten"},
		{"long: its ends", "https://arxiv.org/abs/1512.03385",
			"We present a residual learning framework to ease the training of networks that are substantially deeper than those used previously.",
			"https://arxiv.org/abs/1512.03385#:~:text=We%20present%20a%20residual%20learning,deeper%20than%20those%20used%20previously."},
		{"ellipsis: the longest piece", "https://a.dev/", "residual learning ... eases the training of deeper networks … a lot",
			"https://a.dev/#:~:text=eases%20the%20training%20of%20deeper%20networks"},
		{"the page's own fragment stays", "https://go.dev/doc#intro", "the Go programming language",
			"https://go.dev/doc#intro:~:text=the%20Go%20programming%20language"},
		{"a directive already there", "https://a.dev/#:~:text=foo", "bar baz",
			"https://a.dev/#:~:text=foo&text=bar%20baz"},
		{"no words", "https://a.dev/", " … ", ""},
	} {
		if got := TextFragment(c.url, c.quote); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

func TestALongRussianQuoteIsCutToItsEnds(t *testing.T) {
	quote := "Остаточные сети облегчают обучение сетей, которые значительно глубже, чем использовавшиеся ранее, — до 152 слоёв."
	got := TextFragment("https://habr.com/ru/articles/1/", quote)

	directive, ok := strings.CutPrefix(got, "https://habr.com/ru/articles/1/#:~:text=")
	if !ok || strings.ContainsFunc(directive, func(r rune) bool { return r > 127 || r == ' ' || r == '-' }) {
		t.Fatalf("not an escaped directive: %s", got)
	}

	ends := strings.Split(directive, ",")
	if len(ends) != 2 {
		t.Fatalf("want start and end, got %q", ends)
	}

	start, _ := url.PathUnescape(ends[0])
	end, _ := url.PathUnescape(ends[1])

	if start != "Остаточные сети облегчают обучение сетей," || end != "ранее, — до 152 слоёв." {
		t.Errorf("start %q, end %q", start, end)
	}
}

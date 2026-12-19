package facts

import "testing"

func TestDetectLang(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
	}{
		{name: "english", text: "The bridge opened to rail traffic in 2016.", want: "en"},
		{name: "russian", text: "Мост открылся для железнодорожного движения в 2016 году.", want: "ru"},
		{name: "mixed ru with technical english", text: "Сервис на Go запускается в Docker Compose и хранит данные в PostgreSQL.", want: "ru"},
		{name: "mixed ru at 30 percent cyrillic", text: "Docker Compose и Go работают.", want: "ru"},
		{name: "cjk han", text: "東京の橋は2016年に開通した。", want: "cjk"},
		{name: "cjk hangul", text: "서울 지하철은 1974년에 개통되었다.", want: "cjk"},
		{name: "mixed cjk with technical english", text: "GoとDockerでマイクロサービスを構築する。", want: "cjk"},
		{name: "numbers only", text: "2016-2026: 420 / 950", want: ""},
		{name: "too short", text: "Go 1", want: ""},
		{name: "empty", text: "   ", want: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := detectLang(tc.text); got != tc.want {
				t.Errorf("detectLang(%q) = %q, want %q", tc.text, got, tc.want)
			}
		})
	}
}

func TestFactLangFallsBackToClaim(t *testing.T) {
	if got := factLang(LabFact{Claim: "Мост открылся в 2016 году."}); got != "ru" {
		t.Errorf("empty quote fallback = %q, want ru", got)
	}

	if got := factLang(LabFact{Quote: "The bridge opened in 2016.", Claim: "Мост открылся в 2016 году."}); got != "en" {
		t.Errorf("quote precedence = %q, want en", got)
	}
}

package questions

import (
	"errors"
	"strings"
	"testing"
	"web-crawler/internal/answer"
)

func TestAnAnswerFallsShortOfTheLabForAReason(t *testing.T) {
	answered := answer.Result{Scope: answer.ScopeLabs, Cited: []int{1}}

	cases := []struct {
		name string
		res  answer.Result
		err  error
		gap  string
		ok   bool
	}{
		{"answered", answered, nil, "", true},
		{"nothing anywhere", answer.Result{Scope: answer.ScopeNone}, answer.ErrNoSources, GapNothing, true},
		{"the model failed", answered, errors.New("model down"), "", false},
		{"the shared base filled in", answer.Result{Scope: answer.ScopeWidened, Cited: []int{1}}, nil, GapWidened, true},
		{"nothing relevant", answer.Result{Scope: answer.ScopeLabs, Weak: true, Cited: []int{1}}, nil, GapWeak, true},
		{"nothing cited", answer.Result{Scope: answer.ScopeLabs, Cited: []int{}}, nil, GapUncited, true},
	}

	for _, c := range cases {
		if gap, ok := GapOf(c.res, c.err); gap != c.gap || ok != c.ok {
			t.Errorf("%s: %q %v", c.name, gap, ok)
		}
	}
}

func TestAQuestionNormalisesToItself(t *testing.T) {
	long := strings.Repeat("a", maxQuestionRunes-1) + " and more"
	if once := normalize(long); normalize(once) != once || strings.HasSuffix(once, " ") {
		t.Errorf("normalised %q, again %q", once, normalize(once))
	}
}

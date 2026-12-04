package research

import (
	"context"
	"errors"
	"strings"
	"testing"
	"web-crawler/internal/labs"

	"go.uber.org/zap"
)

// topicEmbedder points each text at the topic its words name, so the test
// says which subtopic a question is about.
type topicEmbedder struct{ calls int }

func (e *topicEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	e.calls++
	out := make([][]float32, len(texts))

	for i, t := range texts {
		t = strings.ToLower(t)
		v := []float32{0, 0, 0, 1}

		switch {
		case strings.Contains(t, "block"):
			v = []float32{1, 0, 0, 0}
		case strings.Contains(t, "train"):
			v = []float32{0, 1, 0, 0}
		case strings.Contains(t, "gpu"):
			// Close to training, as the margins between real subtopics are.
			v = []float32{0, 0.98, 0.2, 0}
		}

		out[i] = v
	}

	return out, nil
}

func (*topicEmbedder) Model() string { return "topics" }

func TestAnAnswerSaysHowWellTheLabCoversItsQuestion(t *testing.T) {
	store, lab := steeredLab()
	store.subtopics = append(store.subtopics, Subtopic{ID: idOf(3), Name: "GPUs", Focus: "gpu hardware"})
	emb := &topicEmbedder{}
	s := NewService(zap.NewNop().Sugar(), store, lab, nil, &fakeScholar{}, &model{}, testConfig()).WithEmbedder(emb)
	ctx := context.Background()

	fits, err := s.Coverage(ctx, idOf(1), []string{idOf(3)}, "how are blocks built?")
	if err != nil || len(fits) != 1 || !fits[0].Researched || fits[0].LabName != "ResNets" {
		t.Fatalf("%+v, %v", fits, err)
	}

	if subs := fits[0].Subtopics; len(subs) != 1 || subs[0].Name != "Blocks" || subs[0].Kept != 1 || subs[0].In != 0 || !subs[0].Thin {
		t.Errorf("a question about blocks: %+v - one kept work, none read: thin", subs)
	}

	// Two subtopics too close to tell apart are both named.
	fits, _ = s.Coverage(ctx, idOf(1), []string{idOf(3)}, "how is it trained on a gpu")
	if subs := fits[0].Subtopics; len(subs) != 2 || subs[0].Name != "Training" || subs[1].Name != "GPUs" {
		t.Errorf("close subtopics: %+v", subs)
	}

	// A question none matches names none.
	if fits, _ := s.Coverage(ctx, idOf(1), []string{idOf(3)}, "how do I bake bread"); len(fits[0].Subtopics) != 0 {
		t.Errorf("an unrelated question: %+v", fits[0].Subtopics)
	}

	calls := emb.calls
	_, _ = s.Coverage(ctx, idOf(1), []string{idOf(3)}, "blocks again")

	if emb.calls != calls+1 {
		t.Errorf("subtopics embedded again: %d calls for one question", emb.calls-calls)
	}

	lab.getErr = labs.ErrNotFound
	if _, err := s.Coverage(ctx, idOf(9), []string{idOf(3)}, "blocks"); !errors.Is(err, labs.ErrNotFound) {
		t.Errorf("someone else's lab: %v", err)
	}
}

func TestALabNeverResearchedSaysSo(t *testing.T) {
	store := newMemStore()
	lab := &fakeLabs{lab: labs.Detail{Lab: labs.Lab{ID: idOf(3), Name: "Empty"}}}
	s := NewService(zap.NewNop().Sugar(), store, lab, nil, &fakeScholar{}, &model{}, testConfig()).WithEmbedder(&topicEmbedder{})

	fits, err := s.Coverage(context.Background(), idOf(1), []string{idOf(3)}, "blocks")
	if err != nil || len(fits) != 1 || fits[0].Researched || fits[0].Share != nil {
		t.Errorf("%+v, %v", fits, err)
	}

	if _, err := NewService(zap.NewNop().Sugar(), store, lab, nil, &fakeScholar{}, &model{}, testConfig()).
		Coverage(context.Background(), idOf(1), []string{idOf(3)}, "blocks"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("without an embedder: %v", err)
	}
}

func TestTheCoverageEstimateIsARangeAndNeedsWorksFoundBothWays(t *testing.T) {
	works := func(search, citations, both int) []Work {
		var out []Work
		add := func(channels ...string) {
			w := Work{}
			for _, c := range channels {
				w.Finds = append(w.Finds, Find{Channel: c})
			}
			out = append(out, w)
		}

		for range both {
			add(ChannelSearch, ChannelCiting)
		}
		for range search - both {
			add(ChannelSearch)
		}
		for range citations - both {
			add(ChannelReference)
		}

		return out
	}

	if e := estimate(works(20, 20, 2)); e != nil {
		t.Errorf("two works found both ways gave an estimate: %+v", e)
	}

	e := estimate(works(40, 30, 10))
	if e == nil {
		t.Fatal("no estimate")
	}

	if e.Found != 60 || e.Total < e.Found || !(e.ShareLow < e.Share && e.Share < e.ShareHigh) || e.ShareHigh > 1 {
		t.Errorf("%+v: the share sits inside its range, which never passes 1", e)
	}
}

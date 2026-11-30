package research

import (
	"context"
	"math"
	"slices"
	"sync"
	"web-crawler/internal/embedding"
)

// Fit is how well a lab's research covers a question: the subtopics the
// question is about, and how much of what exists on each was found and read.
type Fit struct {
	LabID      string `json:"lab_id"`
	LabName    string `json:"lab_name"`
	Researched bool   `json:"researched"`
	// The lab's topic as a whole: nil while too few works were found to tell.
	Share *float64 `json:"share,omitempty"`
	// Empty when no subtopic matches the question closely: the lab's research
	// is then reported as a whole, never a guessed subtopic.
	Subtopics []SubtopicFit `json:"subtopics"`
}

type SubtopicFit struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Share *float64 `json:"share,omitempty"`
	Kept  int      `json:"kept"`
	In    int      `json:"in"`
	// Too little found or read to answer from with confidence.
	Thin bool `json:"thin"`
}

const (
	// On a lab of six close subtopics, the right one came first for 12 of 14
	// questions, often by under 0.05; unrelated questions scored at most 0.32.
	fitFloor = 0.40
	// Subtopics this close to the best are named with it: the margins are
	// too small to pick one.
	fitBand = 0.03
	// A subtopic with less than this share of what exists found, or fewer
	// documents than thinIn in the lab, is thin.
	thinShare = 0.30
	thinIn    = 3
	// Most subtopic embeddings kept between questions.
	maxFitCache = 2000
)

const fitInstruction = "Instruct: Given a question, retrieve the research subtopic that covers it\nQuery: "

// WithEmbedder lets the service tell which subtopics a question is about.
// Without one, Coverage says it is unavailable.
func (s *Service) WithEmbedder(e embedding.Embedder) *Service {
	s.embedder = e
	return s
}

// fitCache keeps subtopic embeddings by text: they change only when a
// subtopic is renamed, and every question asks for them.
type fitCache struct {
	mu      sync.Mutex
	model   string
	vectors map[string][]float32
}

func (c *fitCache) get(model, text string) ([]float32, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.model != model {
		return nil, false
	}

	v, ok := c.vectors[text]

	return v, ok
}

func (c *fitCache) put(model, text string, v []float32) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.model != model || len(c.vectors) > maxFitCache {
		c.model, c.vectors = model, map[string][]float32{}
	}

	c.vectors[text] = v
}

// Coverage says, lab by lab, how well what was found covers the question.
func (s *Service) Coverage(ctx context.Context, ownerID string, labIDs []string, question string) ([]Fit, error) {
	if s.embedder == nil {
		return nil, ErrUnavailable
	}

	var asked []float32

	out := make([]Fit, 0, len(labIDs))

	for _, lab := range labIDs {
		detail, err := s.labs.Get(ctx, ownerID, lab)
		if err != nil {
			return nil, err
		}

		fit := Fit{LabID: lab, LabName: detail.Name, Subtopics: []SubtopicFit{}}

		subs, err := s.store.Subtopics(ctx, lab)
		if err != nil {
			return nil, err
		}

		works, err := s.store.Works(ctx, lab)
		if err != nil {
			return nil, err
		}

		fit.Researched = len(works) > 0
		if !fit.Researched {
			out = append(out, fit)
			continue
		}

		c := coverageOf(subs, works)
		if c.Estimate != nil {
			fit.Share = &c.Estimate.Share
		}

		if len(subs) > 0 && asked == nil {
			if asked, err = s.embed(ctx, fitInstruction+question, false); err != nil {
				return nil, err
			}
		}

		fit.Subtopics, err = s.matching(ctx, asked, subs, c)
		if err != nil {
			return nil, err
		}

		out = append(out, fit)
	}

	return out, nil
}

func (s *Service) matching(ctx context.Context, question []float32, subs []Subtopic, c Coverage) ([]SubtopicFit, error) {
	type scored struct {
		i     int
		score float64
	}

	var all []scored

	for i, sub := range subs {
		v, err := s.embed(ctx, sub.Name+": "+sub.Focus, true)
		if err != nil {
			return nil, err
		}

		all = append(all, scored{i, dot(question, v)})
	}

	slices.SortFunc(all, func(a, b scored) int {
		switch {
		case a.score > b.score:
			return -1
		case a.score < b.score:
			return 1
		}

		return 0
	})

	out := []SubtopicFit{}
	if len(all) == 0 || all[0].score < fitFloor {
		return out, nil
	}

	for _, sc := range all {
		if sc.score < all[0].score-fitBand {
			break
		}

		sub := subs[sc.i]
		f := SubtopicFit{ID: sub.ID, Name: sub.Name}

		for _, sc := range c.Subtopics {
			if sc.ID == sub.ID {
				f.Kept, f.In = sc.Kept, sc.In
				if sc.Estimate != nil {
					f.Share = &sc.Estimate.Share
				}
			}
		}

		f.Thin = f.In < thinIn || (f.Share != nil && *f.Share < thinShare)
		out = append(out, f)
	}

	return out, nil
}

// embed gives a unit vector, a subtopic's from the cache when it has one.
func (s *Service) embed(ctx context.Context, text string, cache bool) ([]float32, error) {
	if cache {
		if v, ok := s.fits.get(s.embedder.Model(), text); ok {
			return v, nil
		}
	}

	vectors, err := s.embedder.Embed(ctx, []string{text})
	if err != nil {
		return nil, err
	}

	if len(vectors) != 1 {
		return nil, ErrUnavailable
	}

	v := unit(vectors[0])
	if cache {
		s.fits.put(s.embedder.Model(), text, v)
	}

	return v, nil
}

func unit(v []float32) []float32 {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}

	out := make([]float32, len(v))
	if sum == 0 {
		return out
	}

	n := float32(math.Sqrt(sum))
	for i, x := range v {
		out[i] = x / n
	}

	return out
}

func dot(a, b []float32) float64 {
	if len(a) != len(b) {
		return 0
	}

	var s float32
	for i := range a {
		s += a[i] * b[i]
	}

	return float64(s)
}

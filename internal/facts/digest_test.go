package facts

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"web-crawler/internal/llm"
	"web-crawler/internal/vectorstore"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestAPagesChunksArePlannedAcrossIt(t *testing.T) {
	for _, c := range []struct {
		chunks, most int
		want         []int
	}{
		{3, 12, []int{0, 1, 2}},
		{100, 4, []int{0, 1, 33, 99}},
		{13, 12, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 12}},
		{5, 1, []int{0, 4}},
	} {
		got := Plan(c.chunks, c.most)
		if c.most > 1 && !slices.Equal(got, c.want) {
			t.Errorf("%d of %d: %v, want %v", c.most, c.chunks, got, c.want)
		}

		for _, n := range got {
			if n < 0 || n >= c.chunks {
				t.Errorf("%d of %d: chunk %d does not exist", c.most, c.chunks, n)
			}
		}
	}

	for chunks := 1; chunks < 60; chunks++ {
		for most := 2; most < 15; most++ {
			if got := Plan(chunks, most); len(got) != min(chunks, most) {
				t.Fatalf("%d of %d: %v", most, chunks, got)
			}
		}
	}
}

type memStore struct {
	due      []Due
	versions []string
	saved    map[int]Digested
	skipped  map[string]string
}

func (m *memStore) Skip(_ context.Context, url, _, reason string) error {
	if m.skipped == nil {
		m.skipped = map[string]string{}
	}

	m.skipped[url] = reason

	return nil
}

func (m *memStore) Due(context.Context, int) ([]Due, error) { return m.due, nil }

func (m *memStore) Version(_ context.Context, url, review, index string, planned []int, _ []ChunkText) error {
	m.versions = append(m.versions, fmt.Sprint(url, review, index, planned))
	return nil
}

func (m *memStore) Undigested(_ context.Context, _, _ string, ordinals []int) ([]int, error) {
	return slices.DeleteFunc(slices.Clone(ordinals), func(n int) bool { _, ok := m.saved[n]; return ok }), nil
}

func (m *memStore) SaveChunk(_ context.Context, _, _ string, d Digested) error {
	m.saved[d.Ordinal] = d
	return nil
}

func (m *memStore) Lead(context.Context) (func(), bool, error) { return func() {}, true, nil }

type pages map[string][]vectorstore.Row

func (p pages) Chunks(_ context.Context, url string) ([]vectorstore.Row, error) { return p[url], nil }

type replies struct {
	byText map[string]string
	err    error
}

func (r replies) Stream(_ context.Context, req llm.Request, _ func(string) error) (llm.Response, error) {
	for text, reply := range r.byText {
		if strings.Contains(req.Messages[0].Content, text) {
			return llm.Response{Text: reply}, nil
		}
	}

	return llm.Response{}, r.err
}

func (replies) Model() string { return "small" }

func TestDuePagesAreDigestedAsFarAsPlanned(t *testing.T) {
	now := time.Now()
	row := func(n int, text string) vectorstore.Row {
		return vectorstore.Row{URL: "u", Ordinal: int32(n), Text: text, ContentHash: "i1", IndexedAt: now.UnixMilli()}
	}

	chunks := pages{"u": {row(2, "Chiefs outside the constitution compete with the state."), row(0, "Henn measures state capacity by distance to the capital."),
		row(1, "Garbled text the model cannot read at all here.")}}
	model := replies{byText: map[string]string{
		"Henn measures": `{"facts":[{"claim":"Henn measures state capacity by distance to the capital.","about":"state capacity","sentences":[1]}]}`,
		"Garbled":       `I am sorry.`,
		"Chiefs":        `{"facts":[]}`,
	}}

	store := &memStore{due: []Due{{URL: "u", ReviewHash: "r1", ReviewedAt: now.Add(-time.Minute)}}, saved: map[int]Digested{}}
	d := NewDigester(zap.NewNop().Sugar(), store, chunks, NewExtractor(model), DigestConfig{MaxChunks: 12})

	if err := d.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}

	if len(store.versions) != 1 || store.versions[0] != "ur1i1[0 1 2]" {
		t.Errorf("versions %v", store.versions)
	}

	if len(store.saved) != 3 || len(store.saved[0].Facts) != 1 || store.saved[1].Error == "" || store.saved[2].Error != "" {
		t.Errorf("saved %+v", store.saved)
	}

	// Reviewed after its chunks were indexed: the new version is not in the
	// index yet, so nothing is done with it but holding it back.
	store.due[0].ReviewedAt, store.versions = now.Add(time.Minute), nil
	if err := d.Sweep(context.Background()); err != nil || store.versions != nil || store.skipped["u"] != "the index holds an older version" {
		t.Errorf("a version not indexed yet: %v, %v, %v", err, store.versions, store.skipped)
	}

	// A page with nothing in the index is held back too.
	store.due = []Due{{URL: "gone", ReviewHash: "r1", ReviewedAt: now}}
	if err := d.Sweep(context.Background()); err != nil || store.skipped["gone"] != "no chunks in the index" {
		t.Errorf("a page without chunks: %v, %v", err, store.skipped)
	}
}

func TestAModelThatIsDownIsAskedAgainLater(t *testing.T) {
	store := &memStore{due: []Due{{URL: "u", ReviewHash: "r1"}}, saved: map[int]Digested{}}
	chunks := pages{"u": {{URL: "u", Ordinal: 0, Text: "Henn measures state capacity.", ContentHash: "i1", IndexedAt: time.Now().UnixMilli()}}}
	d := NewDigester(zap.NewNop().Sugar(), store, chunks, NewExtractor(replies{err: errors.New("connection refused")}), DigestConfig{MaxChunks: 4})

	if err := d.Sweep(context.Background()); err == nil || len(store.saved) != 0 {
		t.Errorf("%v, saved %+v: a model that was down is not recorded as an answer", err, store.saved)
	}
}

// givesWay gives the model up to foreground work its next few calls, then
// replies.
type givesWay struct {
	yields int
	replies
}

func (g *givesWay) Stream(ctx context.Context, req llm.Request, onDelta func(string) error) (llm.Response, error) {
	if g.yields > 0 {
		g.yields--
		return llm.Response{}, llm.ErrYielded
	}

	return g.replies.Stream(ctx, req, onDelta)
}

// saves hands each chunk saved over, for a test to see from another goroutine.
type saves struct {
	*memStore
	chunks chan Digested
}

func (s saves) SaveChunk(_ context.Context, _, _ string, d Digested) error {
	s.chunks <- d
	return nil
}

func TestDigestingThatGaveWayRecordsNothingAndIsTakenUpAgainSoon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		chunks := pages{
			"u": {{URL: "u", Ordinal: 0, Text: "Henn measures state capacity.", ContentHash: "i1", IndexedAt: now.UnixMilli()}},
			"v": {{URL: "v", Ordinal: 5, Text: "Henn measures state capacity.", ContentHash: "i2", IndexedAt: now.UnixMilli()}},
		}
		model := &givesWay{yields: 1, replies: replies{byText: map[string]string{
			"Henn measures": `{"facts":[{"claim":"Henn measures state capacity.","about":"state capacity","sentences":[1]}]}`,
		}}}
		store := saves{&memStore{due: []Due{{URL: "u", ReviewHash: "r1", ReviewedAt: now.Add(-time.Minute)}}, saved: map[int]Digested{}}, make(chan Digested)}
		core, warnings := observer.New(zap.WarnLevel)
		d := NewDigester(zap.New(core).Sugar(), store, chunks, NewExtractor(model), DigestConfig{MaxChunks: 4, Every: time.Hour})

		ctx, cancel := context.WithCancel(t.Context())
		stopped := make(chan struct{})

		go func() {
			d.lead(ctx)
			close(stopped)
		}()

		saved := func() (Digested, bool) {
			synctest.Wait()

			select {
			case got := <-store.chunks:
				return got, true
			default:
				return Digested{}, false
			}
		}

		if got, ok := saved(); ok {
			t.Errorf("%+v: a chunk that gave way is recorded", got)
		}

		time.Sleep(yieldWait)

		if got, ok := saved(); !ok || len(got.Facts) != 1 || got.Error != "" {
			t.Errorf("%+v: the chunk was not taken up again a moment later", got)
		}

		model.yields = 1
		d.Want("v", []int{5})

		if got, ok := saved(); !ok || got.Ordinal != 5 || len(got.Facts) != 1 {
			t.Errorf("%+v: a wanted chunk that gave way was dropped", got)
		}

		cancel()
		<-stopped

		if warnings.Len() != 0 || len(store.skipped) != 0 {
			t.Errorf("%v, skipped %v: giving way was taken for a failure", warnings.All(), store.skipped)
		}
	})
}

// busy holds the model until it is closed, as an answer being written does.
type busy chan struct{}

func (b busy) Stream(context.Context, llm.Request, func(string) error) (llm.Response, error) {
	<-b
	return llm.Response{}, nil
}

func (busy) Model() string { return "small" }

func TestAChunkWaitsForAnAnswerWithoutRunningOutOfTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := llm.NewGate(0)
		answering := make(busy)

		go func() { _, _ = gate.Foreground(answering).Stream(t.Context(), llm.Request{}, nil) }()
		synctest.Wait()

		store := &memStore{due: []Due{{URL: "u", ReviewHash: "r1"}}, saved: map[int]Digested{}}
		chunks := pages{"u": {{URL: "u", Ordinal: 0, Text: "Henn measures state capacity.", ContentHash: "i1", IndexedAt: time.Now().UnixMilli()}}}
		model := replies{byText: map[string]string{
			"Henn measures": `{"facts":[{"claim":"Henn measures state capacity.","about":"state capacity","sentences":[1]}]}`,
		}}
		d := NewDigester(zap.NewNop().Sugar(), store, chunks, NewExtractor(gate.Background(model)), DigestConfig{MaxChunks: 4})

		swept := make(chan error)
		go func() { swept <- d.Sweep(t.Context()) }()

		time.Sleep(2 * extractTimeout)
		close(answering)

		if err := <-swept; err != nil || len(store.saved[0].Facts) != 1 || store.saved[0].Seconds != 0 {
			t.Errorf("%v, saved %+v: the wait for the answer counted against the extraction", err, store.saved)
		}
	})
}

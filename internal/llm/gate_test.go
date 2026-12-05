package llm

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// held is a model whose calls run until released or cancelled.
type held struct {
	release chan struct{}
}

func (h held) Stream(ctx context.Context, _ Request, _ func(string) error) (Response, error) {
	select {
	case <-h.release:
		return Response{Text: "done"}, nil
	case <-ctx.Done():
		return Response{Text: "half a reply"}, ctx.Err()
	}
}

func (held) Model() string { return "small" }

func TestABackgroundCallWaitsForAnAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		model := held{release: make(chan struct{})}
		g := NewGate(5 * time.Second)
		answer, digest := g.Foreground(model), g.Background(model)

		answered := make(chan error)
		go func() {
			_, err := answer.Stream(t.Context(), Request{}, nil)
			answered <- err
		}()
		synctest.Wait()

		if _, err := digest.Stream(t.Context(), Request{}, nil); !errors.Is(err, ErrYielded) {
			t.Errorf("%v: a background call started while an answer was in flight", err)
		}

		turn := make(chan error)
		go func() { turn <- WaitTurn(t.Context(), digest) }()
		synctest.Wait()

		select {
		case err := <-turn:
			t.Fatalf("%v: its turn came while an answer was in flight", err)
		default:
		}

		close(model.release)

		if err := <-answered; err != nil {
			t.Fatal(err)
		}

		done := time.Now()
		if err := <-turn; err != nil || time.Since(done) != 5*time.Second {
			t.Errorf("%v: its turn came %v after the answer, want the 5s quiet", err, time.Since(done))
		}

		if resp, err := digest.Stream(t.Context(), Request{}, nil); err != nil || resp.Text != "done" {
			t.Errorf("%q, %v: its turn came and it did not run", resp.Text, err)
		}
	})
}

func TestABackgroundCallInFlightGivesWayWhenAnAnswerStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		model := held{release: make(chan struct{})}
		g := NewGate(0)
		answer, digest := g.Foreground(model), g.Background(model)

		yielded := make(chan error)
		go func() {
			resp, err := digest.Stream(t.Context(), Request{}, nil)
			if resp.Text != "" {
				t.Errorf("%q: a yielded call handed out part of a reply", resp.Text)
			}
			yielded <- err
		}()
		synctest.Wait()

		answered := make(chan error)
		go func() {
			_, err := answer.Stream(t.Context(), Request{}, nil)
			answered <- err
		}()

		started := time.Now()
		if err := <-yielded; !errors.Is(err, ErrYielded) || errors.Is(err, context.Canceled) || time.Since(started) != 0 {
			t.Errorf("%v after %v: the background call did not give way at once", err, time.Since(started))
		}

		close(model.release)

		if err := <-answered; err != nil {
			t.Errorf("the answer failed: %v", err)
		}
	})
}

func TestNothingIsLeftBehindOnceCallsFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		model := held{release: make(chan struct{})}
		g := NewGate(time.Second)
		answer, digest := g.Foreground(model), g.Background(model)
		ctx := t.Context()

		go func() { _, _ = digest.Stream(ctx, Request{}, nil) }()
		synctest.Wait()

		for range 3 {
			go func() { _, _ = answer.Stream(ctx, Request{}, nil) }()
		}
		synctest.Wait()

		if _, err := digest.Stream(ctx, Request{}, nil); !errors.Is(err, ErrYielded) {
			t.Errorf("%v: started while answers were in flight", err)
		}

		gaveUp, cancel := context.WithCancel(ctx)
		go func() {
			if err := WaitTurn(gaveUp, digest); !errors.Is(err, context.Canceled) {
				t.Errorf("%v: waiting did not end with its context", err)
			}
		}()
		synctest.Wait()
		cancel()

		close(model.release)
		synctest.Wait()

		if err := WaitTurn(ctx, digest); err != nil {
			t.Fatal(err)
		}

		if _, err := digest.Stream(ctx, Request{}, nil); err != nil {
			t.Fatal(err)
		}

		g.mu.Lock()
		defer g.mu.Unlock()

		select {
		case <-g.idle:
		default:
			t.Error("the gate is still busy")
		}

		if g.foreground != 0 || len(g.running) != 0 {
			t.Errorf("%d foreground and %d background calls left behind", g.foreground, len(g.running))
		}
	})
}

type routed struct{ held }

func (routed) Model() string { return "server" }

func (routed) ModelFor(context.Context) string { return "own" }

func TestAGatedClientNamesItsModel(t *testing.T) {
	g := NewGate(0)
	ctx := context.Background()

	for _, c := range []Client{g.Foreground(held{}), g.Background(held{})} {
		if c.Model() != "small" || ModelOf(ctx, c) != "small" {
			t.Errorf("%T: %q, %q", c, c.Model(), ModelOf(ctx, c))
		}
	}

	for _, c := range []Client{g.Foreground(routed{}), g.Background(routed{})} {
		if c.Model() != "server" || ModelOf(ctx, c) != "own" {
			t.Errorf("%T: %q, %q: the model a request gets is the one the inner client names", c, c.Model(), ModelOf(ctx, c))
		}
	}

	if g.Foreground(nil) != nil || g.Background(nil) != nil {
		t.Error("no model came out as one")
	}
}

// heard records what an announcer was told. Busy blocks while hold is open.
type heard struct {
	mu   sync.Mutex
	news []string
	hold chan struct{}
}

func (h *heard) Busy() {
	if h.hold != nil {
		<-h.hold
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	h.news = append(h.news, "busy")
}

func (h *heard) Idle() {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.news = append(h.news, "idle")
}

func (h *heard) told() string {
	h.mu.Lock()
	defer h.mu.Unlock()

	return strings.Join(h.news, " ")
}

func TestTheGateAnnouncesOnlyWhenTheFirstHoldStartsAndTheLastEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &heard{}
		g := NewGate(time.Second).Announces(h)

		first := g.Hold()
		synctest.Wait()

		if got := h.told(); got != "busy" {
			t.Fatalf("told %q once a request was held", got)
		}

		second := g.Hold()
		first()
		synctest.Wait()

		if got := h.told(); got != "busy" {
			t.Fatalf("told %q while holds overlapped", got)
		}

		second()
		second()
		synctest.Wait()

		if got := h.told(); got != "busy idle" {
			t.Fatalf("told %q once the last hold ended", got)
		}

		again := g.Hold()
		synctest.Wait()
		again()
		synctest.Wait()

		if got := h.told(); got != "busy idle busy idle" {
			t.Errorf("told %q after another hold", got)
		}
	})
}

func TestForegroundCallsAloneAreNoNewsToTheAnnouncer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		long, short := held{release: make(chan struct{})}, held{release: make(chan struct{})}
		close(short.release)

		h := &heard{}
		g := NewGate(time.Second).Announces(h)

		// Long background jobs use the foreground client too; announcing
		// their calls would hold the crawler back while nobody waits.
		done := make(chan struct{})
		go func() {
			_, _ = g.Foreground(long).Stream(t.Context(), Request{}, nil)
			close(done)
		}()
		synctest.Wait()

		if _, err := g.Foreground(short).Stream(t.Context(), Request{}, nil); err != nil {
			t.Fatal(err)
		}

		close(long.release)
		<-done

		time.Sleep(time.Second)
		if _, err := g.Background(short).Stream(t.Context(), Request{}, nil); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()

		if got := h.told(); got != "" {
			t.Errorf("told %q with no request held", got)
		}

		// A call made while a request is held adds nothing to the news.
		release := g.Hold()
		synctest.Wait()

		if _, err := g.Foreground(short).Stream(t.Context(), Request{}, nil); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()

		if got := h.told(); got != "busy" {
			t.Errorf("told %q after a call within a hold", got)
		}

		release()
		synctest.Wait()

		if got := h.told(); got != "busy idle" {
			t.Errorf("told %q around one hold", got)
		}
	})
}

func TestASlowAnnouncerNeverHoldsUpAnAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		short := held{release: make(chan struct{})}
		close(short.release)

		h := &heard{hold: make(chan struct{})}
		g := NewGate(time.Second).Announces(h)

		first := g.Hold()
		// The announcer is stuck telling that the model is busy.
		synctest.Wait()

		quick := func() {
			t.Helper()

			started := time.Now()
			release := g.Hold()
			if _, err := g.Foreground(short).Stream(t.Context(), Request{}, nil); err != nil || time.Since(started) != 0 {
				t.Fatalf("%v after %v: an answer waited on the announcer", err, time.Since(started))
			}
			release()
		}

		quick()
		first()
		quick()

		// Told late, it hears where things stand now, not every spell it missed.
		close(h.hold)
		synctest.Wait()

		if got := h.told(); got != "busy idle" {
			t.Errorf("told %q", got)
		}
	})
}

func TestAHeldRequestKeepsBackgroundCallsWaitingUntilReleased(t *testing.T) {
	g := NewGate(0)
	release := g.Hold()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	if err := g.wait(ctx); err == nil {
		t.Fatal("a background call started while a request was held")
	}

	release()
	release()

	if err := g.wait(context.Background()); err != nil {
		t.Errorf("after release: %v", err)
	}

	if g.foreground != 0 {
		t.Errorf("foreground %d after releasing twice", g.foreground)
	}
}

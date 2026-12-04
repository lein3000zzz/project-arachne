package llm

import (
	"context"
	"errors"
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

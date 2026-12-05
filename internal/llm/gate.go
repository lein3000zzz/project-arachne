package llm

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Gate puts the calls someone waits on ahead of background calls to the same
// model. A small model on a CPU replies to one call at a time, so an answer
// queued behind background calls waits for all of them.
type Gate struct {
	quiet time.Duration

	mu         sync.Mutex
	foreground int
	// Holds in force: requests someone waits on. Only these are told to the
	// announcer; a foreground call alone may be a long background job's.
	held int
	// Closed while no foreground call is in flight.
	idle     chan struct{}
	lastDone time.Time
	running  map[uint64]context.CancelCauseFunc
	next     uint64

	announcer Announcer
	// The state last told to the announcer, and whether a goroutine is telling.
	told    bool
	telling bool
}

// Announcer hears when the first hold starts and when the last one ends, for
// processes the gate cannot reach that share the model.
type Announcer interface {
	Busy()
	Idle()
}

// NewGate takes how long the foreground must have been idle before a
// background call may start: an answer makes several calls with short gaps
// between them, and a call started in a gap holds the model when the next
// one comes.
func NewGate(quiet time.Duration) *Gate {
	idle := make(chan struct{})
	close(idle)

	return &Gate{quiet: quiet, idle: idle, running: map[uint64]context.CancelCauseFunc{}}
}

// Announces makes the gate tell a when the first hold starts and when the
// last one ends. a is told from a goroutine of its own, one call at a time, so
// a slow one holds up no answer; it hears where things stand once it is free,
// and a spell that came and went meanwhile goes untold.
func (g *Gate) Announces(a Announcer) *Gate {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.announcer = a

	return g
}

// Foreground wraps a client whose calls someone is waiting on. A nil client
// stays nil: callers take nil for no model.
func (g *Gate) Foreground(c Client) Client {
	if c == nil {
		return nil
	}

	return foreground{gated{c}, g}
}

// Background wraps a client whose calls give way to foreground ones. A call
// does not start while the foreground is busy, and one in flight is cancelled
// when a foreground call starts; both end in ErrYielded. Callers wait with
// WaitTurn first, outside any timeout of their own.
func (g *Gate) Background(c Client) Client {
	if c == nil {
		return nil
	}

	return background{gated{c}, g}
}

type turnTaker interface {
	WaitTurn(ctx context.Context) error
}

// WaitTurn returns once c may start a call, or with ctx's error. Only a
// background client ever has to wait.
func WaitTurn(ctx context.Context, c Client) error {
	if b, ok := c.(turnTaker); ok {
		return b.WaitTurn(ctx)
	}

	return nil
}

type gated struct {
	c Client
}

func (w gated) Model() string {
	return w.c.Model()
}

func (w gated) ModelFor(ctx context.Context) string {
	return ModelOf(ctx, w.c)
}

type foreground struct {
	gated
	g *Gate
}

func (f foreground) Stream(ctx context.Context, req Request, onDelta func(string) error) (Response, error) {
	f.g.enter(false)
	defer f.g.leave(false)

	return f.c.Stream(ctx, req, onDelta)
}

type background struct {
	gated
	g *Gate
}

func (b background) Stream(ctx context.Context, req Request, onDelta func(string) error) (Response, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	id, ok := b.g.start(cancel)
	if !ok {
		return Response{}, ErrYielded
	}
	defer b.g.done(id)

	resp, err := b.c.Stream(ctx, req, onDelta)

	// A cancelled call fails in whatever way the client sees it; the cause
	// says why. A reply that came in whole is kept all the same.
	if err != nil && errors.Is(context.Cause(ctx), ErrYielded) {
		return Response{}, ErrYielded
	}

	return resp, err
}

func (b background) WaitTurn(ctx context.Context) error {
	return b.g.wait(ctx)
}

// Hold keeps the foreground busy until release is called: a request someone
// waits on is busy from its first step - searching, reading - not only while
// the model writes, or a background call starts in between and holds the
// model when the answer needs it.
func (g *Gate) Hold() (release func()) {
	g.enter(true)

	var once sync.Once

	return func() { once.Do(func() { g.leave(true) }) }
}

func (g *Gate) enter(hold bool) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.foreground == 0 {
		g.idle = make(chan struct{})
	}

	g.foreground++

	if hold {
		g.held++
		if g.held == 1 {
			g.announce()
		}
	}

	for _, cancel := range g.running {
		cancel(ErrYielded)
	}
}

func (g *Gate) leave(hold bool) {
	g.mu.Lock()
	defer g.mu.Unlock()

	g.foreground--
	if g.foreground == 0 {
		g.lastDone = time.Now()
		close(g.idle)
	}

	if hold {
		g.held--
		if g.held == 0 {
			g.announce()
		}
	}
}

// announce runs with g.mu held.
func (g *Gate) announce() {
	if g.announcer == nil || g.telling {
		return
	}

	g.telling = true

	go g.tell()
}

func (g *Gate) tell() {
	for {
		g.mu.Lock()

		busy := g.held > 0
		if busy == g.told {
			g.telling = false
			g.mu.Unlock()

			return
		}

		g.told = busy
		g.mu.Unlock()

		if busy {
			g.announcer.Busy()
		} else {
			g.announcer.Idle()
		}
	}
}

func (g *Gate) start(cancel context.CancelCauseFunc) (uint64, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if g.foreground > 0 || time.Since(g.lastDone) < g.quiet {
		return 0, false
	}

	g.next++
	g.running[g.next] = cancel

	return g.next, true
}

func (g *Gate) done(id uint64) {
	g.mu.Lock()
	defer g.mu.Unlock()

	delete(g.running, id)
}

func (g *Gate) wait(ctx context.Context) error {
	for {
		g.mu.Lock()
		busy, idle, rest := g.foreground > 0, g.idle, g.quiet-time.Since(g.lastDone)
		g.mu.Unlock()

		switch {
		case busy:
			select {
			case <-idle:
			case <-ctx.Done():
				return ctx.Err()
			}
		case rest > 0:
			if err := sleep(ctx, rest); err != nil {
				return err
			}
		default:
			return nil
		}
	}
}

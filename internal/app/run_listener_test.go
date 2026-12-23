package app

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
	"web-crawler/internal/appconfig"
	"web-crawler/internal/domain/config"
	"web-crawler/internal/processor"
	"web-crawler/internal/processor/queue"
	"web-crawler/internal/runs"
	"web-crawler/internal/webcrawler/runstates"

	tracesdk "go.opentelemetry.io/otel/sdk/trace"
	"go.uber.org/zap"
)

type listenerProcessor struct {
	processor.Processor
	log  *shutdownLog
	err  error
	runs chan *config.Run
}

func (p *listenerProcessor) GetRunsChan() <-chan *config.Run { return p.runs }

func (p *listenerProcessor) SendTask(task *config.Task) error {
	p.log.record("send " + task.Run.ID)
	return p.err
}

type listenerRunState struct {
	runstates.RunStateManager
	log *shutdownLog
	err error
	// Runs as the slot is acquired: what another copy of the run got done.
	onAcquire func()
}

func (s *listenerRunState) AcquireRunSlot(context.Context, string, int, time.Duration) (bool, []string, error) {
	s.log.record("acquire")
	if s.onAcquire != nil {
		s.onAcquire()
	}

	return s.err == nil, nil, s.err
}

func (s *listenerRunState) ReleaseRunSlot(context.Context, string) error {
	s.log.record("release")
	return nil
}

type listenerRuns struct {
	log      *shutdownLog
	finished map[string]time.Time
	err      error
}

func (r *listenerRuns) Started(_ context.Context, run *config.Run, _ string) error {
	r.log.record("started " + run.ID)
	return nil
}

func (r *listenerRuns) Finished(_ context.Context, run *config.Run, note string) error {
	r.log.record("dropped " + run.ID)
	return nil
}

func (r *listenerRuns) Get(_ context.Context, id string) (runs.Run, error) {
	if r.err != nil {
		return runs.Run{}, r.err
	}

	at, ok := r.finished[id]
	if !ok {
		return runs.Run{}, runs.ErrNotFound
	}

	return runs.Run{ID: id, FinishedAt: &at}, nil
}

type listener struct {
	app   *CrawlerApp
	log   *shutdownLog
	queue *listenerProcessor
	state *listenerRunState
	runs  *listenerRuns
}

func newListener() *listener {
	log := &shutdownLog{}
	l := &listener{
		log:   log,
		queue: &listenerProcessor{log: log, runs: make(chan *config.Run, 8)},
		state: &listenerRunState{log: log},
		runs:  &listenerRuns{log: log, finished: map[string]time.Time{}},
	}
	l.app = NewCrawlerApp(zap.NewNop().Sugar(), nil, nil, l.queue, l.state, l.runs, tracesdk.NewTracerProvider(), appconfig.Default())

	return l
}

func (l *listener) handle(ctx context.Context, ids ...string) []string {
	for _, id := range ids {
		run := &config.Run{ID: id, StartURL: "https://example.com/", MaxDepth: 1, MaxLinks: 1}
		run.SetAck(func() { l.log.record("ack " + id) })
		run.SetNak(func(delay time.Duration) {
			if delay <= 0 {
				l.log.record("nak without a delay")
			}
			l.log.record("nak " + id)
		})
		l.queue.runs <- run
	}
	close(l.queue.runs)
	l.app.startRunListener(ctx)

	return l.log.events
}

func TestRunListener(t *testing.T) {
	down := errors.New("down")

	cases := map[string]struct {
		setup func(*listener)
		want  []string
	}{
		"a new run is crawled and acked": {
			func(*listener) {},
			[]string{"acquire", "send r", "started r", "ack r"},
		},
		"a finished run is acked without a slot or a crawl": {
			func(l *listener) { l.runs.finished["r"] = time.Now() },
			[]string{"ack r"},
		},
		"a run finished during the wait gives its slot back": {
			func(l *listener) { l.state.onAcquire = func() { l.runs.finished["r"] = time.Now() } },
			[]string{"acquire", "release", "ack r"},
		},
		"a run that cannot be looked up is postponed": {
			func(l *listener) { l.runs.err = down },
			[]string{"nak r"},
		},
		"a lookup failing after the wait leaves the slot alone": {
			func(l *listener) { l.state.onAcquire = func() { l.runs.err = down } },
			[]string{"acquire", "nak r"},
		},
		"a run without a slot is postponed": {
			func(l *listener) { l.state.err = down },
			[]string{"acquire", "nak r"},
		},
		"an unsent first task is postponed": {
			func(l *listener) { l.queue.err = down },
			[]string{"acquire", "send r", "release", "nak r"},
		},
		"a first task that can never be sent drops the run": {
			func(l *listener) { l.queue.err = processor.ErrInvalidURL },
			[]string{"acquire", "send r", "release", "dropped r", "ack r"},
		},
		"a closed queue leaves the run for the restart": {
			func(l *listener) { l.queue.err = queue.ErrQueueClosed },
			[]string{"acquire", "send r", "release"},
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			l := newListener()
			tc.setup(l)

			if got := l.handle(context.Background(), "r"); !slices.Equal(got, tc.want) {
				t.Errorf("events = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestRunListenerLeavesARunInterruptedByShutdown(t *testing.T) {
	l := newListener()
	ctx, cancel := context.WithCancel(context.Background())
	l.state.err = context.Canceled
	l.state.onAcquire = cancel

	if got := l.handle(ctx, "r", "behind"); !slices.Equal(got, []string{"acquire"}) {
		t.Errorf("events = %q: neither run may be settled", got)
	}
}

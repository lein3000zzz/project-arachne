// Package events tells the parts of a server that background work on a topic is
// done, so what is derived from its evidence can follow.
package events

import (
	"slices"
	"sync"
)

const (
	ResearchCompleted = "research.completed"
	FactsDigested     = "facts.digested"
)

// Event is one piece of finished work. It carries no result: subscribers read
// what is stored, so one that is lost or repeated does no harm.
type Event struct {
	Kind    string `json:"kind"`
	OwnerID string `json:"owner_id"`
	LabID   string `json:"lab_id"`
}

type Publisher interface {
	// Publish never waits for subscribers.
	Publish(e Event)
}

type Subscriber interface {
	// Subscribe calls fn, one call at a time, with the events published since
	// its last call, each once. After stop returns, fn is not called again.
	Subscribe(fn func([]Event)) (stop func())
}

type Bus interface {
	Publisher
	Subscriber
	// Close stops every subscription, waiting for the calls under way.
	Close()
}

// Memory hands events to the subscribers of its own process.
type Memory struct {
	mu     sync.Mutex
	subs   []*subscription
	closed bool
}

var _ Bus = (*Memory)(nil)

func NewMemory() *Memory { return &Memory{} }

func (m *Memory) Publish(e Event) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, s := range m.subs {
		s.add(e)
	}
}

func (m *Memory) Subscribe(fn func([]Event)) (stop func()) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.closed {
		return func() {}
	}

	s := &subscription{wake: make(chan struct{}, 1), quit: make(chan struct{}), done: make(chan struct{})}
	m.subs = append(m.subs, s)

	go s.run(fn)

	return func() {
		m.mu.Lock()
		m.subs = slices.DeleteFunc(m.subs, func(x *subscription) bool { return x == s })
		m.mu.Unlock()

		s.stop()
	}
}

func (m *Memory) Close() {
	m.mu.Lock()
	subs := m.subs
	m.subs, m.closed = nil, true
	m.mu.Unlock()

	for _, s := range subs {
		s.stop()
	}
}

// subscription holds what its subscriber has not seen yet. An event already
// waiting is not added again, so a slow subscriber costs one entry a topic.
type subscription struct {
	mu      sync.Mutex
	waiting []Event

	wake chan struct{}
	quit chan struct{}
	done chan struct{}
	once sync.Once
}

func (s *subscription) add(e Event) {
	s.mu.Lock()
	if !slices.Contains(s.waiting, e) {
		s.waiting = append(s.waiting, e)
	}
	s.mu.Unlock()

	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *subscription) run(fn func([]Event)) {
	defer close(s.done)

	for {
		select {
		case <-s.quit:
			return
		case <-s.wake:
		}

		s.mu.Lock()
		batch := s.waiting
		s.waiting = nil
		s.mu.Unlock()

		if len(batch) > 0 {
			fn(batch)
		}
	}
}

func (s *subscription) stop() {
	s.once.Do(func() { close(s.quit) })
	<-s.done
}

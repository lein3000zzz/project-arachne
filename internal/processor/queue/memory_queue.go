package queue

import (
	"context"
	"sync"
	"time"
)

const defaultMemoryQueueBuffer = 64

var _ Queue = (*MemoryQueue)(nil)

// MemoryQueue is an in-process buffered Queue for single-node deployments.
type MemoryQueue struct {
	ch       chan Message
	done     chan struct{}
	stopOnce sync.Once

	mu     sync.RWMutex
	closed bool
}

func NewMemoryQueue(buffer int) *MemoryQueue {
	if buffer <= 0 {
		buffer = defaultMemoryQueueBuffer
	}

	return &MemoryQueue{
		ch:   make(chan Message, buffer),
		done: make(chan struct{}),
	}
}

func (q *MemoryQueue) Produce(ctx context.Context, payload []byte) error {
	// Copy caller bytes so subsequent mutations cannot race with consumers.
	buf := append([]byte(nil), payload...)

	q.mu.RLock()
	defer q.mu.RUnlock()

	if q.closed {
		return ErrQueueClosed
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	select {
	case q.ch <- NewMessage(buf, noopAck).WithNak(func(delay time.Duration) { q.requeue(buf, delay) }):
		return nil
	case <-q.done:
		return ErrQueueClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

// requeue puts a message given back in line again; closing the queue drops it
// with everything else that was in memory.
func (q *MemoryQueue) requeue(payload []byte, delay time.Duration) {
	time.AfterFunc(delay, func() {
		_ = q.Produce(context.Background(), payload)
	})
}

func (q *MemoryQueue) GetConsumerChan() <-chan Message {
	return q.ch
}

func (q *MemoryQueue) StartQueueConsumer() {}

func (q *MemoryQueue) StartQueueProducer() {}

func (q *MemoryQueue) CloseQueue(_ context.Context) error {
	// Unblock any Produce waiting on a full channel before taking the write lock.
	q.stopOnce.Do(func() {
		close(q.done)
	})

	q.mu.Lock()
	defer q.mu.Unlock()

	if !q.closed {
		q.closed = true
		close(q.ch)
	}

	return nil
}

func noopAck() {}

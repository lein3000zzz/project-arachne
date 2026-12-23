package queue

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMemoryQueueProduceConsumeAndAck(t *testing.T) {
	q := NewMemoryQueue(8)
	q.StartQueueConsumer()
	q.StartQueueProducer()

	payload := []byte("first")
	if err := q.Produce(context.Background(), payload); err != nil {
		t.Fatalf("Produce first: %v", err)
	}
	// Mutating caller slice must not affect queued message.
	payload[0] = 'X'

	if err := q.Produce(context.Background(), []byte("second")); err != nil {
		t.Fatalf("Produce second: %v", err)
	}

	if err := q.CloseQueue(context.Background()); err != nil {
		t.Fatalf("CloseQueue: %v", err)
	}

	var received [][]byte
	for msg := range q.GetConsumerChan() {
		received = append(received, msg.Value)
		msg.Ack()
		msg.Ack()
	}

	if len(received) != 2 {
		t.Fatalf("received %d messages, want 2", len(received))
	}

	if !bytes.Equal(received[0], []byte("first")) || !bytes.Equal(received[1], []byte("second")) {
		t.Fatalf("received = %q, want [first second]", received)
	}
}

func TestMemoryQueueDefaultBuffer(t *testing.T) {
	q := NewMemoryQueue(0)
	defer q.CloseQueue(context.Background())

	for i := range defaultMemoryQueueBuffer {
		if err := q.Produce(context.Background(), []byte(fmt.Sprint(i))); err != nil {
			t.Fatalf("Produce %d: %v", i, err)
		}
	}
}

func TestMemoryQueueProduceRespectsContext(t *testing.T) {
	t.Run("already cancelled context", func(t *testing.T) {
		q := NewMemoryQueue(4)
		defer q.CloseQueue(context.Background())

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		if err := q.Produce(ctx, []byte("msg")); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})

	t.Run("full buffer times out", func(t *testing.T) {
		q := NewMemoryQueue(1)
		defer q.CloseQueue(context.Background())

		if err := q.Produce(context.Background(), []byte("fill")); err != nil {
			t.Fatalf("Produce fill: %v", err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()

		if err := q.Produce(ctx, []byte("blocked")); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want context.DeadlineExceeded", err)
		}
	})
}

func TestMemoryQueueCloseUnblocksProduceAndIsIdempotent(t *testing.T) {
	q := NewMemoryQueue(1)

	if err := q.Produce(context.Background(), []byte("fill")); err != nil {
		t.Fatalf("Produce fill: %v", err)
	}

	res := make(chan error, 1)
	go func() {
		res <- q.Produce(context.Background(), []byte("waiter"))
	}()

	time.Sleep(20 * time.Millisecond)

	if err := q.CloseQueue(context.Background()); err != nil {
		t.Fatalf("first CloseQueue: %v", err)
	}
	if err := q.CloseQueue(context.Background()); err != nil {
		t.Fatalf("second CloseQueue: %v", err)
	}

	select {
	case err := <-res:
		if !errors.Is(err, ErrQueueClosed) {
			t.Fatalf("blocked Produce err = %v, want ErrQueueClosed", err)
		}
	case <-time.After(time.Second):
		t.Fatal("blocked Produce did not unblock after CloseQueue")
	}

	if err := q.Produce(context.Background(), []byte("after-close")); !errors.Is(err, ErrQueueClosed) {
		t.Fatalf("post-close Produce err = %v, want ErrQueueClosed", err)
	}

	// Drain remaining message and confirm channel closes.
	count := 0
	for range q.GetConsumerChan() {
		count++
	}
	if count != 1 {
		t.Fatalf("drained %d messages, want 1", count)
	}
}

func TestMemoryQueueConcurrentProduceConsumeAndClose(t *testing.T) {
	q := NewMemoryQueue(16)

	var produced atomic.Int64
	var consumed atomic.Int64

	var consumers sync.WaitGroup
	for range 4 {
		consumers.Add(1)
		go func() {
			defer consumers.Done()
			for msg := range q.GetConsumerChan() {
				msg.Ack()
				consumed.Add(1)
			}
		}()
	}

	var producers sync.WaitGroup
	for p := range 8 {
		producers.Add(1)
		go func(id int) {
			defer producers.Done()
			for i := range 200 {
				err := q.Produce(context.Background(), []byte(fmt.Sprintf("%d-%d", id, i)))
				if err == nil {
					produced.Add(1)
				} else if !errors.Is(err, ErrQueueClosed) {
					t.Errorf("unexpected Produce error: %v", err)
					return
				}
			}
		}(p)
	}

	time.Sleep(5 * time.Millisecond)

	var closers sync.WaitGroup
	for range 3 {
		closers.Add(1)
		go func() {
			defer closers.Done()
			if err := q.CloseQueue(context.Background()); err != nil {
				t.Errorf("CloseQueue: %v", err)
			}
		}()
	}

	producers.Wait()
	closers.Wait()
	consumers.Wait()

	if produced.Load() != consumed.Load() {
		t.Fatalf("produced %d != consumed %d", produced.Load(), consumed.Load())
	}
}

func TestMemoryQueueDeliversANakkedMessageAgain(t *testing.T) {
	q := NewMemoryQueue(2)
	if err := q.Produce(context.Background(), []byte("later")); err != nil {
		t.Fatal(err)
	}

	const delay = 50 * time.Millisecond

	given := time.Now()
	(<-q.GetConsumerChan()).Nak(delay)

	select {
	case msg := <-q.GetConsumerChan():
		if string(msg.Value) != "later" || time.Since(given) < delay {
			t.Errorf("got %q after %s", msg.Value, time.Since(given))
		}
		msg.Nak(delay)
	case <-time.After(5 * time.Second):
		t.Fatal("a message given back was lost")
	}

	if err := q.CloseQueue(context.Background()); err != nil {
		t.Fatal(err)
	}

	time.Sleep(2 * delay)
	if msg, open := <-q.GetConsumerChan(); open {
		t.Errorf("%q delivered by a closed queue", msg.Value)
	}
}

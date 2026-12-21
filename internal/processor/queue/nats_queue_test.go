package queue

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"go.uber.org/zap"
)

func startEmbeddedNATS(t *testing.T, token string) string {
	t.Helper()

	opts := &server.Options{
		Host:          "127.0.0.1",
		Port:          -1,
		JetStream:     true,
		StoreDir:      t.TempDir(),
		Authorization: token,
		NoLog:         true,
		NoSigs:        true,
	}

	srv, err := server.NewServer(opts)
	if err != nil {
		t.Fatalf("new embedded NATS server: %v", err)
	}

	go srv.Start()
	if !srv.ReadyForConnections(10 * time.Second) {
		srv.Shutdown()
		t.Fatal("embedded NATS server did not become ready")
	}

	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})

	return srv.ClientURL()
}

func waitForStreamMsgs(t *testing.T, url, token, streamName string, want uint64, timeout time.Duration) {
	t.Helper()

	var opts []nats.Option
	if token != "" {
		opts = append(opts, nats.Token(token))
	}

	conn, err := nats.Connect(url, opts...)
	if err != nil {
		t.Fatalf("connect inspector: %v", err)
	}
	defer conn.Close()

	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("jetstream inspector: %v", err)
	}

	deadline := time.Now().Add(timeout)
	var last uint64
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		stream, err := js.Stream(ctx, streamName)
		if err == nil {
			info, err := stream.Info(ctx)
			if err == nil {
				last = info.State.Msgs
				if last == want {
					cancel()
					return
				}
			}
		}
		cancel()
		time.Sleep(25 * time.Millisecond)
	}

	t.Fatalf("stream %q message count = %d, want %d after %s", streamName, last, want, timeout)
}

func TestNATSQueueProduceConsumeAckRemovesFromWorkQueue(t *testing.T) {
	url := startEmbeddedNATS(t, "test-secret-token")

	q, err := NewNATSQueue(zap.NewNop().Sugar(), &NATSConfig{
		URL:            url,
		Token:          "test-secret-token",
		Stream:         "TEST_TASKS",
		Subject:        "test.tasks",
		Consumer:       "test-tasks-consumer",
		ChannelBuffer:  8,
		RequestTimeout: 5 * time.Second,
		AckWait:        5 * time.Second,
		MaxDeliver:     3,
	})
	if err != nil {
		t.Fatalf("NewNATSQueue: %v", err)
	}
	defer func() {
		_ = q.CloseQueue(context.Background())
	}()

	q.StartQueueProducer()
	go q.StartQueueConsumer()

	ctx := context.Background()
	if err := q.Produce(ctx, []byte("task-payload-1")); err != nil {
		t.Fatalf("Produce: %v", err)
	}

	select {
	case msg, ok := <-q.GetConsumerChan():
		if !ok {
			t.Fatal("consumer channel closed unexpectedly")
		}
		if string(msg.Value) != "task-payload-1" {
			t.Fatalf("got payload %q, want %q", string(msg.Value), "task-payload-1")
		}
		msg.Ack()
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for message")
	}

	waitForStreamMsgs(t, url, "test-secret-token", "TEST_TASKS", 0, 5*time.Second)
}

func TestNATSQueueRedeliversUnackedAfterAckWait(t *testing.T) {
	url := startEmbeddedNATS(t, "")

	q, err := NewNATSQueue(zap.NewNop().Sugar(), &NATSConfig{
		URL:            url,
		Stream:         "TEST_REDELIVER",
		Subject:        "test.redeliver",
		Consumer:       "test-redeliver-consumer",
		ChannelBuffer:  8,
		RequestTimeout: 5 * time.Second,
		AckWait:        250 * time.Millisecond,
		MaxDeliver:     3,
	})
	if err != nil {
		t.Fatalf("NewNATSQueue: %v", err)
	}
	defer func() {
		_ = q.CloseQueue(context.Background())
	}()

	go q.StartQueueConsumer()

	if err := q.Produce(context.Background(), []byte("retry-me")); err != nil {
		t.Fatalf("Produce: %v", err)
	}

	// First delivery: leave unacked.
	select {
	case msg := <-q.GetConsumerChan():
		if string(msg.Value) != "retry-me" {
			t.Fatalf("first delivery payload = %q, want retry-me", string(msg.Value))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for first delivery")
	}

	// Second delivery: arrives after AckWait and gets acked.
	select {
	case msg := <-q.GetConsumerChan():
		if string(msg.Value) != "retry-me" {
			t.Fatalf("second delivery payload = %q, want retry-me", string(msg.Value))
		}
		msg.Ack()
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for redelivery")
	}

	waitForStreamMsgs(t, url, "", "TEST_REDELIVER", 0, 5*time.Second)
}

func TestNATSQueueMaxDeliverBoundsRetries(t *testing.T) {
	url := startEmbeddedNATS(t, "")

	q, err := NewNATSQueue(zap.NewNop().Sugar(), &NATSConfig{
		URL:            url,
		Stream:         "TEST_MAX_DELIVER",
		Subject:        "test.maxdeliver",
		Consumer:       "test-maxdeliver-consumer",
		ChannelBuffer:  8,
		RequestTimeout: 5 * time.Second,
		AckWait:        200 * time.Millisecond,
		MaxDeliver:     2,
	})
	if err != nil {
		t.Fatalf("NewNATSQueue: %v", err)
	}
	defer func() {
		_ = q.CloseQueue(context.Background())
	}()

	go q.StartQueueConsumer()

	if err := q.Produce(context.Background(), []byte("poison")); err != nil {
		t.Fatalf("Produce: %v", err)
	}

	deliveries := 0
	for range 2 {
		select {
		case msg := <-q.GetConsumerChan():
			if string(msg.Value) != "poison" {
				t.Fatalf("delivery %d payload = %q, want poison", deliveries+1, string(msg.Value))
			}
			deliveries++
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for delivery %d", deliveries+1)
		}
	}

	select {
	case msg := <-q.GetConsumerChan():
		t.Fatalf("unexpected delivery beyond MaxDeliver=2: %q", string(msg.Value))
	case <-time.After(600 * time.Millisecond):
	}
}

func TestNATSQueueCloseCleanlyStopsConsumerWithoutLeaks(t *testing.T) {
	url := startEmbeddedNATS(t, "")

	// Let server goroutines settle before recording the baseline.
	time.Sleep(50 * time.Millisecond)
	baseline := runtime.NumGoroutine()

	q, err := NewNATSQueue(zap.NewNop().Sugar(), &NATSConfig{
		URL:            url,
		Stream:         "TEST_CLOSE",
		Subject:        "test.close",
		Consumer:       "test-close-consumer",
		ChannelBuffer:  4,
		RequestTimeout: 5 * time.Second,
		AckWait:        5 * time.Second,
		MaxDeliver:     3,
	})
	if err != nil {
		t.Fatalf("NewNATSQueue: %v", err)
	}

	consumerExited := make(chan struct{})
	go func() {
		q.StartQueueConsumer()
		close(consumerExited)
	}()

	if err := q.Produce(context.Background(), []byte("before-close")); err != nil {
		t.Fatalf("Produce: %v", err)
	}

	select {
	case msg := <-q.GetConsumerChan():
		msg.Ack()
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for message before close")
	}

	closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := q.CloseQueue(closeCtx); err != nil {
		t.Fatalf("CloseQueue: %v", err)
	}

	// Idempotent second close.
	if err := q.CloseQueue(closeCtx); err != nil {
		t.Fatalf("second CloseQueue: %v", err)
	}

	select {
	case <-consumerExited:
	case <-time.After(5 * time.Second):
		t.Fatal("StartQueueConsumer did not exit after CloseQueue")
	}

	select {
	case _, open := <-q.GetConsumerChan():
		if open {
			t.Fatal("GetConsumerChan should be closed after CloseQueue")
		}
	case <-time.After(time.Second):
		t.Fatal("timed out verifying closed consumer channel")
	}

	if err := q.Produce(context.Background(), []byte("after-close")); !errors.Is(err, ErrQueueClosed) {
		t.Fatalf("Produce after close = %v, want ErrQueueClosed", err)
	}

	// Open and close several additional queues on the same stream/consumer to
	// verify client-side goroutines do not leak across lifecycles (server-side
	// JetStream stream/consumer goroutines are created once on first open).
	time.Sleep(50 * time.Millisecond)
	afterFirst := runtime.NumGoroutine()

	for range 5 {
		q2, err := NewNATSQueue(zap.NewNop().Sugar(), &NATSConfig{
			URL:            url,
			Stream:         "TEST_CLOSE",
			Subject:        "test.close",
			Consumer:       "test-close-consumer",
			ChannelBuffer:  4,
			RequestTimeout: 5 * time.Second,
			AckWait:        5 * time.Second,
			MaxDeliver:     3,
		})
		if err != nil {
			t.Fatalf("NewNATSQueue loop: %v", err)
		}
		exited := make(chan struct{})
		go func() {
			q2.StartQueueConsumer()
			close(exited)
		}()
		if err := q2.CloseQueue(closeCtx); err != nil {
			t.Fatalf("CloseQueue loop: %v", err)
		}
		<-exited
		if _, open := <-q2.GetConsumerChan(); open {
			t.Fatal("GetConsumerChan should be closed")
		}
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= afterFirst+2 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("goroutine count after 5 open/close cycles = %d, baseline after stream creation = %d (pre-stream = %d)",
		runtime.NumGoroutine(), afterFirst, baseline)
}

func TestNATSPublisherPublishesToNATSQueue(t *testing.T) {
	url := startEmbeddedNATS(t, "")

	pub, err := NewNATSPublisher(zap.NewNop().Sugar(), &NATSConfig{
		URL:            url,
		Stream:         DefaultRunsStream,
		Subject:        DefaultRunsSubject,
		RequestTimeout: 5 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewNATSPublisher: %v", err)
	}
	defer func() {
		_ = pub.Close()
	}()

	q, err := NewNATSQueue(zap.NewNop().Sugar(), &NATSConfig{
		URL:            url,
		Stream:         DefaultRunsStream,
		Subject:        DefaultRunsSubject,
		Consumer:       DefaultRunsConsumer,
		ChannelBuffer:  8,
		RequestTimeout: 5 * time.Second,
		AckWait:        5 * time.Second,
		MaxDeliver:     3,
	})
	if err != nil {
		t.Fatalf("NewNATSQueue: %v", err)
	}
	defer func() {
		_ = q.CloseQueue(context.Background())
	}()

	go q.StartQueueConsumer()

	if err := pub.Publish(context.Background(), []byte(`{"id":"run-42"}`)); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	select {
	case msg := <-q.GetConsumerChan():
		if string(msg.Value) != `{"id":"run-42"}` {
			t.Fatalf("got payload %q, want %q", string(msg.Value), `{"id":"run-42"}`)
		}
		msg.Ack()
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for published run")
	}

	waitForStreamMsgs(t, url, "", DefaultRunsStream, 0, 5*time.Second)

	if err := pub.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := pub.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if err := pub.Publish(context.Background(), []byte("late")); !errors.Is(err, ErrQueueClosed) {
		t.Fatalf("Publish after close = %v, want ErrQueueClosed", err)
	}
}

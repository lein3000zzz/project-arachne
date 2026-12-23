package queue

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"slices"
	"strings"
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
		MaxInFlight:    8,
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

func TestNATSQueueRedeliversWhatAStoppedConsumerHeld(t *testing.T) {
	t.Parallel()

	url := startEmbeddedNATS(t, "")
	cfg := testConfig(url, "redeliver")

	first := startQueue(t, cfg)
	produce(t, first, "retry-me")

	// Taken, never settled: its consumer goes down with it.
	if got := receive(t, first); string(got.Value) != "retry-me" {
		t.Fatalf("first delivery payload = %q, want retry-me", got.Value)
	}
	if err := first.CloseQueue(context.Background()); err != nil {
		t.Fatalf("CloseQueue: %v", err)
	}

	again := receive(t, startQueue(t, cfg))
	if string(again.Value) != "retry-me" {
		t.Fatalf("second delivery payload = %q, want retry-me", again.Value)
	}
	again.Ack()

	waitForStreamMsgs(t, url, "", cfg.Stream, 0, 5*time.Second)
}

func TestNATSQueueMaxDeliverBoundsRetries(t *testing.T) {
	url := startEmbeddedNATS(t, "")

	q, err := NewNATSQueue(zap.NewNop().Sugar(), &NATSConfig{
		URL:            url,
		Stream:         "TEST_MAX_DELIVER",
		Subject:        "test.maxdeliver",
		Consumer:       "test-maxdeliver-consumer",
		MaxInFlight:    8,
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
			msg.Nak(0)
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
		MaxInFlight:    4,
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
			MaxInFlight:    4,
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
		MaxInFlight:    8,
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

const testAckWait = 500 * time.Millisecond

func testConfig(url, name string) NATSConfig {
	return NATSConfig{
		URL:            url,
		Stream:         "TEST_" + strings.ToUpper(name),
		Subject:        "test." + name,
		Consumer:       "test-" + name,
		RequestTimeout: 5 * time.Second,
		AckWait:        testAckWait,
	}
}

func startQueue(t *testing.T, cfg NATSConfig) *NATSQueue {
	t.Helper()

	q, err := NewNATSQueue(zap.NewNop().Sugar(), &cfg)
	if err != nil {
		t.Fatalf("NewNATSQueue: %v", err)
	}
	t.Cleanup(func() { _ = q.CloseQueue(context.Background()) })

	go q.StartQueueConsumer()

	return q
}

func produce(t *testing.T, q *NATSQueue, payloads ...string) {
	t.Helper()

	for _, p := range payloads {
		if err := q.Produce(context.Background(), []byte(p)); err != nil {
			t.Fatalf("Produce %q: %v", p, err)
		}
	}
}

func receive(t *testing.T, q *NATSQueue) Message {
	t.Helper()

	select {
	case msg, ok := <-q.GetConsumerChan():
		if !ok {
			t.Fatal("consumer channel closed unexpectedly")
		}
		return msg
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for a message")
		return Message{}
	}
}

func receiveNothing(t *testing.T, q *NATSQueue, wait time.Duration) {
	t.Helper()

	select {
	case msg, ok := <-q.GetConsumerChan():
		t.Fatalf("unexpected delivery %q (open=%v)", msg.Value, ok)
	case <-time.After(wait):
	}
}

func inspect(t *testing.T, url string) jetstream.JetStream {
	t.Helper()

	conn, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("connect inspector: %v", err)
	}
	t.Cleanup(conn.Close)

	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("jetstream inspector: %v", err)
	}

	return js
}

func consumerInfo(t *testing.T, js jetstream.JetStream, cfg NATSConfig) (*jetstream.ConsumerInfo, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	consumer, err := js.Consumer(ctx, cfg.Stream, cfg.Consumer)
	if err != nil {
		return nil, err
	}

	return consumer.Info(ctx)
}

func waitForConsumer(t *testing.T, js jetstream.JetStream, cfg NATSConfig, ready func(*jetstream.ConsumerInfo) bool) {
	t.Helper()

	var last *jetstream.ConsumerInfo
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		info, err := consumerInfo(t, js, cfg)
		if err == nil && ready(info) {
			return
		}
		last = info
	}

	t.Fatalf("consumer %q never got ready: %+v", cfg.Consumer, last)
}

func TestNATSQueueHoldsAMessageFarPastAckWait(t *testing.T) {
	t.Parallel()

	url := startEmbeddedNATS(t, "")
	cfg := testConfig(url, "heartbeat")
	cfg.MaxInFlight = 4
	q := startQueue(t, cfg)

	produce(t, q, "slow")
	msg := receive(t, q)

	receiveNothing(t, q, 5*testAckWait)

	info, err := consumerInfo(t, inspect(t, url), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if info.NumRedelivered != 0 || info.NumAckPending != 1 {
		t.Errorf("redelivered %d, ack pending %d: a held message must stay with its holder", info.NumRedelivered, info.NumAckPending)
	}

	msg.Ack()
	waitForStreamMsgs(t, url, "", cfg.Stream, 0, 5*time.Second)
}

// The backlog that used to multiply: runs handled one at a time, together taking
// far longer than AckWait, behind a consumer with room to buffer them all.
func TestNATSQueueHandlesABacklogOnceEach(t *testing.T) {
	t.Parallel()

	url := startEmbeddedNATS(t, "")
	cfg := testConfig(url, "backlog")
	q := startQueue(t, cfg)
	js := inspect(t, url)

	const backlog = 12
	want := make([]string, backlog)
	for i := range want {
		want[i] = fmt.Sprintf("run-%02d", i)
	}
	produce(t, q, want...)

	buffered := make(chan Message, 100)
	go func() {
		defer close(buffered)
		for msg := range q.GetConsumerChan() {
			buffered <- msg
		}
	}()

	var got []string
	for len(got) < backlog {
		select {
		case msg := <-buffered:
			got = append(got, string(msg.Value))

			info, err := consumerInfo(t, js, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if info.NumAckPending != 1 {
				t.Fatalf("%d messages pulled while one is handled, want 1", info.NumAckPending)
			}

			time.Sleep(testAckWait / 2)
			msg.Ack()
		case <-time.After(10 * time.Second):
			t.Fatalf("stuck after %v", got)
		}
	}

	if !slices.Equal(got, want) {
		t.Errorf("handled %v, want each run once and in order", got)
	}

	waitForStreamMsgs(t, url, "", cfg.Stream, 0, 5*time.Second)

	select {
	case msg := <-buffered:
		t.Errorf("%q was delivered again", msg.Value)
	case <-time.After(2 * testAckWait):
	}
}

func TestNATSQueueNakDelaysTheMessageAndLetsOthersPass(t *testing.T) {
	t.Parallel()

	url := startEmbeddedNATS(t, "")
	cfg := testConfig(url, "nak")
	q := startQueue(t, cfg)
	produce(t, q, "busy", "next")

	const delay = 700 * time.Millisecond

	msg := receive(t, q)
	if string(msg.Value) != "busy" {
		t.Fatalf("first = %q, want busy", msg.Value)
	}
	given := time.Now()
	msg.Nak(delay)
	// Settled once: neither may take a second slot or reach the next delivery.
	msg.Nak(0)
	msg.Ack()

	next := receive(t, q)
	if string(next.Value) != "next" {
		t.Fatalf("second = %q, want the message behind the postponed one", next.Value)
	}
	next.Ack()

	again := receive(t, q)
	if string(again.Value) != "busy" || time.Since(given) < delay {
		t.Errorf("got %q after %s, want busy after %s", again.Value, time.Since(given), delay)
	}
	again.Ack()

	waitForStreamMsgs(t, url, "", cfg.Stream, 0, 5*time.Second)
}

func TestNATSQueueRetriesPastTheOldDeliveryLimit(t *testing.T) {
	t.Parallel()

	url := startEmbeddedNATS(t, "")
	cfg := testConfig(url, "unlimited")
	ctx := context.Background()

	// A durable left by an earlier version, with its limit of 5.
	js := inspect(t, url)
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: cfg.Stream, Subjects: []string{cfg.Subject}, Retention: jetstream.WorkQueuePolicy}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateConsumer(ctx, cfg.Stream, jetstream.ConsumerConfig{
		Durable: cfg.Consumer, AckPolicy: jetstream.AckExplicitPolicy, AckWait: 5 * time.Minute, MaxDeliver: 5, FilterSubject: cfg.Subject,
	}); err != nil {
		t.Fatal(err)
	}

	q := startQueue(t, cfg)
	produce(t, q, "patient")

	for range 8 {
		receive(t, q).Nak(0)
	}
	receive(t, q).Ack()

	info, err := consumerInfo(t, js, cfg)
	if err != nil || info.Config.MaxDeliver != -1 || info.Config.AckWait != testAckWait {
		t.Errorf("consumer config = %+v, %v: the existing durable must be updated", info, err)
	}
}

func TestNATSQueueRecreatesADeletedConsumerOrStream(t *testing.T) {
	t.Parallel()

	for name, remove := range map[string]func(context.Context, jetstream.JetStream, NATSConfig) error{
		"consumer": func(ctx context.Context, js jetstream.JetStream, cfg NATSConfig) error {
			return js.DeleteConsumer(ctx, cfg.Stream, cfg.Consumer)
		},
		"stream": func(ctx context.Context, js jetstream.JetStream, cfg NATSConfig) error {
			return js.DeleteStream(ctx, cfg.Stream)
		},
	} {
		t.Run(name, func(t *testing.T) {
			url := startEmbeddedNATS(t, "")
			cfg := testConfig(url, "recreate")
			q := startQueue(t, cfg)

			produce(t, q, "before")
			receive(t, q).Ack()
			waitForStreamMsgs(t, url, "", cfg.Stream, 0, 5*time.Second)

			js := inspect(t, url)
			waitForConsumer(t, js, cfg, func(i *jetstream.ConsumerInfo) bool { return i.NumWaiting == 1 })
			if err := remove(context.Background(), js, cfg); err != nil {
				t.Fatal(err)
			}
			waitForConsumer(t, js, cfg, func(i *jetstream.ConsumerInfo) bool { return i.NumWaiting == 1 })

			produce(t, q, "after")
			if msg := receive(t, q); string(msg.Value) != "after" {
				t.Fatalf("got %q, want after", msg.Value)
			} else {
				msg.Ack()
			}
			waitForStreamMsgs(t, url, "", cfg.Stream, 0, 5*time.Second)
		})
	}
}

// A recreated consumer delivers everything unacked again, what is being worked
// on included.
func TestNATSQueueDoesNotRepeatWorkInHandAfterRecovery(t *testing.T) {
	t.Parallel()

	url := startEmbeddedNATS(t, "")
	cfg := testConfig(url, "inhand")
	cfg.MaxInFlight = 3
	q := startQueue(t, cfg)

	produce(t, q, "in-hand")
	inHand := receive(t, q)

	js := inspect(t, url)
	if err := js.DeleteConsumer(context.Background(), cfg.Stream, cfg.Consumer); err != nil {
		t.Fatal(err)
	}
	waitForConsumer(t, js, cfg, func(i *jetstream.ConsumerInfo) bool { return i.NumAckPending == 1 })

	receiveNothing(t, q, 3*testAckWait)

	// The ack must reach the consumer as it is now, not the deleted one.
	inHand.Ack()
	waitForStreamMsgs(t, url, "", cfg.Stream, 0, 5*time.Second)

	// No slot was lost to the duplicate.
	produce(t, q, "a", "b", "c")
	for range 3 {
		defer receive(t, q).Ack()
	}
}

func TestNATSQueueSurvivesARefusedReconnect(t *testing.T) {
	t.Parallel()

	opts := &server.Options{Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: t.TempDir(), Authorization: "right", NoLog: true, NoSigs: true}
	start := func() *server.Server {
		srv, err := server.NewServer(opts)
		if err != nil {
			t.Fatal(err)
		}
		go srv.Start()
		if !srv.ReadyForConnections(10 * time.Second) {
			t.Fatal("embedded NATS server did not become ready")
		}
		return srv
	}
	stop := func(srv *server.Server) {
		srv.Shutdown()
		srv.WaitForShutdown()
	}

	srv := start()
	opts.Port = srv.Addr().(*net.TCPAddr).Port

	cfg := testConfig(srv.ClientURL(), "auth")
	cfg.Token = "right"
	cfg.RequestTimeout = 20 * time.Second
	q := startQueue(t, cfg)
	produce(t, q, "before")
	receive(t, q).Ack()
	waitForStreamMsgs(t, cfg.URL, cfg.Token, cfg.Stream, 0, 5*time.Second)

	stop(srv)
	opts.Authorization = "wrong for a while"
	srv = start()
	// Two refusals, a reconnect wait apart, used to close the client for good.
	time.Sleep(5 * time.Second)
	if q.conn.IsClosed() {
		t.Fatal("the client gave up on the connection")
	}
	stop(srv)

	opts.Authorization = "right"
	srv = start()
	defer stop(srv)

	deadline := time.Now().Add(20 * time.Second)
	for !q.conn.IsConnected() {
		if time.Now().After(deadline) {
			t.Fatal("never reconnected")
		}
		time.Sleep(50 * time.Millisecond)
	}

	produce(t, q, "after")

	select {
	case msg := <-q.GetConsumerChan():
		if string(msg.Value) != "after" {
			t.Errorf("got %q, want after", msg.Value)
		}
		msg.Ack()
	case <-time.After(45 * time.Second):
		t.Fatal("nothing is consumed after the broker came back")
	}
}

// Message numbers start over with the stream, and an ack knows only the number.
func TestNATSQueueAckOfALostStreamSparesTheNewOne(t *testing.T) {
	t.Parallel()

	url := startEmbeddedNATS(t, "")
	cfg := testConfig(url, "newstream")
	cfg.MaxInFlight = 3
	q := startQueue(t, cfg)

	produce(t, q, "old-ack", "old-nak")
	oldAck, oldNak := receive(t, q), receive(t, q)

	js := inspect(t, url)
	if err := js.DeleteStream(context.Background(), cfg.Stream); err != nil {
		t.Fatal(err)
	}
	waitForConsumer(t, js, cfg, func(i *jetstream.ConsumerInfo) bool { return i.NumWaiting == 1 })

	produce(t, q, "new")
	fresh := receive(t, q)
	if string(fresh.Value) != "new" {
		t.Fatalf("got %q, want new", fresh.Value)
	}

	// Past a heartbeat, which must not go out for the old messages either.
	time.Sleep(testAckWait / 2)
	oldAck.Ack()
	oldNak.Nak(0)

	fresh.Nak(50 * time.Millisecond)
	if again := receive(t, q); string(again.Value) != "new" {
		t.Fatalf("got %q, want new again", again.Value)
	} else {
		again.Ack()
	}
	waitForStreamMsgs(t, url, "", cfg.Stream, 0, 5*time.Second)

	// The old messages gave their slots back.
	produce(t, q, "a", "b", "c")
	for range 3 {
		defer receive(t, q).Ack()
	}
}

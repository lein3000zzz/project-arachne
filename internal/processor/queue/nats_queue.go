package queue

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"go.uber.org/zap"
)

const (
	DefaultTasksStream   = "ARACHNE_TASKS"
	DefaultRunsStream    = "ARACHNE_RUNS"
	DefaultTasksSubject  = "arachne.tasks"
	DefaultRunsSubject   = "arachne.runs"
	DefaultTasksConsumer = "arachne-tasks"
	DefaultRunsConsumer  = "arachne-runs"

	defaultNATSMaxInFlight    = 1
	defaultNATSRequestTimeout = 30 * time.Second
	defaultNATSAckWait        = 5 * time.Minute
	defaultNATSMaxDeliver     = -1
	closeFlushTimeout         = 5 * time.Second

	// Heartbeats sent per AckWait, so losing one or two costs nothing.
	heartbeatsPerAckWait = 3

	minPullRetryWait = 250 * time.Millisecond
	maxPullRetryWait = 30 * time.Second
	restoreTimeout   = 5 * time.Second
)

var _ Queue = (*NATSQueue)(nil)

type NATSConfig struct {
	URL      string
	Token    string
	Stream   string
	Subject  string
	Consumer string
	// Messages held at once, from the pull until Ack or Nak, wherever they wait
	// in between. Match it to how many are worked on at a time.
	MaxInFlight    int
	RequestTimeout time.Duration
	AckWait        time.Duration
	// Unlimited unless positive: past the limit JetStream drops a message
	// without a word.
	MaxDeliver int
}

// heldKey names a stored message. The sequence alone would not do: it starts
// over when the stream is recreated.
type heldKey struct {
	seq    uint64
	stored int64
}

type heldMessage struct {
	// The latest delivery of the message: only that one can be acked. Nil once its
	// stream is gone.
	msg jetstream.Msg
}

type NATSQueue struct {
	logger       *zap.SugaredLogger
	cfg          NATSConfig
	conn         *nats.Conn
	js           jetstream.JetStream
	consumer     jetstream.Consumer
	streamMade   time.Time
	consumerChan chan Message

	slots  chan struct{}
	heldMu sync.Mutex
	held   map[heldKey]*heldMessage

	stop       context.Context
	cancelStop context.CancelFunc

	mu            sync.Mutex
	started       bool
	closed        atomic.Bool
	wg            sync.WaitGroup
	closeChanOnce sync.Once
}

func NewNATSQueue(logger *zap.SugaredLogger, config *NATSConfig) (*NATSQueue, error) {
	if logger == nil {
		logger = zap.NewNop().Sugar()
	}

	cfg, err := normalizeNATSConfig(config, true)
	if err != nil {
		return nil, err
	}

	conn, js, err := connectNATS(cfg)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), cfg.RequestTimeout)
	defer cancel()

	consumer, streamMade, err := ensureConsumer(ctx, js, cfg)
	if err != nil {
		conn.Close()
		return nil, err
	}

	stop, cancelStop := context.WithCancel(context.Background())

	return &NATSQueue{
		logger:       logger,
		cfg:          cfg,
		conn:         conn,
		js:           js,
		consumer:     consumer,
		streamMade:   streamMade,
		consumerChan: make(chan Message),
		slots:        make(chan struct{}, cfg.MaxInFlight),
		held:         make(map[heldKey]*heldMessage),
		stop:         stop,
		cancelStop:   cancelStop,
	}, nil
}

func (q *NATSQueue) Produce(ctx context.Context, payload []byte) error {
	if q.closed.Load() {
		return ErrQueueClosed
	}

	pubCtx, cancel := withFallbackTimeout(ctx, q.cfg.RequestTimeout)
	if cancel != nil {
		defer cancel()
	}

	if _, err := q.js.Publish(pubCtx, q.cfg.Subject, payload); err != nil {
		if q.closed.Load() {
			return ErrQueueClosed
		}
		return err
	}

	return nil
}

func (q *NATSQueue) GetConsumerChan() <-chan Message {
	return q.consumerChan
}

// StartQueueConsumer pulls until the queue is closed. Nothing short of that ends
// it: a consumer or stream that went away is created again, and any other
// failure is retried.
func (q *NATSQueue) StartQueueConsumer() {
	q.mu.Lock()
	if q.closed.Load() {
		q.mu.Unlock()
		q.closeConsumerChan()
		return
	}
	if q.started {
		q.mu.Unlock()
		return
	}
	q.started = true
	q.wg.Add(2)
	q.mu.Unlock()

	go func() {
		defer q.wg.Done()
		q.heartbeat()
	}()

	defer q.wg.Done()
	defer q.closeConsumerChan()

	retryWait := minPullRetryWait

	for {
		// Pulled only once there is room to hold it: a message buffered by the
		// client would run out its AckWait unseen.
		select {
		case q.slots <- struct{}{}:
		case <-q.stop.Done():
			return
		}

		msg, err := q.consumer.Next(jetstream.FetchContext(q.stop))
		if err == nil {
			retryWait = minPullRetryWait
			q.deliver(msg)

			continue
		}

		<-q.slots

		switch {
		case q.stop.Err() != nil:
			return
		case errors.Is(err, nats.ErrTimeout):
			retryWait = minPullRetryWait
			continue
		}

		q.logger.Warnw("NATS pull failed; restoring the consumer", "stream", q.cfg.Stream, "consumer", q.cfg.Consumer, "error", err)

		if err := q.restoreConsumer(); err != nil {
			q.logger.Errorw("Failed to restore the NATS consumer; nothing is consumed until it is back",
				"stream", q.cfg.Stream, "consumer", q.cfg.Consumer, "retryIn", retryWait, "error", err)
		}

		select {
		case <-time.After(retryWait):
		case <-q.stop.Done():
			return
		}

		retryWait = min(retryWait*2, maxPullRetryWait)
	}
}

func (q *NATSQueue) restoreConsumer() error {
	ctx, cancel := context.WithTimeout(q.stop, restoreTimeout)
	defer cancel()

	consumer, streamMade, err := ensureConsumer(ctx, q.js, q.cfg)
	if err != nil {
		return err
	}

	q.consumer = consumer

	if !streamMade.Equal(q.streamMade) {
		q.streamMade = streamMade
		q.abandonHeld()
	}

	return nil
}

// abandonHeld cuts held messages off from a stream created anew. An ack names a
// message by its number, and those start over: it would remove another message.
func (q *NATSQueue) abandonHeld() {
	q.heldMu.Lock()
	defer q.heldMu.Unlock()

	if len(q.held) > 0 {
		q.logger.Warnw("The NATS stream was created anew; what is in hand is finished without it",
			"stream", q.cfg.Stream, "messages", len(q.held))
	}

	for _, h := range q.held {
		h.msg = nil
	}
}

// deliver hands the message on, keeping its slot until it is acked or nakked.
func (q *NATSQueue) deliver(msg jetstream.Msg) {
	meta, err := msg.Metadata()
	if err != nil {
		q.logger.Errorw("Skipping a NATS message without metadata", "stream", q.cfg.Stream, "error", err)
		<-q.slots

		return
	}

	key := heldKey{seq: meta.Sequence.Stream, stored: meta.Timestamp.UnixNano()}

	q.heldMu.Lock()
	if h, ok := q.held[key]; ok {
		// Still being worked on here, and redelivered: heartbeats did not get
		// through, or the consumer was recreated. It is not work to do twice.
		h.msg = msg
		q.heldMu.Unlock()
		<-q.slots

		return
	}

	h := &heldMessage{msg: msg}
	q.held[key] = h
	q.heldMu.Unlock()

	settle := func(verb string, how func(jetstream.Msg) error) {
		q.heldMu.Lock()
		if q.held[key] != h {
			q.heldMu.Unlock()
			return
		}

		delete(q.held, key)

		var err error
		if h.msg != nil {
			err = how(h.msg)
		}

		q.heldMu.Unlock()
		<-q.slots

		if err != nil {
			q.logger.Warnw("Failed to settle a NATS message; it will be redelivered", "as", verb,
				"stream", q.cfg.Stream, "subject", q.cfg.Subject, "error", err)
		}
	}

	m := NewMessage(append([]byte(nil), msg.Data()...), func() {
		settle("ack", jetstream.Msg.Ack)
	}).WithNak(func(delay time.Duration) {
		settle("nak", func(msg jetstream.Msg) error { return msg.NakWithDelay(delay) })
	})

	select {
	case q.consumerChan <- m:
	case <-q.stop.Done():
		// Release the unhanded message immediately instead of waiting for AckWait.
		m.Nak(0)
	}
}

// heartbeat keeps every held message from being redelivered while it waits its
// turn or is worked on, however long that takes.
func (q *NATSQueue) heartbeat() {
	ticker := time.NewTicker(q.cfg.AckWait / heartbeatsPerAckWait)
	defer ticker.Stop()

	for {
		select {
		case <-q.stop.Done():
			return
		case <-ticker.C:
		}

		q.heldMu.Lock()
		for _, h := range q.held {
			if h.msg == nil {
				continue
			}

			if err := h.msg.InProgress(); err != nil {
				q.logger.Warnw("Failed to extend a NATS message", "stream", q.cfg.Stream, "error", err)
			}
		}
		q.heldMu.Unlock()
	}
}

func (q *NATSQueue) StartQueueProducer() {}

func (q *NATSQueue) CloseQueue(ctx context.Context) error {
	q.mu.Lock()
	alreadyClosed := q.closed.Swap(true)
	started := q.started
	q.mu.Unlock()

	if alreadyClosed {
		return nil
	}

	q.cancelStop()

	var waitErr error
	if started {
		finished := make(chan struct{})
		go func() {
			q.wg.Wait()
			close(finished)
		}()

		select {
		case <-finished:
		case <-ctx.Done():
			waitErr = ctx.Err()
		}
	} else {
		q.closeConsumerChan()
	}

	flushAndCloseConn(ctx, q.conn)
	return waitErr
}

func (q *NATSQueue) closeConsumerChan() {
	q.closeChanOnce.Do(func() {
		close(q.consumerChan)
	})
}

// NATSPublisher publishes messages to a JetStream WorkQueue stream without
// creating a consumer, allowing services like search to submit crawl runs.
type NATSPublisher struct {
	logger *zap.SugaredLogger
	cfg    NATSConfig
	conn   *nats.Conn
	js     jetstream.JetStream
	closed atomic.Bool
}

func NewNATSPublisher(logger *zap.SugaredLogger, config *NATSConfig) (*NATSPublisher, error) {
	if logger == nil {
		logger = zap.NewNop().Sugar()
	}

	cfg, err := normalizeNATSConfig(config, false)
	if err != nil {
		return nil, err
	}

	conn, js, err := connectNATS(cfg)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), cfg.RequestTimeout)
	defer cancel()

	if _, err := ensureStream(ctx, js, cfg); err != nil {
		conn.Close()
		return nil, err
	}

	return &NATSPublisher{
		logger: logger,
		cfg:    cfg,
		conn:   conn,
		js:     js,
	}, nil
}

func (p *NATSPublisher) Publish(ctx context.Context, payload []byte) error {
	if p.closed.Load() {
		return ErrQueueClosed
	}

	pubCtx, cancel := withFallbackTimeout(ctx, p.cfg.RequestTimeout)
	if cancel != nil {
		defer cancel()
	}

	if _, err := p.js.Publish(pubCtx, p.cfg.Subject, payload); err != nil {
		if p.closed.Load() {
			return ErrQueueClosed
		}
		return err
	}

	return nil
}

// Conn is the publisher's connection, for others to share while it is open.
func (p *NATSPublisher) Conn() *nats.Conn { return p.conn }

func (p *NATSPublisher) Close() error {
	if p.closed.Swap(true) {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), closeFlushTimeout)
	defer cancel()

	flushAndCloseConn(ctx, p.conn)
	return nil
}

func normalizeNATSConfig(cfg *NATSConfig, requireConsumer bool) (NATSConfig, error) {
	if cfg == nil {
		return NATSConfig{}, errors.New("NATS config is required")
	}

	out := *cfg
	out.URL = strings.TrimSpace(out.URL)
	out.Token = strings.TrimSpace(out.Token)
	out.Stream = strings.TrimSpace(out.Stream)
	out.Subject = strings.TrimSpace(out.Subject)
	out.Consumer = strings.TrimSpace(out.Consumer)

	if out.URL == "" {
		return NATSConfig{}, errors.New("NATS URL is required")
	}
	if out.Stream == "" {
		return NATSConfig{}, errors.New("NATS stream name is required")
	}
	if out.Subject == "" {
		return NATSConfig{}, errors.New("NATS subject is required")
	}
	if requireConsumer && out.Consumer == "" {
		return NATSConfig{}, errors.New("NATS consumer name is required")
	}

	if out.MaxInFlight <= 0 {
		out.MaxInFlight = defaultNATSMaxInFlight
	}
	if out.RequestTimeout <= 0 {
		out.RequestTimeout = defaultNATSRequestTimeout
	}
	if out.AckWait <= 0 {
		out.AckWait = defaultNATSAckWait
	}
	if out.MaxDeliver <= 0 {
		out.MaxDeliver = defaultNATSMaxDeliver
	}

	return out, nil
}

func connectNATS(cfg NATSConfig) (*nats.Conn, jetstream.JetStream, error) {
	// Without IgnoreAuthErrorAbort the client closes for good after two refused
	// reconnects, MaxReconnects or not.
	opts := []nats.Option{nats.MaxReconnects(-1), nats.IgnoreAuthErrorAbort()}
	if cfg.Token != "" {
		opts = append(opts, nats.Token(cfg.Token))
	}

	conn, err := nats.Connect(cfg.URL, opts...)
	if err != nil {
		return nil, nil, fmt.Errorf("connecting to NATS at %s: %w", cfg.URL, err)
	}

	js, err := jetstream.New(conn)
	if err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("initializing JetStream context: %w", err)
	}

	return conn, js, nil
}

func ensureStream(ctx context.Context, js jetstream.JetStream, cfg NATSConfig) (jetstream.Stream, error) {
	stream, err := js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:      cfg.Stream,
		Subjects:  []string{cfg.Subject},
		Retention: jetstream.WorkQueuePolicy,
		Storage:   jetstream.FileStorage,
	})
	if err != nil {
		return nil, fmt.Errorf("creating NATS stream %q: %w", cfg.Stream, err)
	}

	return stream, nil
}

func ensureConsumer(ctx context.Context, js jetstream.JetStream, cfg NATSConfig) (consumer jetstream.Consumer, streamMade time.Time, err error) {
	stream, err := ensureStream(ctx, js, cfg)
	if err != nil {
		return nil, time.Time{}, err
	}

	consumer, err = stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
		Durable:       cfg.Consumer,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       cfg.AckWait,
		MaxDeliver:    cfg.MaxDeliver,
		FilterSubject: cfg.Subject,
	})
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("creating NATS consumer %q on stream %q: %w", cfg.Consumer, cfg.Stream, err)
	}

	return consumer, stream.CachedInfo().Created, nil
}

func withFallbackTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, nil
	}
	return context.WithTimeout(ctx, timeout)
}

func flushAndCloseConn(ctx context.Context, conn *nats.Conn) {
	if conn == nil || conn.IsClosed() {
		return
	}

	if conn.IsConnected() && ctx.Err() == nil {
		flushCtx, cancel := withFallbackTimeout(ctx, closeFlushTimeout)
		if cancel != nil {
			defer cancel()
		}
		_ = conn.FlushWithContext(flushCtx)
	}

	conn.Close()
}

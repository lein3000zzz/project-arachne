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

	defaultNATSChannelBuffer  = 100
	defaultNATSRequestTimeout = 30 * time.Second
	defaultNATSAckWait        = 5 * time.Minute
	defaultNATSMaxDeliver     = 5
	closeFlushTimeout         = 5 * time.Second
)

var _ Queue = (*NATSQueue)(nil)

type NATSConfig struct {
	URL            string
	Token          string
	Stream         string
	Subject        string
	Consumer       string
	ChannelBuffer  int
	RequestTimeout time.Duration
	AckWait        time.Duration
	MaxDeliver     int
}

type NATSQueue struct {
	logger       *zap.SugaredLogger
	cfg          NATSConfig
	conn         *nats.Conn
	js           jetstream.JetStream
	consumer     jetstream.Consumer
	consumerChan chan Message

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

	conn, js, stream, err := connectNATS(cfg)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), cfg.RequestTimeout)
	defer cancel()

	consumer, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
		Durable:       cfg.Consumer,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       cfg.AckWait,
		MaxDeliver:    cfg.MaxDeliver,
		FilterSubject: cfg.Subject,
	})
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("creating NATS consumer %q on stream %q: %w", cfg.Consumer, cfg.Stream, err)
	}

	stop, cancelStop := context.WithCancel(context.Background())

	return &NATSQueue{
		logger:       logger,
		cfg:          cfg,
		conn:         conn,
		js:           js,
		consumer:     consumer,
		consumerChan: make(chan Message, cfg.ChannelBuffer),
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
	q.wg.Add(1)
	q.mu.Unlock()

	defer q.wg.Done()
	defer q.closeConsumerChan()

	cc, err := q.consumer.Consume(
		func(msg jetstream.Msg) {
			data := append([]byte(nil), msg.Data()...)
			m := NewMessage(data, func() {
				if err := msg.Ack(); err != nil {
					q.logger.Warnw("Failed to ack NATS message", "stream", q.cfg.Stream, "subject", q.cfg.Subject, "error", err)
				}
			})

			select {
			case q.consumerChan <- m:
			case <-q.stop.Done():
				// Release the unhanded message immediately instead of waiting for AckWait.
				_ = msg.Nak()
			}
		},
		jetstream.PullMaxMessages(q.cfg.ChannelBuffer),
		jetstream.ConsumeErrHandler(func(_ jetstream.ConsumeContext, err error) {
			if q.stop.Err() == nil && !errors.Is(err, nats.ErrConnectionClosed) {
				q.logger.Warnw("NATS consumer error", "stream", q.cfg.Stream, "consumer", q.cfg.Consumer, "error", err)
			}
		}),
	)
	if err != nil {
		q.logger.Errorw("Failed to start NATS consumer", "stream", q.cfg.Stream, "consumer", q.cfg.Consumer, "error", err)
		return
	}

	select {
	case <-q.stop.Done():
		cc.Stop()
		<-cc.Closed()
	case <-cc.Closed():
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

	conn, js, _, err := connectNATS(cfg)
	if err != nil {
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

	if out.ChannelBuffer <= 0 {
		out.ChannelBuffer = defaultNATSChannelBuffer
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

func connectNATS(cfg NATSConfig) (*nats.Conn, jetstream.JetStream, jetstream.Stream, error) {
	opts := []nats.Option{nats.MaxReconnects(-1)}
	if cfg.Token != "" {
		opts = append(opts, nats.Token(cfg.Token))
	}

	conn, err := nats.Connect(cfg.URL, opts...)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("connecting to NATS at %s: %w", cfg.URL, err)
	}

	js, err := jetstream.New(conn)
	if err != nil {
		conn.Close()
		return nil, nil, nil, fmt.Errorf("initializing JetStream context: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), cfg.RequestTimeout)
	defer cancel()

	stream, err := js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:      cfg.Stream,
		Subjects:  []string{cfg.Subject},
		Retention: jetstream.WorkQueuePolicy,
		Storage:   jetstream.FileStorage,
	})
	if err != nil {
		conn.Close()
		return nil, nil, nil, fmt.Errorf("creating NATS stream %q: %w", cfg.Stream, err)
	}

	return conn, js, stream, nil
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

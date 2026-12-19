package app

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"web-crawler/internal/appconfig"
	"web-crawler/internal/domain/config"
	"web-crawler/internal/processor"
	"web-crawler/internal/processor/queue"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.uber.org/zap"
)

func TestQueueRunsProducerForwardsRecords(t *testing.T) {
	q := queue.NewMemoryQueue(4)
	p := NewQueueRunsProducer(q)

	rec1 := &kgo.Record{Value: []byte(`{"id":"r1"}`)}
	rec2 := &kgo.Record{Value: []byte(`{"id":"r2"}`)}

	res := p.ProduceSync(context.Background(), rec1, rec2)
	if err := res.FirstErr(); err != nil {
		t.Fatalf("FirstErr: %v", err)
	}
	if len(res) != 2 || res[0].Record != rec1 || res[1].Record != rec2 {
		t.Fatalf("unexpected produce results: %+v", res)
	}

	_ = q.CloseQueue(context.Background())

	var got []string
	for msg := range q.GetConsumerChan() {
		got = append(got, string(msg.Value))
		msg.Ack()
	}

	if len(got) != 2 || got[0] != `{"id":"r1"}` || got[1] != `{"id":"r2"}` {
		t.Fatalf("consumed = %v, want two JSON payloads", got)
	}

	err := p.ProduceSync(context.Background(), &kgo.Record{Value: []byte("late")}).FirstErr()
	if !errors.Is(err, queue.ErrQueueClosed) {
		t.Fatalf("post-close err = %v, want ErrQueueClosed", err)
	}
}

func TestLiteQueueBuffersRespectMinimums(t *testing.T) {
	cfg := appconfig.Default()

	if got := LiteRunQueueBuffer(cfg); got < minLiteRunQueueBuffer {
		t.Errorf("LiteRunQueueBuffer = %d, want >= %d", got, minLiteRunQueueBuffer)
	}

	if got := LiteTaskQueueBuffer(cfg); got < minLiteTaskQueueBuffer {
		t.Errorf("LiteTaskQueueBuffer = %d, want >= %d", got, minLiteTaskQueueBuffer)
	}

	cfg.CrawlAPI.MaxLinks = 8192
	if got := LiteTaskQueueBuffer(cfg); got != 8192 {
		t.Errorf("LiteTaskQueueBuffer with high MaxLinks = %d, want 8192", got)
	}
}

func TestLiteRunsQueueProcessorRoundTrip(t *testing.T) {
	runsQueue := queue.NewMemoryQueue(8)
	tasksQueue := queue.NewMemoryQueue(8)
	proc := processor.NewTaskProcessorKafka(zap.NewNop().Sugar(), tasksQueue, runsQueue, nil)

	done := make(chan struct{})
	go func() {
		proc.StartRunConsumer()
		close(done)
	}()

	payload, err := json.Marshal(&config.Run{
		ID:       "run-1",
		StartURL: "https://example.com/",
		MaxDepth: 1,
		MaxLinks: 5,
	})
	if err != nil {
		t.Fatalf("marshal run: %v", err)
	}

	producer := NewQueueRunsProducer(runsQueue)
	if err := producer.ProduceSync(context.Background(), &kgo.Record{Value: payload}).FirstErr(); err != nil {
		t.Fatalf("ProduceSync: %v", err)
	}

	got, ok := <-proc.GetRunsChan()
	if !ok || got.ID != "run-1" || got.StartURL != "https://example.com/" {
		t.Fatalf("got run = (%+v, %v), want run-1", got, ok)
	}
	got.Ack()

	if err := proc.StopProcessor(context.Background()); err != nil {
		t.Fatalf("StopProcessor: %v", err)
	}

	<-done
	if _, open := <-proc.GetRunsChan(); open {
		t.Fatal("runs channel should be closed after StopProcessor")
	}
}

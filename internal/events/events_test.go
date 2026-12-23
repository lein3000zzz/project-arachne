package events

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"
)

type log struct {
	mu  sync.Mutex
	got []Event
}

func (l *log) add(batch []Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.got = append(l.got, batch...)
}

func (l *log) wait(t *testing.T, want ...Event) {
	t.Helper()

	var got []Event
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		l.mu.Lock()
		got = slices.Clone(l.got)
		l.mu.Unlock()

		if len(got) >= len(want) {
			break
		}
	}

	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func event(kind, lab string) Event { return Event{Kind: kind, OwnerID: "o", LabID: lab} }

func TestEverySubscriberGetsEachEventOnce(t *testing.T) {
	bus := NewMemory()
	defer bus.Close()

	var a, b log
	bus.Subscribe(a.add)
	stop := bus.Subscribe(b.add)

	one, two := event(ResearchCompleted, "1"), event(FactsDigested, "1")
	bus.Publish(one)
	a.wait(t, one)
	b.wait(t, one)

	stop()
	bus.Publish(two)
	a.wait(t, one, two)
	b.wait(t, one)
}

func TestASlowSubscriberHoldsUpNoOneAndSeesARepeatOnce(t *testing.T) {
	bus := NewMemory()

	var (
		slow    log
		entered = make(chan struct{}, 8)
		release = make(chan struct{})
	)
	bus.Subscribe(func(batch []Event) {
		entered <- struct{}{}
		<-release
		slow.add(batch)
	})

	first := event(ResearchCompleted, "1")
	bus.Publish(first)
	<-entered

	for range 1000 {
		bus.Publish(event(FactsDigested, "1"))
		bus.Publish(event(FactsDigested, "2"))
	}

	close(release)
	slow.wait(t, first, event(FactsDigested, "1"), event(FactsDigested, "2"))

	bus.Close()
	bus.Publish(first)
	bus.Subscribe(slow.add)
	slow.wait(t, first, event(FactsDigested, "1"), event(FactsDigested, "2"))
}

func natsServer(t *testing.T) *server.Server {
	t.Helper()

	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}

	go srv.Start()
	t.Cleanup(srv.Shutdown)

	if !srv.ReadyForConnections(10 * time.Second) {
		t.Fatal("the NATS server did not start")
	}

	return srv
}

func connect(t *testing.T, srv *server.Server) *nats.Conn {
	t.Helper()

	conn, err := nats.Connect(srv.ClientURL(), nats.MaxReconnects(-1))
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(conn.Close)

	return conn
}

func TestOneServerOfAGroupGetsAnEventOverNATS(t *testing.T) {
	srv := natsServer(t)
	here, there := connect(t, srv), connect(t, srv)
	a, b := New(zap.NewNop().Sugar(), here), New(zap.NewNop().Sugar(), there)

	defer a.Close()
	defer b.Close()

	// The subscriptions are known to the server before anything is published.
	if err := there.Flush(); err != nil {
		t.Fatal(err)
	}

	var got log
	a.Subscribe(got.add)
	b.Subscribe(got.add)

	if err := here.Publish(subjectPrefix+"junk", []byte("not an event")); err != nil {
		t.Fatal(err)
	}

	want := event(ResearchCompleted, "1")
	a.Publish(want)
	got.wait(t, want)

	time.Sleep(50 * time.Millisecond)
	got.wait(t, want)
}

func TestWithoutNATSEventsStayInTheProcess(t *testing.T) {
	if _, ok := New(zap.NewNop().Sugar(), nil).(*Memory); !ok {
		t.Error("no connection, and not the in-memory bus")
	}

	srv := natsServer(t)
	conn := connect(t, srv)
	bus := New(zap.NewNop().Sugar(), conn)

	defer bus.Close()

	var got log
	bus.Subscribe(got.add)
	srv.Shutdown()

	for deadline := time.Now().Add(5 * time.Second); conn.IsConnected() && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}

	want := event(FactsDigested, "1")
	bus.Publish(want)
	got.wait(t, want)
}

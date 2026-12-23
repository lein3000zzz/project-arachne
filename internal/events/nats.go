package events

import (
	"encoding/json"

	"github.com/nats-io/nats.go"
	"go.uber.org/zap"
)

const (
	subjectPrefix = "arachne.events."
	// Servers sharing the group share the work: an event reaches one of them.
	queueGroup = "arachne-events"
)

// NATS carries events between processes over plain pub/sub, and hands them out
// in this one while the connection is down.
type NATS struct {
	*Memory
	logger *zap.SugaredLogger
	conn   *nats.Conn
	sub    *nats.Subscription
}

var _ Bus = (*NATS)(nil)

// New is a bus over conn, which stays the caller's to close, or an in-memory
// one when there is no connection to use.
func New(logger *zap.SugaredLogger, conn *nats.Conn) Bus {
	if conn == nil {
		return NewMemory()
	}

	b := &NATS{Memory: NewMemory(), logger: logger, conn: conn}

	sub, err := conn.QueueSubscribe(subjectPrefix+">", queueGroup, b.receive)
	if err != nil {
		logger.Warnw("Completion events stay in this process: cannot subscribe to NATS", "error", err)
		return b.Memory
	}

	b.sub = sub

	return b
}

func (b *NATS) Publish(e Event) {
	// While reconnecting the client would buffer the event, and lose it with the
	// process.
	if b.conn.IsConnected() {
		data, err := json.Marshal(e)
		if err == nil {
			err = b.conn.Publish(subjectPrefix+e.Kind, data)
		}

		if err == nil {
			return
		}

		b.logger.Warnw("Failed to publish a completion event to NATS; handing it out in this process", "kind", e.Kind, "error", err)
	}

	b.Memory.Publish(e)
}

func (b *NATS) receive(msg *nats.Msg) {
	var e Event
	if err := json.Unmarshal(msg.Data, &e); err != nil {
		b.logger.Warnw("Skipping an unreadable completion event", "subject", msg.Subject, "error", err)
		return
	}

	b.Memory.Publish(e)
}

func (b *NATS) Close() {
	_ = b.sub.Unsubscribe()
	b.Memory.Close()
}

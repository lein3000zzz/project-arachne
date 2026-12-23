package queue

import (
	"context"
	"time"
)

type Queue interface {
	Produce(ctx context.Context, payload []byte) error
	// GetConsumerChan is closed by the consumer loop when it stops.
	GetConsumerChan() <-chan Message
	StartQueueConsumer()
	StartQueueProducer()
	CloseQueue(context.Context) error
}

type Message struct {
	Value []byte
	ack   func()
	nak   func(delay time.Duration)
}

func NewMessage(value []byte, ack func()) Message {
	return Message{Value: value, ack: ack}
}

func (m Message) WithNak(nak func(delay time.Duration)) Message {
	m.nak = nak
	return m
}

// Ack marks the message processed; until then it is kept from other consumers,
// and a restart redelivers it.
func (m Message) Ack() {
	if m.ack != nil {
		m.ack()
	}
}

// Nak gives the message back, to be delivered again once delay has passed.
// Every message ends in Ack or Nak: one left alone is held for good.
func (m Message) Nak(delay time.Duration) {
	if m.nak != nil {
		m.nak(delay)
	}
}

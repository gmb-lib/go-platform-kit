package natsbroker

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/go-quicktest/qt"
	"github.com/nats-io/nats.go/jetstream"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/gmb-lib/go-platform-kit/broker"
)

const validPayload = `{"event_id":"e1","occurred_at":"2026-01-02T03:04:05Z",` +
	`"event_type":"signing.applied","category":["signing"],"outcome":"success"}`

// fakeMsg records how a delivery was answered. The embedded nil interface makes
// any method the consumer is not expected to call panic.
type fakeMsg struct {
	jetstream.Msg

	data     string
	delivery uint64
	metaErr  error

	acks, naks, terms int
	delays            []time.Duration
}

func (m *fakeMsg) Data() []byte    { return []byte(m.data) }
func (m *fakeMsg) Subject() string { return "audit.signing" }

func (m *fakeMsg) Metadata() (*jetstream.MsgMetadata, error) {
	if m.metaErr != nil {
		return nil, m.metaErr
	}

	return &jetstream.MsgMetadata{
		NumDelivered: m.delivery,
		Sequence:     jetstream.SequencePair{Stream: 42},
	}, nil
}

func (m *fakeMsg) Ack() error  { m.acks++; return nil }
func (m *fakeMsg) Nak() error  { m.naks++; return nil }
func (m *fakeMsg) Term() error { m.terms++; return nil }

func (m *fakeMsg) NakWithDelay(d time.Duration) error {
	m.delays = append(m.delays, d)

	return nil
}

func failingConsumer(log *zap.Logger) *Consumer {
	return &Consumer{
		handler: func(context.Context, *broker.Envelope) error { return errors.New("sink unavailable") },
		log:     log,
	}
}

func TestHandle_SuccessAcks(t *testing.T) {
	c := &Consumer{
		handler: func(context.Context, *broker.Envelope) error { return nil },
		log:     zap.NewNop(),
	}
	msg := &fakeMsg{data: validPayload, delivery: 1}

	c.handle(context.Background(), msg)

	qt.Check(t, qt.Equals(msg.acks, 1))
	qt.Check(t, qt.Equals(msg.naks+msg.terms+len(msg.delays), 0))
}

func TestHandle_FailureWaitsLongerEachDelivery(t *testing.T) {
	tests := []struct {
		delivery uint64
		want     time.Duration
	}{
		{1, time.Second},
		{2, 2 * time.Second},
		{3, 4 * time.Second},
		{10, 5 * time.Minute},
		{100, 5 * time.Minute},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("delivery %d", tt.delivery), func(t *testing.T) {
			msg := &fakeMsg{data: validPayload, delivery: tt.delivery}

			failingConsumer(zap.NewNop()).handle(context.Background(), msg)

			qt.Check(t, qt.DeepEquals(msg.delays, []time.Duration{tt.want}))
			// A plain Nak redelivers at once, and an ack or term would lose the event.
			qt.Check(t, qt.Equals(msg.naks, 0))
			qt.Check(t, qt.Equals(msg.acks, 0))
			qt.Check(t, qt.Equals(msg.terms, 0))
		})
	}
}

func TestHandle_NoMetadataStillDelays(t *testing.T) {
	msg := &fakeMsg{data: validPayload, metaErr: errors.New("no metadata")}

	failingConsumer(zap.NewNop()).handle(context.Background(), msg)

	qt.Check(t, qt.DeepEquals(msg.delays, []time.Duration{time.Second}))
	qt.Check(t, qt.Equals(msg.naks, 0))
}

func TestRetryDelay_Configured(t *testing.T) {
	c := &Consumer{firstDelay: 3 * time.Second, maxDelay: 10 * time.Second}

	qt.Check(t, qt.Equals(c.retryDelay(1), 3*time.Second))
	qt.Check(t, qt.Equals(c.retryDelay(2), 6*time.Second))
	qt.Check(t, qt.Equals(c.retryDelay(3), 10*time.Second))

	c = &Consumer{firstDelay: time.Minute, maxDelay: time.Second}
	qt.Check(t, qt.Equals(c.retryDelay(1), time.Second))
}

func TestHandle_UnreadableMessageIsTerminatedAndLoggedOnce(t *testing.T) {
	tests := map[string]string{
		"not json":      `s3cret`,
		"wrong type":    `{"event_type":{"s3cret":1}}`,
		"bad time":      `{"occurred_at":"s3cret"}`,
		"fails to pass": `{"event_type":"s3cret"}`,
	}

	for name, payload := range tests {
		t.Run(name, func(t *testing.T) {
			core, logs := observer.New(zapcore.DebugLevel)
			msg := &fakeMsg{data: payload, delivery: 1}

			failingConsumer(zap.New(core)).handle(context.Background(), msg)

			qt.Check(t, qt.Equals(msg.terms, 1))
			qt.Check(t, qt.Equals(msg.acks+msg.naks+len(msg.delays), 0))

			entries := logs.All()
			qt.Assert(t, qt.HasLen(entries, 1))
			qt.Check(t, qt.Equals(entries[0].Level, zapcore.ErrorLevel))

			fields := entries[0].ContextMap()
			qt.Check(t, qt.Equals(fields["subject"], any("audit.signing")))
			qt.Check(t, qt.Equals(fields["stream_sequence"], any(uint64(42))))
			qt.Check(t, qt.Not(qt.Equals(fields["reason"], any(""))))
			qt.Check(t, qt.Not(qt.StringContains(fmt.Sprint(entries[0].Message, fields), "s3cret")))
		})
	}
}

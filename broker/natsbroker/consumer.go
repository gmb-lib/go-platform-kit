package natsbroker

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"go.uber.org/zap"

	"github.com/gmb-lib/go-platform-kit/broker"
)

// defaultAckWait is how long JetStream waits for an ack before redelivering.
const defaultAckWait = 30 * time.Second

// The wait before a failed message is delivered again: the first one, and the
// ceiling it doubles up to.
const (
	defaultFirstRetryDelay = time.Second
	defaultMaxRetryDelay   = 5 * time.Minute
)

// ConsumerConfig configures a durable pull consumer bound to a stream subject.
type ConsumerConfig struct {
	// Stream is the JetStream stream name to bind (e.g. "AUDIT").
	Stream string
	// Durable is the durable consumer name; it makes the cursor survive
	// restarts, so a redeploy resumes without loss or replay-from-zero.
	Durable string
	// FilterSubject narrows the stream to one subject (e.g. "audit.signing").
	FilterSubject string
	// AckWait is the redelivery timeout (defaultAckWait when zero).
	AckWait time.Duration
	// MaxDeliver caps redelivery attempts (0 = unlimited). A poison message that
	// can never be processed should be capped + dead-lettered by the caller.
	MaxDeliver int
	// FirstRetryDelay is the wait after a message's first failed delivery; it
	// doubles with each further one (1s when zero).
	FirstRetryDelay time.Duration
	// MaxRetryDelay is the longest wait between two deliveries of a failing
	// message (5m when zero). It also caps FirstRetryDelay.
	MaxRetryDelay time.Duration
}

// Consumer drives broker.Dispatch over a durable JetStream consumer. It is
// framework-agnostic: a service wraps Start/Stop in its own task runner (e.g. an
// azugo core.Tasker) so the same code runs standalone or bundled inside another
// service. Handlers must be idempotent — delivery is at-least-once.
//
// Order is not kept: a failed message waits for its redelivery while later ones
// are handled. A handler that needs events in the order they happened must
// check that itself.
//
// A waiting message does not hold up the others, but it still counts as
// unacknowledged on the server, which stops sending new messages once their
// number reaches the consumer's MaxAckPending (1000 by default). With that many
// messages failing at once, newer ones stay in the stream until some succeed or
// are ended, which without a MaxDeliver can take for ever if none of them can
// succeed. A stream with a size or age limit can drop messages in the meantime.
type Consumer struct {
	cons       jetstream.Consumer
	store      broker.IdempotencyStore
	handler    broker.Handler
	log        *zap.Logger
	cc         jetstream.ConsumeContext
	firstDelay time.Duration
	maxDelay   time.Duration
}

// NewConsumer creates or updates the durable consumer and returns a Consumer.
// store may be nil (the sink's own event_id uniqueness is the durable dedup
// backstop); handler is required.
func NewConsumer(
	ctx context.Context,
	c *Conn,
	cc ConsumerConfig,
	store broker.IdempotencyStore,
	handler broker.Handler,
	log *zap.Logger,
) (*Consumer, error) {
	if handler == nil {
		return nil, errors.New("natsbroker: nil handler")
	}

	if c == nil || c.js == nil {
		return nil, errors.New("natsbroker: nil connection")
	}

	if log == nil {
		log = zap.NewNop()
	}

	ackWait := cc.AckWait
	if ackWait <= 0 {
		ackWait = defaultAckWait
	}

	cons, err := c.js.CreateOrUpdateConsumer(ctx, cc.Stream, jetstream.ConsumerConfig{
		Durable:       cc.Durable,
		FilterSubject: cc.FilterSubject,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       ackWait,
		MaxDeliver:    cc.MaxDeliver,
	})
	if err != nil {
		return nil, fmt.Errorf("natsbroker: ensure consumer %q on %q: %w", cc.Durable, cc.Stream, err)
	}

	return &Consumer{
		cons:       cons,
		store:      store,
		handler:    handler,
		log:        log,
		firstDelay: cc.FirstRetryDelay,
		maxDelay:   cc.MaxRetryDelay,
	}, nil
}

// Start begins consuming in the background. Each message is handed to
// broker.Dispatch (decode + dedupe + handler): success acks. A failure naks with
// a delay that doubles with each delivery of that message, so JetStream
// redelivers it later (an audit event is never silently dropped). A message that
// is not a valid envelope (broker.ErrInvalidEvent) is terminated and logged as
// an error. Call Stop to halt. ctx scopes the dispatched work (it flows into the
// handler / DB calls).
func (c *Consumer) Start(ctx context.Context) error {
	if c == nil || c.cons == nil {
		return errors.New("natsbroker: nil consumer")
	}

	cc, err := c.cons.Consume(func(msg jetstream.Msg) { c.handle(ctx, msg) })
	if err != nil {
		return fmt.Errorf("natsbroker: consume: %w", err)
	}

	c.cc = cc

	return nil
}

// handle dispatches one delivery and answers the server for it.
func (c *Consumer) handle(ctx context.Context, msg jetstream.Msg) {
	derr := broker.Dispatch(ctx, msg.Data(), c.store, c.handler)
	if derr == nil {
		if ackErr := msg.Ack(); ackErr != nil {
			// The event was processed; a failed ack only causes a redelivery,
			// which the idempotent handler absorbs.
			c.log.Warn("broker ack failed; event will be redelivered",
				zap.String("subject", msg.Subject()),
				zap.Error(ackErr),
			)
		}

		return
	}

	// The count comes from the server, so the delays keep growing across a
	// restart. Without it the first delay is used.
	var delivery, sequence uint64

	if meta, err := msg.Metadata(); err == nil {
		delivery, sequence = meta.NumDelivered, meta.Sequence.Stream
	}

	if errors.Is(derr, broker.ErrInvalidEvent) {
		c.log.Error("broker message is not a valid event; terminated",
			zap.String("subject", msg.Subject()),
			zap.Uint64("stream_sequence", sequence),
			zap.String("reason", derr.Error()),
		)

		// Term, not Ack: the server then publishes an advisory for it.
		if termErr := msg.Term(); termErr != nil {
			c.log.Warn("broker terminate failed; message will be redelivered",
				zap.String("subject", msg.Subject()),
				zap.Uint64("stream_sequence", sequence),
				zap.Error(termErr),
			)
		}

		return
	}

	delay := c.retryDelay(delivery)

	c.log.Warn("broker dispatch failed; nak for redelivery",
		zap.String("subject", msg.Subject()),
		zap.Uint64("stream_sequence", sequence),
		zap.Uint64("delivery", delivery),
		zap.Duration("retry_in", delay),
		zap.Error(derr),
	)

	// Never a plain Nak: the server redelivers that at once.
	_ = msg.NakWithDelay(delay)
}

// retryDelay is the wait after the given delivery (1 is the first) has failed.
func (c *Consumer) retryDelay(delivery uint64) time.Duration {
	delay, ceiling := c.firstDelay, c.maxDelay
	if delay <= 0 {
		delay = defaultFirstRetryDelay
	}

	if ceiling <= 0 {
		ceiling = defaultMaxRetryDelay
	}

	for n := uint64(1); n < delivery && delay < ceiling; n++ {
		if delay > ceiling/2 {
			return ceiling
		}

		delay *= 2
	}

	return min(delay, ceiling)
}

// Stop halts consumption. Safe to call when not started.
func (c *Consumer) Stop() {
	if c != nil && c.cc != nil {
		c.cc.Stop()
	}
}

package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// DefaultNotifyChannel is the PostgreSQL LISTEN/NOTIFY channel signaled by
	// migration 0005 when outbox rows are inserted.
	DefaultNotifyChannel       = "accordrail_outbox"
	defaultNotifyReconnectBase = 250 * time.Millisecond
	defaultNotifyReconnectMax  = 30 * time.Second
	notifyCloseTimeout         = 2 * time.Second
)

var notifyChannelPattern = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

type notifyConn interface {
	Listen(ctx context.Context, channel string) error
	WaitForNotification(ctx context.Context) error
	Close(ctx context.Context) error
}

type notifyConnector func(ctx context.Context) (notifyConn, error)

type pgxNotifyConn struct {
	conn *pgx.Conn
}

func (c *pgxNotifyConn) Listen(ctx context.Context, channel string) error {
	_, err := c.conn.Exec(ctx, "LISTEN "+pgx.Identifier{channel}.Sanitize())
	return err
}

func (c *pgxNotifyConn) WaitForNotification(ctx context.Context) error {
	_, err := c.conn.WaitForNotification(ctx)
	return err
}

func (c *pgxNotifyConn) Close(ctx context.Context) error {
	return c.conn.Close(ctx)
}

func newPoolNotifyConnector(pool *pgxpool.Pool) notifyConnector {
	return func(ctx context.Context) (notifyConn, error) {
		// Dial a dedicated connection outside the main pgxpool so LISTEN state
		// never pollutes pooled connections or consumes pool capacity.
		connCfg := pool.Config().ConnConfig.Copy()
		conn, err := pgx.ConnectConfig(ctx, connCfg)
		if err != nil {
			return nil, err
		}
		return &pgxNotifyConn{conn: conn}, nil
	}
}

func validateNotifyChannel(channel string) error {
	if !notifyChannelPattern.MatchString(channel) {
		return fmt.Errorf("invalid notify channel %q: must match %s", channel, notifyChannelPattern.String())
	}
	return nil
}

func signalWakeup(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// nextNotifyBackoff returns a jittered exponential reconnect delay within [base/2, max]
// (with overflow-safe doubling). Attempt is 0-based.
func nextNotifyBackoff(attempt int, base, max time.Duration) time.Duration {
	if base <= 0 {
		base = defaultNotifyReconnectBase
	}
	if max <= 0 {
		max = defaultNotifyReconnectMax
	}
	if max < base {
		max = base
	}
	delay := base
	for i := 0; i < attempt; i++ {
		if delay > max/2 {
			delay = max
			break
		}
		delay *= 2
	}
	if delay > max {
		delay = max
	}
	half := delay / 2
	if half <= 0 {
		return delay
	}
	return half + time.Duration(rand.Int64N(int64(delay-half)+1))
}

func closeNotifyConn(conn notifyConn) {
	if conn == nil {
		return
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), notifyCloseTimeout)
	defer cancel()
	_ = conn.Close(closeCtx)
}

func runNotifyListener(
	ctx context.Context,
	connect notifyConnector,
	channel string,
	base, max time.Duration,
	workerID string,
	logger *slog.Logger,
	wakeup chan<- struct{},
) {
	if connect == nil {
		return
	}
	attempt := 0
	for {
		if ctx.Err() != nil {
			return
		}

		conn, err := connect(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			delay := nextNotifyBackoff(attempt, base, max)
			logger.Warn("outbox notify connect failed",
				"worker_id", workerID,
				"channel", channel,
				"retry_in", delay.String(),
				"error", sanitizeError(err),
			)
			attempt++
			if !sleepContext(ctx, delay) {
				return
			}
			continue
		}

		if err := conn.Listen(ctx, channel); err != nil {
			closeNotifyConn(conn)
			if ctx.Err() != nil {
				return
			}
			delay := nextNotifyBackoff(attempt, base, max)
			logger.Warn("outbox notify listen failed",
				"worker_id", workerID,
				"channel", channel,
				"retry_in", delay.String(),
				"error", sanitizeError(err),
			)
			attempt++
			if !sleepContext(ctx, delay) {
				return
			}
			continue
		}

		// Reset backoff and send a catch-up wake-up pulse to claim rows committed
		// while the listener was disconnected.
		attempt = 0
		signalWakeup(wakeup)

		for {
			if err := conn.WaitForNotification(ctx); err != nil {
				closeNotifyConn(conn)
				if ctx.Err() != nil {
					return
				}
				delay := nextNotifyBackoff(attempt, base, max)
				logger.Warn("outbox notify disconnected",
					"worker_id", workerID,
					"channel", channel,
					"retry_in", delay.String(),
					"error", sanitizeError(err),
				)
				attempt++
				if !sleepContext(ctx, delay) {
					return
				}
				break
			}
			signalWakeup(wakeup)
		}
	}
}

func waitForWakeup(ctx context.Context, tick <-chan time.Time, wakeup <-chan struct{}) bool {
	select {
	case <-ctx.Done():
		return false
	case <-wakeup:
		return true
	case <-tick:
		return true
	}
}

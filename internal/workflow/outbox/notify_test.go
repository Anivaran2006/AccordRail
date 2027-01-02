package outbox

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Raizeo/AccordRail/internal/platform/logging"
)

type fakeNotifyConn struct {
	listenErr error
	notifyCh  chan error
	closed    atomic.Bool
	onClose   func()
}

func newFakeNotifyConn(listenErr error) *fakeNotifyConn {
	return &fakeNotifyConn{
		listenErr: listenErr,
		notifyCh:  make(chan error, 8),
	}
}

func (c *fakeNotifyConn) Listen(ctx context.Context, channel string) error {
	return c.listenErr
}

func (c *fakeNotifyConn) WaitForNotification(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-c.notifyCh:
		return err
	}
}

func (c *fakeNotifyConn) Close(ctx context.Context) error {
	c.closed.Store(true)
	if c.onClose != nil {
		c.onClose()
	}
	return nil
}

func TestValidateNotifyChannel(t *testing.T) {
	valid := []string{"accordrail_outbox", "outbox_1", "_internal", strings.Repeat("a", 63)}
	for _, ch := range valid {
		if err := validateNotifyChannel(ch); err != nil {
			t.Errorf("validateNotifyChannel(%q) unexpected error: %v", ch, err)
		}
	}

	invalid := []string{
		"",
		"AccordRail",
		"1outbox",
		"outbox-events",
		"outbox; DROP TABLE outbox_events",
		"public.accordrail_outbox",
		strings.Repeat("a", 64),
	}
	for _, ch := range invalid {
		if err := validateNotifyChannel(ch); err == nil {
			t.Errorf("validateNotifyChannel(%q) = nil, want error", ch)
		}
	}
}

func TestDefaultConfigNotifyDefaults(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.NotifyEnabled {
		t.Fatal("DefaultConfig().NotifyEnabled = true, want false (opt-in)")
	}
	if cfg.NotifyChannel != DefaultNotifyChannel {
		t.Fatalf("DefaultConfig().NotifyChannel = %q, want %q", cfg.NotifyChannel, DefaultNotifyChannel)
	}
	if cfg.NotifyReconnectBase <= 0 || cfg.NotifyReconnectMax < cfg.NotifyReconnectBase {
		t.Fatalf("invalid reconnect defaults: base=%v max=%v", cfg.NotifyReconnectBase, cfg.NotifyReconnectMax)
	}
}

func TestNewWorkerNotifyValidation(t *testing.T) {
	store := &fakeEventStore{}
	base := func() Config {
		return Config{
			WorkerID:       "w1",
			BatchSize:      2,
			MaxConcurrency: 2,
			PollInterval:   50 * time.Millisecond,
			LeaseDuration:  200 * time.Millisecond,
			HandlerTimeout: 100 * time.Millisecond,
			ShutdownGrace:  100 * time.Millisecond,
			Retry:          DefaultRetryPolicy(),
		}
	}

	t.Run("invalid channel rejected", func(t *testing.T) {
		cfg := base()
		cfg.NotifyEnabled = true
		cfg.NotifyChannel = "bad;channel"
		connect := func(context.Context) (notifyConn, error) { return newFakeNotifyConn(nil), nil }
		if _, err := newWorkerWithNotify(store, NewRegistry(), nil, cfg, connect); err == nil {
			t.Fatal("expected error for invalid notify channel")
		}
	})

	t.Run("nil connector rejected when enabled", func(t *testing.T) {
		cfg := base()
		cfg.NotifyEnabled = true
		if _, err := newWorkerWithNotify(store, NewRegistry(), nil, cfg, nil); err == nil {
			t.Fatal("expected error when notify enabled without connector")
		}
	})

	t.Run("max backoff clamped to base", func(t *testing.T) {
		cfg := base()
		cfg.NotifyEnabled = true
		cfg.NotifyReconnectBase = 500 * time.Millisecond
		cfg.NotifyReconnectMax = 100 * time.Millisecond
		connect := func(context.Context) (notifyConn, error) { return newFakeNotifyConn(nil), nil }
		w, err := newWorkerWithNotify(store, NewRegistry(), nil, cfg, connect)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if w.cfg.NotifyChannel != DefaultNotifyChannel {
			t.Fatalf("NotifyChannel = %q, want %q", w.cfg.NotifyChannel, DefaultNotifyChannel)
		}
		if w.cfg.NotifyReconnectMax != cfg.NotifyReconnectBase {
			t.Fatalf("NotifyReconnectMax = %v, want %v", w.cfg.NotifyReconnectMax, cfg.NotifyReconnectBase)
		}
	})
}

func TestSignalWakeupCoalesces(t *testing.T) {
	ch := make(chan struct{}, 1)
	for i := 0; i < 100; i++ {
		signalWakeup(ch)
	}
	if len(ch) != 1 {
		t.Fatalf("len(ch) = %d, want 1", len(ch))
	}
	<-ch
	select {
	case <-ch:
		t.Fatal("expected channel to be empty after draining coalesced wake-up")
	default:
	}
}

func TestNextNotifyBackoffBoundsAndOverflow(t *testing.T) {
	base := 100 * time.Millisecond
	max := 1 * time.Second
	for _, attempt := range []int{0, 1, 2, 5, 20, 100, 10000} {
		for i := 0; i < 50; i++ {
			got := nextNotifyBackoff(attempt, base, max)
			if got < base/2 || got > max {
				t.Fatalf("attempt=%d: nextNotifyBackoff() = %v, want within [%v, %v]", attempt, got, base/2, max)
			}
		}
	}
}

func TestNotifyListenerReconnectsAndSanitizesLogs(t *testing.T) {
	var logBuf bytes.Buffer
	var logMu sync.Mutex
	logger := logging.NewWithWriter(&syncWriter{mu: &logMu, buf: &logBuf}, "debug")

	const rawSecret = "super-secret-password-123"
	connListenFail := newFakeNotifyConn(errors.New("listen failed postgres://accordrail:" + rawSecret + "@db:5432/accordrail"))
	connDrop := newFakeNotifyConn(nil)
	connDrop.notifyCh <- errors.New("connection reset while using token=" + rawSecret)
	connHealthy := newFakeNotifyConn(nil)

	var attempts atomic.Int32
	connectedHealthy := make(chan struct{})
	connect := func(ctx context.Context) (notifyConn, error) {
		switch attempts.Add(1) {
		case 1:
			return nil, errors.New("dial postgres://accordrail:" + rawSecret + "@db:5432/accordrail: refused")
		case 2:
			return connListenFail, nil
		case 3:
			return connDrop, nil
		default:
			select {
			case <-connectedHealthy:
			default:
				close(connectedHealthy)
			}
			return connHealthy, nil
		}
	}

	wakeup := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runNotifyListener(ctx, connect, DefaultNotifyChannel, 5*time.Millisecond, 10*time.Millisecond, "worker-1", logger, wakeup)
	}()

	select {
	case <-connectedHealthy:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for listener to reconnect")
	}

	// Drain catch-up pulse, then verify live notification arrives.
	select {
	case <-wakeup:
	case <-time.After(time.Second):
		t.Fatal("expected wake-up pulse on reconnect")
	}
	connHealthy.notifyCh <- nil
	select {
	case <-wakeup:
	case <-time.After(time.Second):
		t.Fatal("expected wake-up pulse on notification")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("listener goroutine did not exit after cancel")
	}

	if !connListenFail.closed.Load() {
		t.Fatal("expected listen-failed conn to be closed")
	}
	if !connDrop.closed.Load() {
		t.Fatal("expected dropped conn to be closed")
	}
	if !connHealthy.closed.Load() {
		t.Fatal("expected healthy conn to be closed on shutdown")
	}

	logMu.Lock()
	logs := logBuf.String()
	logMu.Unlock()
	if strings.Contains(logs, rawSecret) {
		t.Fatalf("logs leaked raw secret: %s", logs)
	}
	if !strings.Contains(logs, "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in listener error logs, got: %s", logs)
	}
}

func TestWorkerNotifyWakesBeforePollIntervalAndDrainsListener(t *testing.T) {
	store := &fakeEventStore{}
	reg := NewRegistry()
	handled := make(chan string, 1)
	if err := reg.Register("test.event", HandlerFunc(func(ctx context.Context, event Event) error {
		handled <- event.ID
		return nil
	})); err != nil {
		t.Fatalf("Register() error = %v", err)
	}

	conn := newFakeNotifyConn(nil)
	var closed atomic.Bool
	conn.onClose = func() { closed.Store(true) }
	listenStarted := make(chan struct{})
	connect := func(ctx context.Context) (notifyConn, error) {
		select {
		case <-listenStarted:
		default:
			close(listenStarted)
		}
		return conn, nil
	}

	cfg := Config{
		WorkerID:            "w-notify",
		BatchSize:           4,
		MaxConcurrency:      4,
		PollInterval:        10 * time.Second,
		LeaseDuration:       1 * time.Second,
		HandlerTimeout:      500 * time.Millisecond,
		ShutdownGrace:       500 * time.Millisecond,
		Retry:               DefaultRetryPolicy(),
		NotifyEnabled:       true,
		NotifyChannel:       DefaultNotifyChannel,
		NotifyReconnectBase: 10 * time.Millisecond,
		NotifyReconnectMax:  50 * time.Millisecond,
	}
	w, err := newWorkerWithNotify(store, reg, nil, cfg, connect)
	if err != nil {
		t.Fatalf("newWorkerWithNotify() error = %v", err)
	}

	baseGoroutines := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- w.Run(ctx) }()

	select {
	case <-listenStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for notify listener to connect")
	}

	// Enqueue an event after the worker has entered its idle wait.
	store.mu.Lock()
	store.pending = makeFakeEvents(1)
	store.mu.Unlock()
	conn.notifyCh <- nil

	select {
	case id := <-handled:
		if id != "ev-0" {
			t.Fatalf("handled event = %q, want ev-0", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not wake up before PollInterval (10s)")
	}

	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run() did not return promptly after cancel")
	}

	if !closed.Load() {
		t.Fatal("expected Run() to wait for listener goroutine to close dedicated conn before returning")
	}
	deadline := time.Now().Add(time.Second)
	for runtime.NumGoroutine() > baseGoroutines && time.Now().Before(deadline) {
		runtime.Gosched()
		time.Sleep(5 * time.Millisecond)
	}
	if got := runtime.NumGoroutine(); got > baseGoroutines {
		t.Fatalf("goroutine leak detected: got %d goroutines after shutdown, baseline %d", got, baseGoroutines)
	}
}

func TestWorkerNotifyFallbackToPollingOnListenerFailure(t *testing.T) {
	store := &fakeEventStore{}
	reg := NewRegistry()
	handled := make(chan string, 1)
	if err := reg.Register("test.event", HandlerFunc(func(ctx context.Context, event Event) error {
		handled <- event.ID
		return nil
	})); err != nil {
		t.Fatalf("Register() error = %v", err)
	}

	attempted := make(chan struct{})
	var once sync.Once
	connect := func(ctx context.Context) (notifyConn, error) {
		once.Do(func() { close(attempted) })
		return nil, errors.New("listener unavailable")
	}

	cfg := Config{
		WorkerID:            "w-fallback",
		BatchSize:           4,
		MaxConcurrency:      4,
		PollInterval:        25 * time.Millisecond,
		LeaseDuration:       1 * time.Second,
		HandlerTimeout:      500 * time.Millisecond,
		ShutdownGrace:       500 * time.Millisecond,
		Retry:               DefaultRetryPolicy(),
		NotifyEnabled:       true,
		NotifyChannel:       DefaultNotifyChannel,
		NotifyReconnectBase: 20 * time.Millisecond,
		NotifyReconnectMax:  40 * time.Millisecond,
	}
	w, err := newWorkerWithNotify(store, reg, logging.NewWithWriter(&bytes.Buffer{}, "warn"), cfg, connect)
	if err != nil {
		t.Fatalf("newWorkerWithNotify() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- w.Run(ctx) }()

	// Queue work only after the listener starts. Otherwise the initial claim
	// can finish the test before the connection failure is ever exercised.
	select {
	case <-attempted:
	case <-time.After(2 * time.Second):
		t.Fatal("listener did not attempt to connect")
	}
	store.mu.Lock()
	store.pending = makeFakeEvents(1)
	store.mu.Unlock()

	select {
	case id := <-handled:
		if id != "ev-0" {
			t.Fatalf("handled event = %q, want ev-0", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not fall back to polling when listener failed")
	}

	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("Run() error = %v", err)
	}
}

func TestWorkerNotifyDisabledNeverCallsConnector(t *testing.T) {
	store := &fakeEventStore{pending: makeFakeEvents(1)}
	reg := NewRegistry()
	handled := make(chan struct{}, 1)
	if err := reg.Register("test.event", HandlerFunc(func(ctx context.Context, event Event) error {
		handled <- struct{}{}
		return nil
	})); err != nil {
		t.Fatalf("Register() error = %v", err)
	}

	var called atomic.Bool
	connect := func(ctx context.Context) (notifyConn, error) {
		called.Store(true)
		return newFakeNotifyConn(nil), nil
	}

	cfg := Config{
		WorkerID:       "w-disabled",
		BatchSize:      2,
		MaxConcurrency: 2,
		PollInterval:   20 * time.Millisecond,
		LeaseDuration:  1 * time.Second,
		HandlerTimeout: 500 * time.Millisecond,
		ShutdownGrace:  500 * time.Millisecond,
		Retry:          DefaultRetryPolicy(),
		NotifyEnabled:  false,
	}
	w, err := newWorkerWithNotify(store, reg, nil, cfg, connect)
	if err != nil {
		t.Fatalf("newWorkerWithNotify() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() { runDone <- w.Run(ctx) }()

	select {
	case <-handled:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not process event with polling")
	}
	cancel()
	if err := <-runDone; err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if called.Load() {
		t.Fatal("notify connector must not be called when NotifyEnabled is false")
	}
}

type syncWriter struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

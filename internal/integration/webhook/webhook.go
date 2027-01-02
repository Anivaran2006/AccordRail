// Package webhook implements a stdlib-only, SSRF-protected outbound webhook
// delivery adapter with timestamped HMAC-SHA256 signing.
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// HeaderEventID identifies the domain event being delivered.
	HeaderEventID = "X-AccordRail-Event-ID"
	// HeaderDeliveryAttempt records the 1-based delivery attempt number.
	HeaderDeliveryAttempt = "X-AccordRail-Delivery-Attempt"
	// HeaderTimestamp carries the UTC Unix seconds used in the signature.
	HeaderTimestamp = "X-AccordRail-Timestamp"
	// HeaderSignatureV1 carries the hex-encoded HMAC-SHA256 signature prefixed with "sha256=".
	HeaderSignatureV1 = "X-AccordRail-Signature-V1"

	// DefaultMaxResponseBytes caps drained response bodies at 64 KiB.
	DefaultMaxResponseBytes int64 = 64 << 10
	// DefaultMaxRetryAfter caps honored Retry-After delays at 10 minutes.
	DefaultMaxRetryAfter = 10 * time.Minute
)

var (
	// ErrBlockedTarget is returned when a webhook URL violates scheme, userinfo,
	// or IP-range SSRF policy.
	ErrBlockedTarget = errors.New("webhook target blocked by policy")
	// ErrInvalidSignature is returned when a signature is malformed or does not match.
	ErrInvalidSignature = errors.New("invalid webhook signature")
	// ErrTimestampExpired is returned when a webhook timestamp falls outside the replay window.
	ErrTimestampExpired = errors.New("webhook timestamp outside tolerance window")

	cgnatPrefix    = netip.MustParsePrefix("100.64.0.0/10")
	metadataPrefix = netip.MustParsePrefix("169.254.169.254/32")
)

// Resolver abstracts DNS lookup for deterministic testing.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Config configures a Client.
type Config struct {
	// AllowHTTP permits plain http:// URLs (for local development/tests only).
	AllowHTTP bool
	// AllowPrivateIPs permits dialing private/loopback IPs (for local tests only).
	AllowPrivateIPs bool
	// Timeout bounds the overall HTTP request. Defaults to 10s.
	Timeout time.Duration
	// MaxResponseBytes caps response body draining. Defaults to 64 KiB.
	MaxResponseBytes int64
	// MaxRetryAfter caps honored Retry-After headers. Defaults to 10m.
	MaxRetryAfter time.Duration
	// Resolver overrides DNS resolution; defaults to net.DefaultResolver.
	Resolver Resolver
	// Now overrides the clock; defaults to time.Now.
	Now func() time.Time
}

// DeliveryRequest describes one outbound webhook delivery attempt.
type DeliveryRequest struct {
	URL     string
	EventID string
	Attempt int
	Secret  string
	Body    []byte
}

// DeliveryResult classifies the outcome of an outbound delivery attempt.
type DeliveryResult struct {
	StatusCode   int
	Delivered    bool
	Retryable    bool
	RetryAfter   time.Duration
	ResponseBody []byte
	Err          error
}

// Client delivers signed webhooks over an SSRF-protected transport.
type Client struct {
	cfg    Config
	http   *http.Client
	lookup Resolver
	now    func() time.Time
}

// NewClient constructs a Client with safe defaults.
func NewClient(cfg Config) *Client {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 10 * time.Second
	}
	if cfg.MaxResponseBytes <= 0 {
		cfg.MaxResponseBytes = DefaultMaxResponseBytes
	}
	if cfg.MaxRetryAfter <= 0 {
		cfg.MaxRetryAfter = DefaultMaxRetryAfter
	}
	lookup := cfg.Resolver
	if lookup == nil {
		lookup = net.DefaultResolver
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	c := &Client{
		cfg:    cfg,
		lookup: lookup,
		now:    now,
	}

	dialer := &net.Dialer{Timeout: cfg.Timeout}
	transport := &http.Transport{
		Proxy:                 nil,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: cfg.Timeout,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("%w: invalid address", ErrBlockedTarget)
			}
			ips, err := c.resolveAndValidate(ctx, host)
			if err != nil {
				return nil, err
			}
			pinned := net.JoinHostPort(ips[0].String(), port)
			return dialer.DialContext(ctx, network, pinned)
		},
	}

	c.http = &http.Client{
		Timeout:   cfg.Timeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	return c
}

// IsBlockedIP reports whether ip falls into any disallowed SSRF range.
// IPv4-mapped IPv6 addresses (e.g., ::ffff:127.0.0.1) are unmapped first.
func IsBlockedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if ip.Is4() && (cgnatPrefix.Contains(ip) || metadataPrefix.Contains(ip)) {
		return true
	}
	return false
}

func (c *Client) validateURL(rawURL string) (*url.URL, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("%w: invalid URL", ErrBlockedTarget)
	}
	if u.User != nil {
		return nil, fmt.Errorf("%w: embedded userinfo is forbidden", ErrBlockedTarget)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
	case "http":
		if !c.cfg.AllowHTTP {
			return nil, fmt.Errorf("%w: only https is allowed", ErrBlockedTarget)
		}
	default:
		return nil, fmt.Errorf("%w: unsupported scheme", ErrBlockedTarget)
	}
	return u, nil
}

func (c *Client) resolveAndValidate(ctx context.Context, host string) ([]netip.Addr, error) {
	if ip, err := netip.ParseAddr(host); err == nil {
		if !c.cfg.AllowPrivateIPs && IsBlockedIP(ip) {
			return nil, fmt.Errorf("%w: disallowed IP address", ErrBlockedTarget)
		}
		return []netip.Addr{ip.Unmap()}, nil
	}

	ips, err := c.lookup.LookupNetIP(ctx, "ip", host)
	if err != nil || len(ips) == 0 {
		return nil, errors.New("dns resolution failed")
	}
	out := make([]netip.Addr, 0, len(ips))
	for _, ip := range ips {
		ip = ip.Unmap()
		if !c.cfg.AllowPrivateIPs && IsBlockedIP(ip) {
			return nil, fmt.Errorf("%w: host resolved to disallowed IP", ErrBlockedTarget)
		}
		out = append(out, ip)
	}
	return out, nil
}

// SignPayload returns the X-AccordRail-Signature-V1 header value for timestamp and body.
func SignPayload(secret string, timestamp int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(timestamp, 10)))
	mac.Write([]byte{'.'})
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// VerifySignature verifies a timestamped HMAC-SHA256 webhook signature in constant time.
func VerifySignature(secret string, timestamp int64, body []byte, header string, now time.Time, tolerance time.Duration) error {
	if tolerance > 0 {
		diff := now.Sub(time.Unix(timestamp, 0))
		if diff < 0 {
			diff = -diff
		}
		if diff > tolerance {
			return ErrTimestampExpired
		}
	}
	if !strings.HasPrefix(header, "sha256=") {
		return ErrInvalidSignature
	}
	expected := SignPayload(secret, timestamp, body)
	if !hmac.Equal([]byte(header), []byte(expected)) {
		return ErrInvalidSignature
	}
	return nil
}

// ParseRetryAfter parses an HTTP Retry-After header (delta-seconds or HTTP-date)
// and bounds it to maxDelay.
func ParseRetryAfter(header string, now time.Time, maxDelay time.Duration) time.Duration {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0
	}
	if secs, err := strconv.Atoi(header); err == nil {
		if secs <= 0 {
			return 0
		}
		d := time.Duration(secs) * time.Second
		if maxDelay > 0 && d > maxDelay {
			return maxDelay
		}
		return d
	}
	if t, err := http.ParseTime(header); err == nil {
		d := t.Sub(now)
		if d <= 0 {
			return 0
		}
		if maxDelay > 0 && d > maxDelay {
			return maxDelay
		}
		return d
	}
	return 0
}

// Deliver sends a signed outbound webhook and returns a classified DeliveryResult.
// Error messages intentionally omit destination URLs and secrets.
func (c *Client) Deliver(ctx context.Context, req DeliveryRequest) DeliveryResult {
	u, err := c.validateURL(req.URL)
	if err != nil {
		return DeliveryResult{Retryable: false, Err: err}
	}

	attempt := req.Attempt
	if attempt < 1 {
		attempt = 1
	}
	ts := c.now().UTC().Unix()
	sig := SignPayload(req.Secret, ts, req.Body)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(req.Body))
	if err != nil {
		return DeliveryResult{Retryable: false, Err: errors.New("failed to construct webhook request")}
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set(HeaderEventID, req.EventID)
	httpReq.Header.Set(HeaderDeliveryAttempt, strconv.Itoa(attempt))
	httpReq.Header.Set(HeaderTimestamp, strconv.FormatInt(ts, 10))
	httpReq.Header.Set(HeaderSignatureV1, sig)

	resp, err := c.http.Do(httpReq)
	if err != nil {
		if errors.Is(err, ErrBlockedTarget) {
			return DeliveryResult{Retryable: false, Err: ErrBlockedTarget}
		}
		return DeliveryResult{Retryable: true, Err: errors.New("webhook transport failure")}
	}
	defer resp.Body.Close()

	limited := io.LimitReader(resp.Body, c.cfg.MaxResponseBytes)
	body, _ := io.ReadAll(limited)
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, c.cfg.MaxResponseBytes))

	status := resp.StatusCode
	if status >= 200 && status < 300 {
		return DeliveryResult{StatusCode: status, Delivered: true, ResponseBody: body}
	}

	retryable := status == http.StatusRequestTimeout ||
		status == http.StatusTooEarly ||
		status == http.StatusTooManyRequests ||
		status >= 500

	var retryAfter time.Duration
	if retryable {
		retryAfter = ParseRetryAfter(resp.Header.Get("Retry-After"), c.now(), c.cfg.MaxRetryAfter)
	}

	return DeliveryResult{
		StatusCode:   status,
		Delivered:    false,
		Retryable:    retryable,
		RetryAfter:   retryAfter,
		ResponseBody: body,
	}
}

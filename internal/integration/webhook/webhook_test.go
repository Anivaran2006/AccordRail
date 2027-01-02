package webhook

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"
)

type fakeResolver struct {
	ips   []netip.Addr
	calls int
}

func (f *fakeResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	f.calls++
	return f.ips, nil
}

func TestIsBlockedIPMatrix(t *testing.T) {
	blocked := []string{
		"127.0.0.1",
		"10.0.0.1",
		"172.16.0.1",
		"192.168.1.1",
		"169.254.169.254",
		"100.64.0.1",
		"0.0.0.0",
		"224.0.0.1",
		"::1",
		"fe80::1",
		"fc00::1",
		"::ffff:127.0.0.1",
		"::ffff:169.254.169.254",
	}
	for _, s := range blocked {
		ip := netip.MustParseAddr(s)
		if !IsBlockedIP(ip) {
			t.Errorf("expected %s to be blocked", s)
		}
	}
	allowed := []string{"93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"}
	for _, s := range allowed {
		ip := netip.MustParseAddr(s)
		if IsBlockedIP(ip) {
			t.Errorf("expected %s to be allowed", s)
		}
	}
}

func TestMixedPublicAndPrivateDNSRejected(t *testing.T) {
	res := &fakeResolver{
		ips: []netip.Addr{
			netip.MustParseAddr("93.184.216.34"),
			netip.MustParseAddr("10.0.0.5"),
		},
	}
	client := NewClient(Config{Resolver: res})
	result := client.Deliver(context.Background(), DeliveryRequest{
		URL:     "https://partner.example.com/hook",
		EventID: "evt_1",
		Secret:  "topsecret",
		Body:    []byte(`{"ok":true}`),
	})
	if result.Retryable || !errors.Is(result.Err, ErrBlockedTarget) {
		t.Fatalf("expected non-retryable ErrBlockedTarget, got retryable=%v err=%v", result.Retryable, result.Err)
	}
	if res.calls != 1 {
		t.Fatalf("expected single DNS lookup, got %d", res.calls)
	}
}

func TestSignatureRoundTripTamperAndExpiry(t *testing.T) {
	now := time.Unix(1700000100, 0)
	ts := now.Unix()
	body := []byte(`{"event":"settlement.completed"}`)
	secret := "whsec_test_123"

	sig := SignPayload(secret, ts, body)
	if err := VerifySignature(secret, ts, body, sig, now, 5*time.Minute); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}
	if err := VerifySignature(secret, ts, []byte(`{"event":"tampered"}`), sig, now, 5*time.Minute); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature on tamper, got %v", err)
	}
	if err := VerifySignature(secret, ts-600, body, sig, now, 5*time.Minute); !errors.Is(err, ErrTimestampExpired) {
		t.Fatalf("expected ErrTimestampExpired on old timestamp, got %v", err)
	}
}

func TestParseRetryAfter(t *testing.T) {
	now := time.Unix(1700000000, 0)
	if got := ParseRetryAfter("12", now, time.Minute); got != 12*time.Second {
		t.Fatalf("got %v, want 12s", got)
	}
	if got := ParseRetryAfter("9999", now, time.Minute); got != time.Minute {
		t.Fatalf("expected cap at 1m, got %v", got)
	}
	future := now.Add(30 * time.Second).UTC().Format(http.TimeFormat)
	if got := ParseRetryAfter(future, now, time.Minute); got != 30*time.Second {
		t.Fatalf("HTTP-date: got %v, want 30s", got)
	}
}

func TestDeliverRedirectNotFollowedAndOversizedBodyTruncated(t *testing.T) {
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("redirect must never be followed")
		w.WriteHeader(http.StatusOK)
	}))
	defer redirectTarget.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, redirectTarget.URL, http.StatusFound)
		case "/large":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bytes.Repeat([]byte("A"), 200_000))
		case "/signed":
			body, _ := io.ReadAll(r.Body)
			ts, _ := strconv.ParseInt(r.Header.Get(HeaderTimestamp), 10, 64)
			sig := r.Header.Get(HeaderSignatureV1)
			if err := VerifySignature("s3cr3t", ts, body, sig, time.Now(), time.Minute); err != nil {
				http.Error(w, err.Error(), http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	client := NewClient(Config{
		AllowHTTP:        true,
		AllowPrivateIPs:  true,
		MaxResponseBytes: 64 << 10,
	})

	redirRes := client.Deliver(context.Background(), DeliveryRequest{
		URL:     srv.URL + "/redirect",
		EventID: "evt_r",
		Secret:  "s3cr3t",
		Body:    []byte(`{}`),
	})
	if redirRes.Delivered || redirRes.Retryable || redirRes.StatusCode != http.StatusFound {
		t.Fatalf("unexpected redirect result: %+v", redirRes)
	}

	largeRes := client.Deliver(context.Background(), DeliveryRequest{
		URL:     srv.URL + "/large",
		EventID: "evt_l",
		Secret:  "s3cr3t",
		Body:    []byte(`{}`),
	})
	if !largeRes.Delivered || int64(len(largeRes.ResponseBody)) != 64<<10 {
		t.Fatalf("expected truncated 64 KiB body, got len=%d delivered=%v", len(largeRes.ResponseBody), largeRes.Delivered)
	}

	signedRes := client.Deliver(context.Background(), DeliveryRequest{
		URL:     srv.URL + "/signed",
		EventID: "evt_s",
		Attempt: 2,
		Secret:  "s3cr3t",
		Body:    []byte(`{"amount":42}`),
	})
	if !signedRes.Delivered {
		t.Fatalf("expected signed delivery to succeed, got %+v", signedRes)
	}

	// Rejects URLs with embedded userinfo.
	uiRes := client.Deliver(context.Background(), DeliveryRequest{
		URL:     strings.Replace(srv.URL, "http://", "http://user:pass@", 1),
		EventID: "evt_u",
		Secret:  "s3cr3t",
		Body:    []byte(`{}`),
	})
	if uiRes.Retryable || !errors.Is(uiRes.Err, ErrBlockedTarget) {
		t.Fatalf("expected userinfo URL to be blocked, got %+v", uiRes)
	}
}

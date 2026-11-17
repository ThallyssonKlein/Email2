package main

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"golang.org/x/time/rate"
	"google.golang.org/api/googleapi"
)

func TestParseRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	h := http.Header{}
	if _, ok := parseRetryAfter(h, now); ok {
		t.Fatal("header ausente não deveria ser ok")
	}
	h.Set("Retry-After", "7")
	if d, ok := parseRetryAfter(h, now); !ok || d != 7*time.Second {
		t.Fatalf("segundos: %v %v", d, ok)
	}
	h.Set("Retry-After", now.Add(30*time.Second).UTC().Format(http.TimeFormat))
	if d, ok := parseRetryAfter(h, now); !ok || d != 30*time.Second {
		t.Fatalf("data: %v %v", d, ok)
	}
	h.Set("Retry-After", "lixo")
	if _, ok := parseRetryAfter(h, now); ok {
		t.Fatal("valor inválido não deveria ser ok")
	}
}

func TestJitterRange(t *testing.T) {
	for range 1000 {
		if d := jitter(time.Second); d < time.Second/2 || d > time.Second {
			t.Fatalf("jitter fora do intervalo: %v", d)
		}
	}
}

func testGmailClient() *gmailClient {
	return &gmailClient{limiter: rate.NewLimiter(rate.Inf, 1<<20)}
}

func TestCallHonorsRetryAfterAndStopsOnSuccess(t *testing.T) {
	gc := testGmailClient()
	calls := 0
	hdr := http.Header{"Retry-After": []string{"0"}}
	err := gc.call(context.Background(), 1, func(context.Context) error {
		calls++
		if calls < 3 {
			return &googleapi.Error{Code: 429, Header: hdr}
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}

func TestCallRetriesAreBounded(t *testing.T) {
	gc := testGmailClient()
	calls := 0
	hdr := http.Header{"Retry-After": []string{"0"}}
	err := gc.call(context.Background(), 1, func(context.Context) error {
		calls++
		return &googleapi.Error{Code: 503, Header: hdr}
	})
	if err == nil || calls != gmailMaxRetries+1 {
		t.Fatalf("err=%v calls=%d (want %d)", err, calls, gmailMaxRetries+1)
	}
}

func TestCallDoesNotRetryPermanentErrors(t *testing.T) {
	gc := testGmailClient()
	calls := 0
	err := gc.call(context.Background(), 1, func(context.Context) error {
		calls++
		return &googleapi.Error{Code: 404}
	})
	if err == nil || calls != 1 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}

func TestCallRetriesConsumeLimiterBudget(t *testing.T) {
	// Finite limiter with a tiny burst: later attempts must wait for tokens.
	gc := &gmailClient{limiter: rate.NewLimiter(50, 1)}
	hdr := http.Header{"Retry-After": []string{"0"}}
	calls := 0
	start := time.Now()
	_ = gc.call(context.Background(), 1, func(context.Context) error {
		calls++
		if calls < 3 {
			return &googleapi.Error{Code: 429, Header: hdr}
		}
		return nil
	})
	// 3 attempts at 50/s with burst 1 need >= ~40ms.
	if el := time.Since(start); el < 30*time.Millisecond {
		t.Fatalf("retries não passaram pelo limiter (levou %v)", el)
	}
}

func TestCallStopsOnContextCancel(t *testing.T) {
	gc := testGmailClient()
	ctx, cancel := context.WithCancel(context.Background())
	hdr := http.Header{"Retry-After": []string{"3600"}}
	timer := time.AfterFunc(20*time.Millisecond, cancel)
	defer timer.Stop()
	err := gc.call(ctx, 1, func(context.Context) error {
		return &googleapi.Error{Code: 429, Header: hdr}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}
}

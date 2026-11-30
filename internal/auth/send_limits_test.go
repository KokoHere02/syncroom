package auth

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRollingSendLimits(t *testing.T) {
	start := time.Date(2026, 1, 1, 23, 58, 0, 0, time.UTC)
	var history []int64
	check := func(at, wait time.Duration) {
		t.Helper()
		next, err := nextSendTimes(history, start.Add(at))
		if wait == 0 {
			if err != nil {
				t.Fatalf("at %s: %v", at, err)
			}
			history = next
			return
		}
		var limit *SendLimitError
		if !errors.As(err, &limit) || limit.RetryAfter != wait {
			t.Fatalf("at %s: got %v, want wait %s", at, limit, wait)
		}
	}
	for _, hour := range []time.Duration{0, time.Hour} {
		for i := range 5 {
			check(hour+time.Duration(i)*time.Minute, 0)
			if i < 4 {
				check(hour+time.Duration(i+1)*time.Minute-time.Millisecond, time.Millisecond)
			}
		}
		if hour == 0 {
			check(5*time.Minute, 55*time.Minute)
			check(time.Hour-time.Millisecond, time.Millisecond)
		}
	}
	check(2*time.Hour, 22*time.Hour)
	check(24*time.Hour-time.Millisecond, time.Millisecond)
	check(24*time.Hour, 0)
	check(24*time.Hour+time.Minute, 0)
}

func TestSendLimitsAcrossPurposesAndSessions(t *testing.T) {
	for _, tc := range []struct{ method, first, second string }{
		{"phone", "13800000000", "+8613800000000"},
		{"email", " User@example.test ", "user@EXAMPLE.test"},
	} {
		t.Run(tc.method, func(t *testing.T) {
			ctx := context.Background()
			histories := make(map[string][]int64)
			reserve := func(_ context.Context, key string) error {
				next, err := nextSendTimes(histories[key], time.Now())
				if err == nil {
					histories[key] = next
				}
				return err
			}
			started, release := make(chan struct{}), make(chan struct{})
			deliver := func(context.Context, string, string, string, string) error {
				close(started)
				<-release
				return ErrDelivery
			}
			a := &Accounts{codes: newCodes(reserve, deliver)}
			finished := make(chan error, 1)
			go func() { finished <- a.SendCode(ctx, tc.method, tc.first, "register", "first") }()
			<-started
			err := a.SendCode(ctx, tc.method, tc.second, "login", "second")
			close(release)
			if !errors.Is(<-finished, ErrDelivery) || !errors.Is(err, ErrCooldown) {
				t.Fatalf("concurrent request: %v", err)
			}
			// Even if the provider timed out, a new session cannot immediately retry.
			if err := a.SendCode(ctx, tc.method, tc.second, "login", "third"); !errors.Is(err, ErrCooldown) {
				t.Fatalf("retry: %v", err)
			}
		})
	}
}

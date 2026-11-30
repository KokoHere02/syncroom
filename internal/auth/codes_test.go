package auth

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCodeBindingAndConsumption(t *testing.T) {
	const email = "qa@example.test"
	var received string
	now := time.Now()
	var history []int64
	reserve := func(context.Context, string) error {
		next, err := nextSendTimes(history, now)
		if err == nil {
			history = next
		}
		return err
	}
	a := &Accounts{codes: newCodes(reserve, func(_ context.Context, _, _, _, code string) error {
		received = code
		return nil
	})}
	send := func() error { return a.SendCode(context.Background(), "email", email, "register", "first") }
	if err := send(); err != nil || len(received) != 6 {
		t.Fatal("delivery failed")
	}
	if !errors.Is(send(), ErrCooldown) {
		t.Fatal("resend should be limited")
	}
	for _, test := range []struct{ purpose, session string }{{"login", "first"}, {"register", "second"}} {
		if a.codes.verify(email, test.purpose, test.session, received, true) != ErrCode {
			t.Fatal("challenge binding lost")
		}
	}
	verify := func(code string) error { return a.codes.verify(email, "register", "first", code, true) }
	if verify(received) != nil || verify(received) != ErrCode {
		t.Fatal("challenge must work exactly once")
	}
	now = now.Add(time.Minute)
	if err := send(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if verify("invalid") != ErrCode {
			t.Fatal("accepted incorrect code")
		}
	}
	if verify(received) != ErrCode {
		t.Fatal("attempt limit ignored")
	}
	a.codes.active[email].attempts = 0
	a.codes.active[email].issued = time.Now().Add(-6 * time.Minute)
	if verify(received) != ErrCode {
		t.Fatal("accepted expired code")
	}
}

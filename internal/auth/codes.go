package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"math/big"
	"sync"
	"time"
)

var (
	ErrCode         = errors.New("invalid or expired verification code")
	ErrCooldown     = errors.New("verification requests limited")
	ErrDelivery     = errors.New("verification channel unavailable")
	ErrLinkPassword = errors.New("password required to verify existing contact")
)

type challenge struct {
	session, purpose string
	hash             [32]byte
	issued           time.Time
	attempts         int
	ready            bool
}

// codes holds short-lived challenges for the single-instance service.
type codes struct {
	mu      sync.Mutex
	active  map[string]*challenge
	deliver func(context.Context, string, string, string, string) error
}

// SendCode delivers a one-time challenge for the current browser and operation.
func (a *Accounts) SendCode(ctx context.Context, method, identifier, purpose, session string) error {
	if (method != "email" && method != "phone") || (purpose != "login" && purpose != "register") || session == "" {
		return ErrIdentifier
	}
	key, err := normalize(method, identifier)
	if err != nil {
		return err
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return ErrDelivery
	}
	code := fmt.Sprintf("%06d", n.Int64())
	item := &challenge{session: session, purpose: purpose, hash: sha256.Sum256([]byte(code)), issued: time.Now()}
	c := &a.codes
	c.mu.Lock()
	for k, entry := range c.active {
		if time.Since(entry.issued) >= 5*time.Minute {
			delete(c.active, k)
		}
	}
	if previous := c.active[key.String]; (previous != nil && time.Since(previous.issued) < time.Minute) || len(c.active) >= 4096 {
		c.mu.Unlock()
		return ErrCooldown
	}
	c.active[key.String] = item
	c.mu.Unlock()
	err = c.deliver(ctx, method, key.String, purpose, code)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		if c.active[key.String] == item {
			delete(c.active, key.String)
		}
		return ErrDelivery
	}
	item.ready = true
	return nil
}

func (c *codes) verify(key, purpose, session, code string, consume bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	item := c.active[key]
	if item == nil || !item.ready || time.Since(item.issued) >= 5*time.Minute || item.purpose != purpose || item.session != session || item.attempts >= 5 {
		return ErrCode
	}
	actual := sha256.Sum256([]byte(code))
	if subtle.ConstantTimeCompare(actual[:], item.hash[:]) != 1 {
		item.attempts++
		return ErrCode
	}
	if consume {
		item.ready = false
	}
	return nil
}

package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"time"

	"syncroom/internal/auth/accountdb"
)

// SendLimitError reports how long until the recipient has quota again.
type SendLimitError struct {
	RetryAfter time.Duration
}

func (e *SendLimitError) Error() string { return ErrCooldown.Error() }
func (e *SendLimitError) Unwrap() error { return ErrCooldown }

// nextSendTimes keeps at most ten timestamps, oldest first.
func nextSendTimes(times []int64, now time.Time) ([]int64, error) {
	for len(times) > 0 && times[0] <= now.Add(-24*time.Hour).UnixMilli() {
		times = times[1:]
	}
	var allowedAt int64
	for _, rule := range [...]struct {
		window time.Duration
		limit  int
	}{{time.Minute, 1}, {time.Hour, 5}, {24 * time.Hour, 10}} {
		if len(times) >= rule.limit {
			allowedAt = max(allowedAt, times[len(times)-rule.limit]+rule.window.Milliseconds())
		}
	}
	if wait := time.UnixMilli(allowedAt).Sub(now); wait > 0 {
		return nil, &SendLimitError{RetryAfter: wait}
	}
	return append(times, now.UnixMilli()), nil
}

type sendLimits struct {
	db *sql.DB
}

func (l sendLimits) reserve(ctx context.Context, recipient string) error {
	q := accountdb.New(l.db)
	if err := q.PruneVerificationLimits(ctx, time.Now().Add(-24*time.Hour).UnixMilli()); err != nil {
		return err
	}
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q = q.WithTx(tx)
	key := sha256.Sum256([]byte(recipient))
	if err := q.LockVerificationRecipient(ctx, key[:]); err != nil {
		return err
	}
	history, err := q.VerificationSendTimes(ctx, key[:])
	if err != nil {
		return err
	}
	var times []int64
	if err := json.Unmarshal(history, &times); err != nil {
		return err
	}
	now := time.Now()
	times, err = nextSendTimes(times, now)
	if err != nil {
		return err
	}
	history, err = json.Marshal(times)
	if err != nil {
		return err
	}
	if err := q.SaveVerificationSendTimes(ctx, accountdb.SaveVerificationSendTimesParams{
		RecipientHash: key[:], SentTimes: history, LastSentMs: now.UnixMilli(),
	}); err != nil {
		return err
	}
	return tx.Commit()
}

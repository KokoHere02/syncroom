package room

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"syncroom/internal/room/roomdb"
)

// settleExpiry runs under the room row lock. Re-read current grants here so a
// candidate found by the scanner cannot expire a concurrent renewal.
func settleExpiry(ctx context.Context, q *roomdb.Queries, ack *Ack, now int64) error {
	rows, err := q.DueGrants(ctx, roomdb.DueGrantsParams{RoomID: ack.RoomID, ExpiresAtMs: sql.NullInt64{Int64: now, Valid: true}})
	if err != nil {
		return err
	}
	for _, g := range rows {
		if err = q.DeleteGrant(ctx, roomdb.DeleteGrantParams{RoomID: g.RoomID, UserID: g.UserID, Capability: g.Capability}); err != nil {
			return err
		}
		change := permissionChange{target: g.UserID, action: "member.capability.expired", capability: g.Capability, before: Grant{g.GrantSeq, g.ExpiresAtMs.Int64}, effective: g.ExpiresAtMs.Int64}
		if err = change.record(ctx, q, ack, "member.capabilities.changed", nil, now); err != nil {
			return err
		}
	}
	return nil
}
func (s *Service) expireRoom(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	r, err := q.LockRoom(ctx, id)
	if err != nil {
		return err
	}
	if r.Status != "active" {
		return nil
	}
	ack := Ack{RoomID: id, Seq: r.LastSeq}
	if err = settleExpiry(ctx, q, &ack, time.Now().UnixMilli()); err != nil {
		return err
	}
	if err = tx.Commit(); err == nil && ack.Seq != r.LastSeq {
		s.live.notify(id)
		s.wakeVoice()
	}
	return err
}

// RunExpiry catches up on startup, then polls for elapsed grants until shutdown.
func (s *Service) RunExpiry(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		ids, err := s.q.DueRooms(ctx, sql.NullInt64{Int64: time.Now().UnixMilli(), Valid: true})
		if err == nil {
			for _, id := range ids {
				if err = s.expireRoom(ctx, id); err != nil {
					break
				}
			}
		}
		if err != nil && ctx.Err() == nil {
			slog.Error("expire room grants", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

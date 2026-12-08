package room

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"github.com/livekit/protocol/livekit"
	"google.golang.org/protobuf/proto"
	"syncroom/internal/room/roomdb"
)

func (s *Service) RunVoice(ctx context.Context) {
	if s.voice == nil {
		return
	}
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		ids, err := s.q.WorkingVoiceRooms(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Warn("scan voice rooms failed")
		}
		for _, id := range ids {
			if err = s.syncVoice(ctx, id); err != nil && ctx.Err() == nil {
				slog.Warn("voice sync pending", "room", id)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-s.voice.wake:
		}
	}
}

func (s *Service) voiceTransaction(ctx context.Context, id string, run func(*roomdb.Queries) error) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	if _, err = q.LockRoom(ctx, id); err != nil {
		return err
	}
	if err = run(q); err != nil {
		return err
	}
	return tx.Commit()
}

func microphonePermission(allowed bool) *livekit.ParticipantPermission {
	p := &livekit.ParticipantPermission{CanSubscribe: true, CanPublish: allowed}
	if allowed {
		p.CanPublishSources = []livekit.TrackSource{livekit.TrackSource_MICROPHONE}
	}
	return p
}

func (s *Service) syncVoice(ctx context.Context, id string) error {
	var state roomdb.RoomVoiceState
	var rows []roomdb.RoomVoiceSession
	err := s.voiceTransaction(ctx, id, func(q *roomdb.Queries) error {
		if err := refreshVoice(ctx, q, id, time.Now()); err != nil {
			return err
		}
		var err error
		state, err = q.VoiceState(ctx, id)
		if err != nil {
			return err
		}
		rows, err = q.VoiceSessions(ctx, id)
		return err
	})
	if err != nil {
		return err
	}
	for prev := state.ClosedEpoch; prev < state.Epoch-1; prev++ {
		name := voiceName(id, prev+1)
		admin, err := s.voice.admin(ctx, name, true)
		if err != nil {
			return err
		}
		if _, err = s.voice.api.DeleteRoom(admin, &livekit.DeleteRoomRequest{Room: name}); err != nil && !absentRTC(err) {
			// If room closure fails, still attempt to silence existing publishers.
			participants, e := s.voice.api.ListParticipants(admin, &livekit.ListParticipantsRequest{Room: name})
			if e == nil {
				for _, p := range participants.Participants {
					if p.Permission.GetCanPublish() {
						_, e = s.voice.api.UpdateParticipant(admin, &livekit.UpdateParticipantRequest{Room: name, Identity: p.Identity, Permission: microphonePermission(false)})
						if e != nil {
							break
						}
					}
				}
			}
			return err
		}
		if err = s.q.ConfirmClosedEpoch(ctx, roomdb.ConfirmClosedEpochParams{RoomID: id, Previous: prev, Retired: prev + 1}); err != nil {
			return err
		}
		s.live.notify(id)
	}
	if len(rows) == 0 {
		return nil
	}
	name := voiceName(id, state.Epoch)
	admin, err := s.voice.admin(ctx, name, false)
	if err != nil {
		return err
	}
	participants, err := s.voice.api.ListParticipants(admin, &livekit.ListParticipantsRequest{Room: name})
	if err != nil && !absentRTC(err) {
		return err
	}
	observed := make(map[string]*livekit.ParticipantInfo)
	for _, p := range participants.GetParticipants() {
		observed[p.Identity] = p
	}
	updates := make([]roomdb.ObserveVoiceParams, 0, len(rows))
	now := time.Now().UnixMilli()
	for _, row := range rows {
		p := observed[row.ID]
		delete(observed, row.ID)
		u := roomdb.ObserveVoiceParams{ID: row.ID, LastSeenMs: row.LastSeenMs}
		if p != nil && p.State == livekit.ParticipantInfo_ACTIVE {
			want := microphonePermission(row.Desired)
			if !proto.Equal(want, p.Permission) {
				p, err = s.voice.api.UpdateParticipant(admin, &livekit.UpdateParticipantRequest{Room: name, Identity: row.ID, Permission: want})
				if err != nil {
					return err
				}
			}
			u.Connected = true
			u.Applied = row.Desired && proto.Equal(p.Permission, want)
			u.LastSeenMs = now
			for _, track := range p.Tracks {
				if track.Source == livekit.TrackSource_MICROPHONE && !track.Muted {
					u.Speaking = true
				}
			}
		}
		updates = append(updates, u)
	}
	for identity := range observed {
		// A join may commit between the database snapshot and ListParticipants.
		valid, e := s.q.ActiveVoiceIdentity(ctx, roomdb.ActiveVoiceIdentityParams{RoomID: id, ID: identity})
		if e != nil {
			return e
		}
		if valid {
			continue
		}
		if _, err = s.voice.api.RemoveParticipant(admin, &livekit.RoomParticipantIdentity{Room: name, Identity: identity}); err != nil && !absentRTC(err) {
			return err
		}
	}
	changed := false
	err = s.voiceTransaction(ctx, id, func(q *roomdb.Queries) error {
		current, err := q.VoiceState(ctx, id)
		if err != nil {
			return err
		}
		if current.Epoch != state.Epoch {
			return nil
		}
		lost := false
		for i, u := range updates {
			row := rows[i]
			if !u.Connected && now-row.LastSeenMs > int64((2*time.Minute)/time.Millisecond) {
				valid, e := q.ActiveVoiceIdentity(ctx, roomdb.ActiveVoiceIdentityParams{RoomID: id, ID: row.ID})
				if e != nil {
					return e
				}
				if !valid {
					continue
				}
				if err = closeVoice(ctx, q, row); err != nil {
					return err
				}
				lost = true
				changed = true
				continue
			}
			if row.Connected != u.Connected || row.Applied != u.Applied || row.Speaking != u.Speaking {
				changed = true
			}
			if err = q.ObserveVoice(ctx, u); err != nil {
				return err
			}
		}
		if lost {
			return rotateVoice(ctx, q, id, now)
		}
		return nil
	})
	if err == nil && changed {
		s.live.notify(id)
	}
	return err
}

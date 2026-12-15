package room

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/livekit/protocol/livekit"
	"github.com/twitchtv/twirp"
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

func mediaPermission(audio, camera, screen bool) *livekit.ParticipantPermission {
	var sources []livekit.TrackSource
	if audio {
		sources = append(sources, livekit.TrackSource_MICROPHONE)
	}
	if camera {
		sources = append(sources, livekit.TrackSource_CAMERA)
	}
	if screen {
		sources = append(sources, livekit.TrackSource_SCREEN_SHARE)
	}
	return &livekit.ParticipantPermission{
		CanSubscribe:      true,
		CanPublish:        len(sources) > 0,
		CanPublishSources: sources,
	}
}

func alreadyExistsRTC(err error) bool {
	var e twirp.Error
	return errors.As(err, &e) && e.Code() == twirp.AlreadyExists
}

// Current rooms are created explicitly because self-hosted LiveKit runs with
// room.auto_create disabled. An existing room is already in the desired state.
func (s *Service) createVoiceRoom(ctx context.Context, id string, epoch int64) error {
	name := voiceName(id, epoch)
	admin, err := s.voice.admin(ctx, name, true)
	if err != nil {
		return err
	}
	request := &livekit.CreateRoomRequest{Name: name, EmptyTimeout: 3600}
	if _, err = s.voice.api.CreateRoom(admin, request); err != nil && !alreadyExistsRTC(err) {
		return err
	}
	if err = s.q.MarkVoiceRoomReady(ctx, roomdb.MarkVoiceRoomReadyParams{RoomID: id, Epoch: epoch}); err != nil {
		return err
	}
	s.live.notify(id)
	return nil
}

func sameNullString(a, b sql.NullString) bool {
	return a.Valid == b.Valid && a.String == b.String
}

type screenTransition struct {
	state    string
	trackSID sql.NullString
	reason   string
}

func screenShareAfterTransition(
	share roomdb.RoomScreenShare,
	transition screenTransition,
	now int64,
) roomdb.RoomScreenShare {
	share.Revision++
	share.State = transition.state
	share.TrackSid = transition.trackSID
	share.UpdatedAtMs = now
	share.EndReason = transition.reason
	return share
}

func screenStateAllowsPublish(state string) bool {
	return state == "starting" || state == "live" || state == "suspended"
}

func mediaSources(
	row roomdb.RoomVoiceSession,
	owner string,
	all map[string]grants,
	share roomdb.RoomScreenShare,
	hasShare bool,
	now int64,
) (bool, bool, bool) {
	rights := all[row.UserID]
	audio := row.Desired
	camera := row.UserID == owner || hasGrant(publishVideo, rights, now)
	screen := row.UserID == owner || hasGrant(publishScreen, rights, now)
	if !hasShare || share.SharerUserID != row.UserID || share.SharerSessionID != row.ID || !screenStateAllowsPublish(share.State) {
		screen = false
	}
	return audio, camera, screen
}

func screenTrack(participant *livekit.ParticipantInfo, share roomdb.RoomScreenShare) (sql.NullString, bool) {
	if participant == nil || participant.State != livekit.ParticipantInfo_ACTIVE {
		return sql.NullString{}, false
	}
	for _, track := range participant.Tracks {
		if track.Source == livekit.TrackSource_SCREEN_SHARE && track.Name == share.ShareID && !track.Muted {
			return sql.NullString{String: track.Sid, Valid: track.Sid != ""}, true
		}
	}
	return sql.NullString{}, false
}

func cameraTrack(participant *livekit.ParticipantInfo) (sql.NullString, bool) {
	if participant == nil || participant.State != livekit.ParticipantInfo_ACTIVE {
		return sql.NullString{}, false
	}
	for _, track := range participant.Tracks {
		if track.Source == livekit.TrackSource_CAMERA && !track.Muted {
			return sql.NullString{String: track.Sid, Valid: track.Sid != ""}, true
		}
	}
	return sql.NullString{}, false
}

func nextScreenTransition(
	share roomdb.RoomScreenShare,
	participant *livekit.ParticipantInfo,
	now int64,
) (screenTransition, bool) {
	sis, liveTrack := screenTrack(participant, share)
	switch share.State {
	case "starting":
		if liveTrack {
			return screenTransition{state: "live", trackSID: sis}, true
		}
		if participant == nil || participant.State != livekit.ParticipantInfo_ACTIVE {
			return screenTransition{state: "suspended", trackSID: sis, reason: "connection_lost"}, true
		}
		if now-share.UpdatedAtMs >= screenShareStartGrace {
			return screenTransition{state: "ended", reason: "start_failed"}, true
		}
	case "live":
		if liveTrack {
			if !sameNullString(share.TrackSid, sis) {
				return screenTransition{state: "live", trackSID: sis}, true
			}
			return screenTransition{}, false
		}
		return screenTransition{state: "suspended", reason: "track_lost"}, true
	case "stopping":
		if !liveTrack {
			return screenTransition{state: "ended", reason: share.EndReason}, true
		}
	case "suspended":
		if liveTrack {
			return screenTransition{state: "live", trackSID: sis}, true
		}
		if now-share.UpdatedAtMs >= screenShareGrace {
			return screenTransition{state: "ended", reason: "disconnected"}, true
		}
	}
	return screenTransition{}, false
}

var errVoiceSyncStale = errors.New("voice sync generation changed")

const voiceSyncAttempts = 3

func sameVoiceGeneration(a, b roomdb.RoomVoiceState) bool {
	return a.Epoch == b.Epoch && a.MediaRevision == b.MediaRevision
}

func updateParticipantFenced(
	ctx context.Context,
	expected roomdb.RoomVoiceState,
	latest func(context.Context) (roomdb.RoomVoiceState, error),
	update func(context.Context) (*livekit.ParticipantInfo, error),
) (*livekit.ParticipantInfo, bool, error) {
	before, err := latest(ctx)
	if err != nil {
		return nil, false, err
	}
	if !sameVoiceGeneration(before, expected) {
		return nil, true, nil
	}
	participant, err := update(ctx)
	if err != nil {
		return nil, false, err
	}
	after, err := latest(ctx)
	if err != nil {
		return nil, false, err
	}
	if !sameVoiceGeneration(after, expected) {
		return nil, true, nil
	}
	return participant, false, nil
}

func retryVoiceSync(
	ctx context.Context,
	attempts int,
	run func(context.Context) (bool, bool, error),
) (bool, error) {
	changed := false
	for attempt := 0; attempt < attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return changed, err
		}
		attemptChanged, stale, err := run(ctx)
		changed = changed || attemptChanged
		if err != nil {
			return changed, err
		}
		if !stale {
			return changed, nil
		}
	}
	return changed, errVoiceSyncStale
}

func (s *Service) syncVoice(ctx context.Context, id string) error {
	changed, err := retryVoiceSync(ctx, voiceSyncAttempts, func(ctx context.Context) (bool, bool, error) {
		return s.syncVoiceOnce(ctx, id)
	})
	if changed {
		s.live.notify(id)
	}
	return err
}

func (s *Service) syncVoiceOnce(ctx context.Context, id string) (bool, bool, error) {
	var state roomdb.RoomVoiceState
	var rows []roomdb.RoomVoiceSession
	var share roomdb.RoomScreenShare
	var hasShare bool
	var owner string
	var active bool
	var all map[string]grants
	changed := false
	err := s.voiceTransaction(ctx, id, func(q *roomdb.Queries) error {
		now := time.Now()
		endedShare, shareEnded, err := refreshVoice(ctx, q, id, now)
		if err != nil {
			return err
		}
		if shareEnded {
			if err = writeScreenShareEventLatest(ctx, q, id, endedShare, now.UnixMilli()); err != nil {
				return err
			}
			changed = true
		}
		r, err := q.GetRoom(ctx, id)
		if err != nil {
			return err
		}
		active, owner = r.Status == "active", r.OwnerID
		state, err = q.VoiceState(ctx, id)
		if err != nil {
			return err
		}
		rows, err = q.VoiceSessions(ctx, id)
		if err != nil {
			return err
		}
		capabilities, err := q.RoomCapabilities(ctx, id)
		if err != nil {
			return err
		}
		all = map[string]grants{}
		for _, capability := range capabilities {
			if all[capability.UserID] == nil {
				all[capability.UserID] = grants{}
			}
			all[capability.UserID][capability.Capability] = Grant{capability.GrantSeq, capability.ExpiresAtMs.Int64}
		}
		share, err = q.ScreenShare(ctx, id)
		switch {
		case err == nil:
			hasShare = true
		case errors.Is(err, sql.ErrNoRows):
			err = nil
		default:
			return err
		}
		if hasShare && share.State != "ended" && len(rows) == 0 {
			endedShare, shareEnded, err = endScreenShareForRoom(ctx, q, id, "disconnected", now.UnixMilli())
			if err != nil {
				return err
			}
			if shareEnded {
				if err = writeScreenShareEventLatest(ctx, q, id, endedShare, now.UnixMilli()); err != nil {
					return err
				}
				share, changed = endedShare, true
				if state, err = q.VoiceState(ctx, id); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return changed, false, err
	}
	if active && len(rows) > 0 && state.ReadyEpoch < state.Epoch {
		if err = s.createVoiceRoom(ctx, id, state.Epoch); err != nil {
			return changed, false, err
		}
	}
	for prev := state.ClosedEpoch; prev < state.Epoch-1; prev++ {
		name := voiceName(id, prev+1)
		admin, err := s.voice.admin(ctx, name, true)
		if err != nil {
			return changed, false, err
		}
		if _, err = s.voice.api.DeleteRoom(admin, &livekit.DeleteRoomRequest{Room: name}); err != nil && !absentRTC(err) {
			participants, e := s.voice.api.ListParticipants(admin, &livekit.ListParticipantsRequest{Room: name})
			if e == nil {
				for _, p := range participants.Participants {
					if p.Permission.GetCanPublish() {
						_, stale, updateErr := updateParticipantFenced(
							ctx,
							state,
							func(ctx context.Context) (roomdb.RoomVoiceState, error) {
								return s.q.VoiceState(ctx, id)
							},
							func(ctx context.Context) (*livekit.ParticipantInfo, error) {
								return s.voice.api.UpdateParticipant(admin, &livekit.UpdateParticipantRequest{
									Room: name, Identity: p.Identity, Permission: mediaPermission(false, false, false),
								})
							},
						)
						if updateErr != nil {
							e = updateErr
							break
						}
						if stale {
							return changed, true, nil
						}
					}
				}
			}
			return changed, false, err
		}
		if err = s.q.ConfirmClosedEpoch(ctx, roomdb.ConfirmClosedEpochParams{RoomID: id, Previous: prev, Retired: prev + 1}); err != nil {
			return changed, false, err
		}
		s.live.notify(id)
	}
	if !active {
		return changed, false, nil
	}
	name := voiceName(id, state.Epoch)
	admin, err := s.voice.admin(ctx, name, false)
	if err != nil {
		return changed, false, err
	}
	participants, err := s.voice.api.ListParticipants(admin, &livekit.ListParticipantsRequest{Room: name})
	if absentRTC(err) {
		if err = s.q.MarkVoiceRoomNotReady(ctx, roomdb.MarkVoiceRoomNotReadyParams{RoomID: id, Epoch: state.Epoch}); err != nil {
			return changed, false, err
		}
		s.live.notify(id)
		if len(rows) > 0 {
			return changed, false, s.createVoiceRoom(ctx, id, state.Epoch)
		}
		return changed, false, nil
	}
	if err != nil {
		return changed, false, err
	}
	now := time.Now().UnixMilli()
	observed := make(map[string]*livekit.ParticipantInfo)
	for _, p := range participants.GetParticipants() {
		observed[p.Identity] = p
	}
	current := make(map[string]*livekit.ParticipantInfo, len(observed))
	for identity, participant := range observed {
		current[identity] = participant
	}
	updates := make([]roomdb.ObserveVoiceParams, 0, len(rows))
	for _, row := range rows {
		p := observed[row.ID]
		delete(observed, row.ID)
		u := roomdb.ObserveVoiceParams{ID: row.ID, LastSeenMs: row.LastSeenMs}
		if p != nil && p.State == livekit.ParticipantInfo_ACTIVE {
			audio, camera, screen := mediaSources(row, owner, all, share, hasShare, now)
			want := mediaPermission(audio, camera, screen)
			if !proto.Equal(want, p.Permission) {
				updated, stale, e := updateParticipantFenced(
					ctx,
					state,
					func(ctx context.Context) (roomdb.RoomVoiceState, error) {
						return s.q.VoiceState(ctx, id)
					},
					func(ctx context.Context) (*livekit.ParticipantInfo, error) {
						return s.voice.api.UpdateParticipant(admin, &livekit.UpdateParticipantRequest{
							Room: name, Identity: row.ID, Permission: want,
						})
					},
				)
				if e != nil {
					return changed, false, e
				}
				if stale {
					return changed, true, nil
				}
				p = updated
				current[row.ID] = p
			}
			u.Connected = true
			u.Applied = proto.Equal(p.Permission, want)
			u.LastSeenMs = now
			for _, track := range p.Tracks {
				if track.Source == livekit.TrackSource_MICROPHONE && !track.Muted {
					u.Speaking = true
				}
			}
			u.CameraTrackSid, u.CameraOn = cameraTrack(p)
			if hasShare && share.SharerSessionID == row.ID {
				u.ScreenTrackSid, u.ScreenSharing = screenTrack(p, share)
			}
		}
		updates = append(updates, u)
	}
	for identity := range observed {
		valid, e := s.q.ActiveVoiceIdentity(ctx, roomdb.ActiveVoiceIdentityParams{RoomID: id, ID: identity})
		if e != nil {
			return changed, false, e
		}
		if valid {
			continue
		}
		if _, err = s.voice.api.RemoveParticipant(admin, &livekit.RoomParticipantIdentity{Room: name, Identity: identity}); err != nil && !absentRTC(err) {
			return changed, false, err
		}
	}

	transition := screenTransition{}
	transitionNeeded := false
	if hasShare && share.State != "ended" {
		transition, transitionNeeded = nextScreenTransition(share, current[share.SharerSessionID], now)
	}
	stale := false
	err = s.voiceTransaction(ctx, id, func(q *roomdb.Queries) error {
		latest, err := q.VoiceState(ctx, id)
		if err != nil {
			return err
		}
		if !sameVoiceGeneration(latest, state) {
			stale = true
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
				endedShare, shareEnded, e := closeVoice(ctx, q, row, "disconnected", now)
				if e != nil {
					return e
				}
				if shareEnded {
					if err = writeScreenShareEventLatest(ctx, q, id, endedShare, now); err != nil {
						return err
					}
					changed = true
				}
				lost = true
				changed = true
				continue
			}
			if row.Connected != u.Connected || row.Applied != u.Applied || row.Speaking != u.Speaking ||
				row.CameraOn != u.CameraOn || !sameNullString(row.CameraTrackSid, u.CameraTrackSid) ||
				row.ScreenSharing != u.ScreenSharing || !sameNullString(row.ScreenTrackSid, u.ScreenTrackSid) {
				changed = true
			}
			if err = q.ObserveVoice(ctx, u); err != nil {
				return err
			}
		}
		if lost {
			endedShare, shareEnded, e := rotateVoice(ctx, q, id, now)
			if e != nil {
				return e
			}
			if shareEnded {
				if err = writeScreenShareEventLatest(ctx, q, id, endedShare, now); err != nil {
					return err
				}
				changed = true
			}
		}
		if transitionNeeded {
			count, err := q.TransitionScreenShare(ctx, roomdb.TransitionScreenShareParams{
				State: transition.state, TrackSid: transition.trackSID, UpdatedAtMs: now,
				EndReason: transition.reason, RoomID: id, ShareID: share.ShareID, Revision: share.Revision,
			})
			if err != nil {
				return err
			}
			if count > 0 {
				changed = true
				if err = q.BumpVoiceMediaRevision(ctx, id); err != nil {
					return err
				}
				next := screenShareAfterTransition(share, transition, now)
				if err = writeScreenShareEventLatest(ctx, q, id, next, now); err != nil {
					return err
				}
			}
		}
		return nil
	})
	return changed, stale, err
}

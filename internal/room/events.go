package room

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"syncroom/internal/room/roomdb"
)

type Event struct {
	Annotation         json.RawMessage `json:"annotation,omitempty"`
	PlaybackResourceID string          `json:"playback_resource_id,omitempty"`
	Epoch              int64           `json:"media_epoch,omitempty"`
	Message            json.RawMessage `json:"message,omitempty"`
	Type               string          `json:"type"`
	Seq                int64           `json:"seq"`
	Payload            json.RawMessage `json:"payload"`
}

// Events returns a bounded continuous range. A nil range requests a full snapshot.
func (s *Service) Events(ctx context.Context, id string, after, through int64) ([]Event, error) {
	if after <= 0 || after >= through || through-after > 128 {
		return nil, nil
	}
	rows, err := s.q.EventsAfter(ctx, roomdb.EventsAfterParams{RoomID: id, AfterSeq: after, ThroughSeq: through})
	if err != nil {
		return nil, err
	}
	if int64(len(rows)) != through-after {
		return nil, nil
	}
	events := make([]Event, 0, len(rows))
	for i, r := range rows {
		if r.Seq != after+int64(i)+1 {
			return nil, nil
		}
		events = append(events, Event{Type: r.EventType, Seq: r.Seq, Payload: r.Payload})
	}
	messages, err := s.q.EventMessages(ctx, roomdb.EventMessagesParams{RoomID: id, AfterSeq: after, ThroughSeq: through})
	if err != nil {
		return nil, err
	}
	for _, m := range messages {
		events[m.Seq-after-1].Message = m.Message
	}
	return events, nil
}

// LiveEvents attaches drawings only for the viewing member's current playback generation.
func (s *Service) LiveEvents(ctx context.Context, viewer string, after int64, snap Snapshot) ([]Event, error) {
	events, err := s.Events(ctx, snap.ID, after, snap.Seq)
	if err != nil || !snap.Self.Watch || !slices.ContainsFunc(events, func(e Event) bool { return e.Type == "annotation.changed" }) {
		return events, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	member, err := q.Membership(ctx, roomdb.MembershipParams{RoomID: snap.ID, UserID: viewer})
	if err != nil {
		return nil, err
	}
	if member.Status != "active" || member.MembershipVersion != snap.Self.Version {
		return nil, ErrMembership
	}
	r, err := q.GetRoom(ctx, snap.ID)
	if err != nil {
		return nil, err
	}
	if r.MediaEpoch != snap.MediaEpoch || r.PlaybackResourceID != snap.PlaybackResourceID {
		return events, nil
	}
	_, err = q.Watchable(ctx, roomdb.WatchableParams{Viewer: viewer, RoomID: r.ID, ResourceID: r.PlaybackResourceID})
	if errors.Is(err, sql.ErrNoRows) {
		return events, nil
	}
	if err != nil {
		return nil, err
	}
	rows, err := q.LiveAnnotations(ctx, roomdb.LiveAnnotationsParams{RoomID: r.ID, PlaybackResourceID: r.PlaybackResourceID, AfterSeq: after, ThroughSeq: snap.Seq})
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		e := &events[row.Seq-after-1]
		e.Annotation = row.Annotation
		e.PlaybackResourceID = r.PlaybackResourceID
		e.Epoch = r.MediaEpoch
	}
	return events, tx.Commit()
}
func (s *Service) MediaChanged(ctx context.Context, asset string) error {
	ids, err := s.q.RoomsUsingAsset(ctx, asset)
	if err != nil {
		return err
	}
	for _, id := range ids {
		s.live.notify(id)
	}
	return nil
}

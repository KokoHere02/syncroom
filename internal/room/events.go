package room

import (
	"context"
	"encoding/json"
	"syncroom/internal/room/roomdb"
)

type Event struct {
	Message json.RawMessage `json:"message,omitempty"`
	Type    string          `json:"type"`
	Seq     int64           `json:"seq"`
	Payload json.RawMessage `json:"payload"`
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

package catalog

import (
	"context"
	"syncroom/internal/catalog/catalogdb"
)

type RoomGrant struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (s *Service) GrantTarget(ctx context.Context, actor, asset, id string) (RoomGrant, error) {
	row, err := s.q.FindGrantRoom(ctx, catalogdb.FindGrantRoomParams{ID: id, ID_2: asset, OwnerID: actor})
	return RoomGrant{row.ID, row.Name}, err
}

func (s *Service) RoomPlayback(ctx context.Context, actor, roomID, resource string, personal bool) (string, error) {
	key, err := s.q.RoomPlaybackKey(ctx, catalogdb.RoomPlaybackKeyParams{Viewer: actor, RoomID: roomID, ResourceID: resource, Personal: personal})
	if err != nil {
		return "", err
	}
	return s.store.ReadURL(ctx, key)
}

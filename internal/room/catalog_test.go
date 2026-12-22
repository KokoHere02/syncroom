package room

import (
	"errors"
	"testing"

	"syncroom/internal/mediacatalog"
	"syncroom/internal/room/roomdb"
)

func TestSwitchCatalogLinePreservesTimeline(t *testing.T) {
	room := roomStateForCatalog(30000, 1.5, true, 1000, 1)
	playback := switchCatalogLine(room, 120000, "next-resource", 90000, 6000)
	if playback.PlaybackResourceID != "next-resource" || playback.Epoch != 2 ||
		playback.PositionMS != 37500 || playback.DurationMS != 90000 ||
		playback.Rate != 1.5 || !playback.Playing || playback.AnchorMS != 6000 {
		t.Fatalf("playback = %+v", playback)
	}

	shorter := switchCatalogLine(room, 120000, "short-resource", 90000, 60000)
	if shorter.PositionMS != 90000 || shorter.Playing || shorter.Rate != 1.5 {
		t.Fatalf("shorter playback = %+v", shorter)
	}

	paused := switchCatalogLine(roomStateForCatalog(30000, 1.25, false, 1000, 1), 120000, "next", 0, 2000)
	if paused.PositionMS != 0 || paused.Playing || paused.Rate != 1.25 || paused.DurationMS != 0 {
		t.Fatalf("paused playback = %+v", paused)
	}
}

func TestCatalogCreateRejectsMixedSourceModes(t *testing.T) {
	service := New(nil, 3, [32]byte{})
	actor := newID()
	selection := &mediacatalog.Selection{
		Provider:     mediacatalog.ProviderCMS,
		CollectionID: newID(),
		ItemKey:      newID() + ":9200:0",
		LineKey:      "主线",
	}
	base := Command{
		ID: newID(),
		Settings: Settings{
			Name: "咒术回战", Capacity: 4, JoinPolicy: "invite_only",
		},
		CatalogSelection: selection,
	}
	cases := []Command{
		func() Command { c := base; c.ID = newID(); c.PlaybackResourceID = newID(); return c }(),
		func() Command { c := base; c.ID = newID(); c.MediaVersionID = newID(); return c }(),
		func() Command { c := base; c.ID = newID(); c.AssetRevision = 1; return c }(),
		func() Command {
			c := base
			c.ID = newID()
			c.Peer = &PeerSource{Title: "local.mp4", Size: 10, Duration: 1000, Hash: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}
			return c
		}(),
	}
	for index, command := range cases {
		if _, err := service.Create(t.Context(), actor, command); !errors.Is(err, ErrInput) {
			t.Fatalf("case %d: err = %v", index, err)
		}
	}
}

func TestCatalogCreateAcceptsDirectorySelection(t *testing.T) {
	service := New(nil, 3, [32]byte{})
	actor := newID()
	selection := mediacatalog.Selection{
		Provider:     mediacatalog.ProviderCMS,
		CollectionID: newID(),
		ItemKey:      newID() + ":9200:0",
		LineKey:      "主线",
	}
	_, err := service.Create(t.Context(), actor, Command{
		ID:               newID(),
		Settings:         Settings{Name: "咒术回战", Capacity: 4, JoinPolicy: "invite_only"},
		CatalogSelection: &selection,
	})
	var fault *Fault
	if !errors.As(err, &fault) || fault.Code != "MEDIA_CATALOG_UNAVAILABLE" {
		t.Fatalf("err = %v", err)
	}
}

func roomStateForCatalog(position int64, rate float64, playing bool, anchor, epoch int64) roomdb.Room {
	return roomdb.Room{
		AnchorServerMs: anchor,
		PlaybackRate:   rate,
		Playing:        playing,
		PositionMs:     position,
		MediaEpoch:     epoch,
	}
}

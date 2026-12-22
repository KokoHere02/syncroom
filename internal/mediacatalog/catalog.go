package mediacatalog

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"
)

const (
	ProviderCMS      = "cms"
	ProviderLearning = "learning"
)

var ErrInvalidSelection = errors.New("invalid playback catalog selection")

// Selection identifies one item and line inside a provider collection.
// CollectionID is the CMS work ID or the learning course ID.
type Selection struct {
	Provider     string `json:"provider"`
	CollectionID string `json:"collection_id"`
	ItemKey      string `json:"item_key"`
	LineKey      string `json:"line_key"`
}

func (s Selection) Normalized() Selection {
	return Selection{
		Provider:     strings.ToLower(strings.TrimSpace(s.Provider)),
		CollectionID: strings.TrimSpace(s.CollectionID),
		ItemKey:      strings.TrimSpace(s.ItemKey),
		LineKey:      strings.TrimSpace(s.LineKey),
	}
}

func (s Selection) Validate() error {
	s = s.Normalized()
	if s.Provider != ProviderCMS && s.Provider != ProviderLearning {
		return ErrInvalidSelection
	}
	if s.CollectionID == "" || s.ItemKey == "" || s.LineKey == "" {
		return ErrInvalidSelection
	}
	if utf8.RuneCountInString(s.CollectionID) > 64 ||
		utf8.RuneCountInString(s.ItemKey) > 191 ||
		utf8.RuneCountInString(s.LineKey) > 64 ||
		strings.ContainsAny(s.CollectionID, "\r\n\x00") ||
		strings.ContainsAny(s.ItemKey, "\r\n\x00") ||
		strings.ContainsAny(s.LineKey, "\r\n\x00") {
		return ErrInvalidSelection
	}
	return nil
}

// Metadata is the safe, display-oriented origin of a playback resource.
type Metadata struct {
	Provider        string `json:"provider"`
	CollectionID    string `json:"collection_id"`
	CollectionTitle string `json:"collection_title"`
	ItemKey         string `json:"item_key"`
	ItemTitle       string `json:"item_title"`
	LineKey         string `json:"line_key"`
	LineTitle       string `json:"line_title"`
}

func (m Metadata) Selection() Selection {
	return Selection{Provider: m.Provider, CollectionID: m.CollectionID, ItemKey: m.ItemKey, LineKey: m.LineKey}
}

type Resolution struct {
	PlaybackResourceID string
	DurationMS         int64
	Selection          Metadata
}

type Resolver interface {
	ResolveCatalogSelection(ctx context.Context, actor string, selection Selection) (Resolution, error)
}

// Fault lets the room service preserve playback validation errors without
// importing the playback package.
type Fault interface {
	CatalogFault() (code, message string, status int)
}

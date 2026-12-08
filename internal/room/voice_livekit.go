package room

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/livekit/protocol/auth"
	"github.com/livekit/protocol/livekit"
	"github.com/livekit/protocol/webhook"
	"github.com/twitchtv/twirp"
)

type voiceMedia struct {
	url, key, secret string
	api              livekit.RoomService
	wake             chan struct{}
	webhookMu        sync.Mutex
	deliveries       map[string]time.Time
}

func (s *Service) ConfigureVoice(endpoint, internal, key, secret string) error {
	if endpoint == "" && internal == "" && key == "" && secret == "" {
		return nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "ws" && u.Scheme != "wss") || key == "" || secret == "" {
		return errors.New("invalid LiveKit endpoint or credentials")
	}
	if u.Scheme == "ws" {
		u.Scheme = "http"
	} else {
		u.Scheme = "https"
	}
	if internal != "" {
		u, err = url.Parse(internal)
		if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return errors.New("invalid LIVEKIT_INTERNAL_URL")
		}
	}
	s.voice = &voiceMedia{url: endpoint, key: key, secret: secret, api: livekit.NewRoomServiceProtobufClient(u.String(), &http.Client{Timeout: 4 * time.Second}), wake: make(chan struct{}, 1), deliveries: map[string]time.Time{}}
	return nil
}

func voiceName(id string, epoch int64) string { return fmt.Sprintf("syncroom-%s-%d", id, epoch) }

func (v *voiceMedia) token(name, identity string) (string, error) {
	grant := &auth.VideoGrant{Room: name, RoomJoin: true}
	grant.SetCanSubscribe(true)
	grant.SetCanPublish(false)
	grant.SetCanPublishData(false)
	return auth.NewAccessToken(v.key, v.secret).SetIdentity(identity).SetVideoGrant(grant).SetValidFor(2 * time.Minute).ToJWT()
}

func (v *voiceMedia) admin(ctx context.Context, name string, create bool) (context.Context, error) {
	token, err := auth.NewAccessToken(v.key, v.secret).SetVideoGrant(&auth.VideoGrant{Room: name, RoomAdmin: true, RoomCreate: create}).SetValidFor(time.Minute).ToJWT()
	if err != nil {
		return ctx, err
	}
	return twirp.WithHTTPRequestHeaders(ctx, http.Header{"Authorization": {"Bearer " + token}})
}

func absentRTC(err error) bool {
	var e twirp.Error
	return errors.As(err, &e) && e.Code() == twirp.NotFound
}

func (s *Service) VoiceWebhook(w http.ResponseWriter, r *http.Request) {
	if s.voice == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	event, err := webhook.ReceiveWebhookEvent(r, auth.NewSimpleKeyProvider(s.voice.key, s.voice.secret))
	if err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	// Only wake reconciliation. A delayed callback never applies stale track state.
	if s.voice.newDelivery(event.Id, time.Now()) {
		s.wakeVoice()
	}
	w.WriteHeader(http.StatusNoContent)
}

func (v *voiceMedia) newDelivery(id string, now time.Time) bool {
	v.webhookMu.Lock()
	defer v.webhookMu.Unlock()
	if until, ok := v.deliveries[id]; ok && until.After(now) {
		return false
	}
	if len(v.deliveries) >= 2048 {
		for key, until := range v.deliveries {
			if !until.After(now) {
				delete(v.deliveries, key)
			}
		}
	}
	if len(v.deliveries) < 2048 {
		v.deliveries[id] = now.Add(5 * time.Minute)
	}
	return true
}

func (s *Service) wakeVoice() {
	if s.voice != nil {
		select {
		case s.voice.wake <- struct{}{}:
		default:
		}
	}
}

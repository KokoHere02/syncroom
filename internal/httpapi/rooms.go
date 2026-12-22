package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-sql-driver/mysql"
	"github.com/gorilla/websocket"
	"syncroom/internal/catalog"
	"syncroom/internal/room"
)

func roomFault(err error) *room.Fault {
	var fault *room.Fault
	if errors.As(err, &fault) {
		return fault
	}
	if errors.Is(err, sql.ErrNoRows) {
		return &room.Fault{Code: "NOT_FOUND", Message: "房间或邀请不可用", Status: 404}
	}
	fields := []any{"error_type", fmt.Sprintf("%T", err)}
	var dbErr *mysql.MySQLError
	if errors.As(err, &dbErr) {
		fields = append(fields, "mysql_code", dbErr.Number)
	}
	slog.Error("room service failed", fields...)
	return &room.Fault{Code: "ROOM_UNAVAILABLE", Message: "房间服务暂时不可用，请重试", Status: 503}
}
func roomResult(w http.ResponseWriter, value any, err error) {
	if err != nil {
		f := roomFault(err)
		sendJSON(w, f.Status, map[string]string{"code": f.Code, "message": f.Message})
		return
	}
	sendJSON(w, 200, value)
}
func (a accountEndpoints) roomRoutes(r chi.Router) {
	type handler func(*http.Request, string, room.Command) (any, error)
	handle := func(write, public bool, fn handler) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if a.rooms == nil {
				sendError(w, 503, "房间服务尚未连接数据库")
				return
			}
			actor := ""
			if !public || a.sessions.GetString(r.Context(), "user_id") != "" {
				user, ok := a.identity(w, r)
				if !ok {
					return
				}
				actor = user.ID
			}
			var cmd room.Command
			if write && !readJSON(w, r, &cmd) {
				return
			}
			value, err := fn(r, actor, cmd)
			roomResult(w, value, err)
		}
	}
	r.Get("/me/rooms", handle(false, false, func(r *http.Request, actor string, _ room.Command) (any, error) {
		q := r.URL.Query()
		asset := q.Get("asset_id")
		if asset != "" {
			if a.media == nil {
				return nil, room.ErrWatch
			}
			if _, err := a.media.Detail(r.Context(), catalog.Viewer{ID: actor}, asset, false); err != nil {
				return nil, err
			}
		}
		return a.rooms.List(r.Context(), actor, q.Get("scope"), q.Get("cursor"), asset)
	}))
	r.Get("/rooms/{id}/snapshot", handle(false, false, func(r *http.Request, actor string, _ room.Command) (any, error) {
		return a.rooms.Snapshot(r.Context(), chi.URLParam(r, "id"), actor)
	}))
	r.Get("/rooms/{id}/annotations", handle(false, false, func(r *http.Request, actor string, _ room.Command) (any, error) {
		return a.rooms.Annotations(r.Context(), chi.URLParam(r, "id"), actor, r.URL.Query())
	}))
	r.Get("/rooms/{id}/messages", handle(false, false, func(r *http.Request, actor string, _ room.Command) (any, error) {
		return a.rooms.Discussion(r.Context(), chi.URLParam(r, "id"), actor, r.URL.Query().Get("before_seq"), r.URL.Query().Get("after_seq"), r.URL.Query().Get("questions"), r.URL.Query().Get("around_seq"))
	}))
	r.Get("/rooms/{id}/permission-changes", handle(false, false, func(r *http.Request, actor string, _ room.Command) (any, error) {
		return a.rooms.History(r.Context(), chi.URLParam(r, "id"), actor, r.URL.Query().Get("before"))
	}))
	r.Get("/rooms/{id}/commands/{command}", handle(false, false, func(r *http.Request, actor string, _ room.Command) (any, error) {
		return a.rooms.ExitReceipt(r.Context(), chi.URLParam(r, "id"), actor, chi.URLParam(r, "command"))
	}))
	r.Get("/rooms/{id}/invites", handle(false, false, func(r *http.Request, actor string, _ room.Command) (any, error) {
		return a.rooms.Invites(r.Context(), chi.URLParam(r, "id"), actor)
	}))
	r.Get("/invites/{token}", handle(false, true, func(r *http.Request, actor string, _ room.Command) (any, error) {
		return a.rooms.Preview(r.Context(), chi.URLParam(r, "token"), actor)
	}))
	w := r.With(a.checkCSRF)
	w.Post("/rooms/{id}/voice/join", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		handle(true, false, func(r *http.Request, actor string, c room.Command) (any, error) {
			return a.rooms.JoinVoice(r.Context(), chi.URLParam(r, "id"), actor, a.sessions.GetString(r.Context(), "device_id"), c)
		})(w, r)
	})
	w.Post("/rooms/{id}/voice/leave", handle(true, false, func(r *http.Request, actor string, c room.Command) (any, error) {
		return struct{}{}, a.rooms.LeaveVoice(r.Context(), chi.URLParam(r, "id"), actor, a.sessions.GetString(r.Context(), "device_id"), c.VoiceSession)
	}))
	w.Post("/rooms", handle(true, false, func(r *http.Request, actor string, c room.Command) (any, error) {
		c.Type = "room.create"
		return a.rooms.Create(r.Context(), actor, c)
	}))
	w.Post("/invites/{token}/accept", handle(true, false, func(r *http.Request, actor string, c room.Command) (any, error) {
		return a.rooms.Accept(r.Context(), actor, chi.URLParam(r, "token"), c)
	}))
	w.Post("/rooms/{id}/invite-rules", handle(true, false, func(r *http.Request, actor string, c room.Command) (any, error) {
		c.Type = "invite.rules.update"
		return a.rooms.Apply(r.Context(), chi.URLParam(r, "id"), actor, c)
	}))
	w.Post("/rooms/{id}/invites", handle(true, false, func(r *http.Request, actor string, c room.Command) (any, error) {
		c.Type = "invite.create"
		return a.rooms.Apply(r.Context(), chi.URLParam(r, "id"), actor, c)
	}))
	w.Post("/rooms/{id}/invites/{invite}/revoke", handle(true, false, func(r *http.Request, actor string, c room.Command) (any, error) {
		c.Type = "invite.revoke"
		c.InviteID = chi.URLParam(r, "invite")
		return a.rooms.Apply(r.Context(), chi.URLParam(r, "id"), actor, c)
	}))
	w.Post("/rooms/{id}/invites/{invite}/replace", handle(true, false, func(r *http.Request, actor string, c room.Command) (any, error) {
		c.Type = "invite.replace"
		c.InviteID = chi.URLParam(r, "invite")
		return a.rooms.Apply(r.Context(), chi.URLParam(r, "id"), actor, c)
	}))
}

func (a accountEndpoints) socketUser(ctx context.Context, token string) (string, error) {
	session, err := a.sessions.Load(ctx, token)
	if err != nil {
		return "", err
	}
	id := a.sessions.GetString(session, "user_id")
	if id == "" || !a.sessions.Deadline(session).After(time.Now()) {
		return "", room.ErrDenied
	}
	u, err := a.accounts.DeviceIdentity(ctx, id, a.sessions.GetString(session, "device_id"), a.sessions.GetInt64(session, "auth_version"))
	return u.ID, err
}
func (a accountEndpoints) roomSocket(w http.ResponseWriter, r *http.Request) {
	if a.rooms == nil || a.sessions == nil {
		sendError(w, 503, "房间服务暂不可用")
		return
	}
	cookie, err := r.Cookie(a.sessions.Cookie.Name)
	if err != nil {
		sendError(w, 401, "请先登录")
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	actor, err := a.socketUser(ctx, cookie.Value)
	if err != nil {
		sendError(w, 401, "请重新登录")
		return
	}
	loaded, err := a.sessions.Load(ctx, cookie.Value)
	if err != nil {
		SessionError(w, r, err)
		return
	}
	unregister := a.security.subscribe(actor, a.sessions.GetString(loaded, "device_id"), cancel)
	defer unregister()
	if _, err = a.socketUser(ctx, cookie.Value); err != nil {
		sendError(w, 401, "请重新登录")
		return
	}
	id := chi.URLParam(r, "id")
	snap, err := a.rooms.Snapshot(ctx, id, actor)
	if err != nil {
		roomResult(w, nil, err)
		return
	}
	if snap.Status == "ended" {
		roomResult(w, nil, room.ErrClosed)
		return
	}
	upgrader := websocket.Upgrader{HandshakeTimeout: 5 * time.Second, CheckOrigin: func(r *http.Request) bool {
		origin, err := url.Parse(r.Header.Get("Origin"))
		return err == nil && (origin.Scheme == "https" || origin.Scheme == "http") && origin.Host == r.Host
	}}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	var writeMu sync.Mutex
	updates, leave := a.rooms.Subscribe(id, actor)
	defer leave()
	peer := a.rooms.PeerSocket(id, actor)
	defer peer.Close()
	peer.Update(snap)
	previews, unsubscribe := a.rooms.SubscribePreviews(id)
	defer unsubscribe()
	var lastPreview, lastCancel time.Time
	type clientFrame struct {
		room.Command
		To         string  `json:"to"`
		SDP        string  `json:"sdp"`
		Attempt    string  `json:"attempt"`
		Gesture    string  `json:"gesture_id"`
		Frame      int64   `json:"frame"`
		LastSeq    int64   `json:"last_seq"`
		ClientMS   float64 `json:"client_ms"`
		receivedMS int64
	}
	incoming := make(chan clientFrame, 8)
	done := make(chan struct{})
	conn.SetReadLimit(32768)
	conn.SetReadDeadline(time.Now().Add(45 * time.Second))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(45 * time.Second)) })
	go func() {
		defer close(done)
		for {
			var c clientFrame
			kind, data, err := conn.ReadMessage()
			if err != nil || kind != websocket.TextMessage || json.Unmarshal(data, &c) != nil || (len(data) > 8192 && c.Type != "peer.offer" && c.Type != "peer.answer") {
				return
			}
			c.receivedMS = time.Now().UnixMilli()
			select {
			case incoming <- c:
			case <-ctx.Done():
				return
			default:
				return
			}
		}
	}()
	defer func() { cancel(); conn.Close(); <-done }()
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	write := func(v any) bool {
		writeMu.Lock()
		defer writeMu.Unlock()
		conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		return conn.WriteJSON(v) == nil
	}
	watermark, _ := strconv.ParseInt(r.URL.Query().Get("last_seq"), 10, 64)
	refresh := func() bool {
		user, err := a.socketUser(ctx, cookie.Value)
		if err != nil || user != actor {
			return false
		}
		s, err := a.rooms.Snapshot(ctx, id, actor)
		if err == nil && s.Self.Version != snap.Self.Version {
			err = room.ErrMembership
		}
		if err != nil {
			var fault *room.Fault
			if errors.As(err, &fault) {
				write(map[string]string{"type": "membership.ended", "message": fault.Message})
			}
			return false
		}
		events, err := a.rooms.LiveEvents(ctx, actor, watermark, s)
		if err != nil {
			return false
		}
		for _, event := range events {
			if event.Type == "playback.changed" || event.Type == "room.media.changed" {
				// Historical media may have different visibility. Only expose the current anchor.
				event.Payload = nil
				if s.Playback != nil && event.Seq == s.Seq {
					event.Payload, err = json.Marshal(s.Playback)
					if err != nil {
						return false
					}
				}
			}
			if !write(event) {
				return false
			}
		}
		peer.Update(s)
		watermark = s.Seq
		return write(map[string]any{"type": "snapshot", "snapshot": s}) && s.Status == "active"
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case signal := <-peer.Signals():
			if signal.Epoch == 0 {
				continue
			}
			if signal.Type == "peer.join" || signal.Type == "peer.offer" {
				user, e := a.socketUser(ctx, cookie.Value)
				if e != nil || user != actor {
					return
				}
				current, e := a.rooms.Snapshot(ctx, id, actor)
				if e != nil || current.Self.Version != snap.Self.Version {
					return
				}
				if current.Peer == nil || current.MediaEpoch != signal.Epoch {
					continue
				}
				if !write(struct {
					room.PeerSignal
					ICE []map[string]string `json:"ice_servers"`
				}{signal, peerICE(actor)}) {
					return
				}
				continue
			}
			if !write(signal) {
				return
			}
		case p := <-previews:
			if a.rooms.CanDeliverPreview(ctx, id, actor, snap.Self.Version, p) {
				if user, err := a.socketUser(ctx, cookie.Value); err != nil || user != actor {
					return
				}
				if !write(p) {
					return
				}
			}
		case <-updates:
			if !refresh() {
				return
			}
		case <-ticker.C:
			writeMu.Lock()
			pingErr := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second))
			writeMu.Unlock()
			if pingErr != nil || !refresh() {
				return
			}
		case c := <-incoming:
			if c.Type == "clock.ping" {
				if !write(map[string]any{"type": "clock.pong", "client_ms": c.ClientMS, "received_ms": c.receivedMS, "sent_ms": time.Now().UnixMilli()}) {
					return
				}
				continue
			}
			if c.Type == "room.seen" {
				if c.LastSeq >= 0 && c.LastSeq < watermark {
					watermark = c.LastSeq
					if !refresh() {
						return
					}
				}
				continue
			}
			transient := c.Type == "annotation.preview" || c.Type == "annotation.pointer" || c.Type == "annotation.cancel"
			if c.Type == "annotation.cancel" {
				if time.Since(lastCancel) < 60*time.Millisecond {
					continue
				}
				lastCancel = time.Now()
			} else if transient {
				if time.Since(lastPreview) < 60*time.Millisecond {
					continue
				}
				lastPreview = time.Now()
			}
			user, err := a.socketUser(ctx, cookie.Value)
			if err != nil || user != actor {
				return
			}
			if strings.HasPrefix(c.Type, "peer.") {
				current, e := a.rooms.Snapshot(ctx, id, actor)
				if e != nil || current.Self.Version != snap.Self.Version {
					return
				}
				peer.Update(current)
				peer.Route(room.PeerSignal{Type: c.Type, To: c.To, SDP: c.SDP, Epoch: c.MediaEpoch, Attempt: c.Attempt})
				continue
			}
			if transient {
				resource := c.PlaybackResourceID
				if resource == "" {
					resource = c.MediaVersionID
				}
				a.rooms.PublishPreview(ctx, id, actor, snap.Self.Version, room.Preview{Type: c.Type, Gesture: c.Gesture, Frame: c.Frame, PlaybackResourceID: resource, Epoch: c.MediaEpoch, Drawing: c.Drawing})
				continue
			}
			var ack room.Ack
			c.ConnectionVersion = snap.Self.Version
			if !room.SocketCommand(c.Type) {
				err = room.ErrInput
			} else if c.Type == "room.media.select" {
				command := c.Command
				token := cookie.Value
				go func() {
					user, authErr := a.socketUser(ctx, token)
					if authErr != nil || user != actor {
						return
					}
					gate := a.security.gate(actor)
					gate.RLock()
					selected, applyErr := a.rooms.Apply(ctx, id, actor, command)
					gate.RUnlock()
					if ctx.Err() != nil {
						return
					}
					if applyErr != nil {
						f := roomFault(applyErr)
						_ = write(map[string]any{"type": "error", "command_id": command.ID, "code": f.Code, "message": f.Message})
						return
					}
					_ = write(selected)
				}()
				continue
			} else {
				gate := a.security.gate(actor)
				gate.RLock()
				if _, err = a.socketUser(ctx, cookie.Value); err == nil {
					ack, err = a.rooms.Apply(ctx, id, actor, c.Command)
				}
				gate.RUnlock()
			}
			if err != nil {
				f := roomFault(err)
				if !write(map[string]any{"type": "error", "command_id": c.ID, "code": f.Code, "message": f.Message}) {
					return
				}
			} else if !write(ack) {
				return
			}
		}
	}
}

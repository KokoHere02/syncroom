package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"hash/maphash"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/httprate"
	"syncroom/internal/auth"
	"syncroom/internal/personal"
)

type socketSubscription struct {
	user, device string
	cancel       context.CancelFunc
}
type sessionChanges struct {
	writes [256]sync.RWMutex
	seed   maphash.Seed
	mu     sync.Mutex
	active map[*socketSubscription]bool
}

func newSessionChanges() *sessionChanges {
	return &sessionChanges{seed: maphash.MakeSeed(), active: make(map[*socketSubscription]bool)}
}
func (s *sessionChanges) subscribe(user, device string, cancel context.CancelFunc) func() {
	entry := &socketSubscription{user, device, cancel}
	s.mu.Lock()
	s.active[entry] = true
	s.mu.Unlock()
	return func() { s.mu.Lock(); delete(s.active, entry); s.mu.Unlock() }
}
func (s *sessionChanges) disconnect(user, device string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for socket := range s.active {
		if socket.user == user && (device == "" || device == socket.device) {
			socket.cancel()
		}
	}
}

// Order revocations with already authenticated writes in this single-instance service.
func (s *sessionChanges) gate(user string) *sync.RWMutex {
	return &s.writes[maphash.String(s.seed, user)%uint64(len(s.writes))]
}
func (a accountEndpoints) orderWrites(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Reset locks the credential owner's gate after resolving its single-use token.
		user := a.sessions.GetString(r.Context(), "user_id")
		if user != "" && r.Method != "GET" && r.Method != "HEAD" && r.URL.Path != "/api/v1/auth/password-reset/confirm" {
			gate := a.security.gate(user)
			path := r.URL.Path
			if strings.HasPrefix(path, "/api/v1/me/sessions") || path == "/api/v1/me/deletion" || path == "/api/v1/auth/password-reset/confirm" || path == "/api/v1/auth/logout" {
				gate.Lock()
				defer gate.Unlock()
			} else {
				gate.RLock()
				defer gate.RUnlock()
			}
		}
		next.ServeHTTP(w, r)
	})
}

func personalError(w http.ResponseWriter, r *http.Request, e error) {
	switch {
	case errors.Is(e, auth.ErrReset):
		sendError(w, 400, "重置链接无效或已过期，请重新申请")
	case errors.Is(e, auth.ErrRegistration):
		sendError(w, 400, "新密码至少 8 个字符，且不能超过 1024 字节")
	case errors.Is(e, auth.ErrIdentifier), errors.Is(e, personal.ErrInput):
		sendError(w, 400, "请检查输入内容")
	case errors.Is(e, auth.ErrCredentials):
		sendError(w, 403, "当前密码验证失败")
	case errors.Is(e, auth.ErrConflict), errors.Is(e, personal.ErrConflict):
		sendError(w, 409, "数据已变化，请刷新后重试")
	case errors.Is(e, sql.ErrNoRows):
		sendError(w, 404, "记录不存在或当前无法访问")
	case errors.Is(e, auth.ErrCooldown), errors.Is(e, auth.ErrBusy):
		w.Header().Set("Retry-After", "60")
		sendError(w, 429, "请求过于频繁，请稍后重试")
	default:
		SessionError(w, r, e)
	}
}
func (a accountEndpoints) personalRoutes(r chi.Router) {
	csrf := r.With(a.checkCSRF)
	limited := csrf.With(httprate.LimitByIP(12, time.Minute))
	limited.Post("/auth/password-reset/requests", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Email string `json:"email"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		if e := a.accounts.RequestReset(r.Context(), in.Email); e != nil {
			personalError(w, r, e)
			return
		}
		w.WriteHeader(202)
	})
	limited.Post("/auth/password-reset/confirm", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Token    string `json:"token"`
			Password string `json:"new_password"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		owner, err := a.accounts.ResetOwner(r.Context(), in.Token)
		if err != nil {
			personalError(w, r, err)
			return
		}
		gate := a.security.gate(owner)
		gate.Lock()
		defer gate.Unlock()
		id, e := a.accounts.ResetPassword(r.Context(), in.Token, in.Password)
		if e != nil {
			personalError(w, r, e)
			return
		}
		a.security.disconnect(id, "")
		w.WriteHeader(204)
	})
	type action func(http.ResponseWriter, *http.Request, string) (any, error)
	handle := func(fn action) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			u, ok := a.identity(w, r)
			if !ok {
				return
			}
			v, e := fn(w, r, u.ID)
			if errors.Is(e, errDecoded) {
				return
			}
			if e != nil {
				personalError(w, r, e)
				return
			}
			if r.URL.Path == "/api/v1/me/deletion" {
				w.WriteHeader(202)
			} else if v == nil {
				w.WriteHeader(204)
			} else {
				sendJSON(w, 200, v)
			}
		}
	}
	r.Get("/me/sessions", handle(func(w http.ResponseWriter, r *http.Request, user string) (any, error) {
		return a.accounts.Devices(r.Context(), user, a.sessions.GetString(r.Context(), "device_id"))
	}))
	revoke := handle(func(w http.ResponseWriter, r *http.Request, user string) (any, error) {
		id := chi.URLParam(r, "id")
		var e error
		if id == "" {
			e = a.accounts.RevokeAll(r.Context(), user)
		} else {
			e = a.accounts.RevokeDevice(r.Context(), user, id)
		}
		if e != nil {
			return nil, e
		}
		a.security.disconnect(user, id)
		if id == "" || id == a.sessions.GetString(r.Context(), "device_id") {
			e = a.sessions.Destroy(r.Context())
		}
		return nil, e
	})
	csrf.Delete("/me/sessions", revoke)
	csrf.Delete("/me/sessions/{id}", revoke)
	r.Get("/me/deletion-preview", handle(func(w http.ResponseWriter, r *http.Request, user string) (any, error) {
		return a.accounts.DeletionPreview(r.Context(), user)
	}))
	limited.Post("/me/deletion", handle(func(w http.ResponseWriter, r *http.Request, user string) (any, error) {
		var in struct {
			Password string `json:"current_password"`
			Preview  string `json:"preview_version"`
		}
		if !readJSON(w, r, &in) {
			return nil, errDecoded
		}
		if e := a.accounts.DeleteAccount(r.Context(), user, in.Password, in.Preview); e != nil {
			return nil, e
		}
		a.security.disconnect(user, "")
		return nil, a.sessions.Destroy(r.Context())
	}))
	if a.space == nil {
		return
	}
	r.Get("/me/preferences", handle(func(w http.ResponseWriter, r *http.Request, user string) (any, error) {
		return a.space.Preferences(r.Context(), user)
	}))
	csrf.Patch("/me/preferences", handle(func(w http.ResponseWriter, r *http.Request, user string) (any, error) {
		var c personal.Change
		if !readJSON(w, r, &c) {
			return nil, errDecoded
		}
		return a.space.Change(r.Context(), user, c)
	}))
	r.Get("/me/favorites", handle(func(w http.ResponseWriter, r *http.Request, user string) (any, error) {
		return a.space.Favorites(r.Context(), user, r.URL.Query())
	}))
	favorite := handle(func(w http.ResponseWriter, r *http.Request, user string) (any, error) {
		v, e := a.space.Favorite(r.Context(), user, chi.URLParam(r, "id"), r.Method)
		return map[string]bool{"favorite": v}, e
	})
	r.Get("/me/favorites/{id}", favorite)
	csrf.Put("/me/favorites/{id}", favorite)
	csrf.Delete("/me/favorites/{id}", favorite)
	history := handle(func(w http.ResponseWriter, r *http.Request, user string) (any, error) {
		id := chi.URLParam(r, "id")
		p, e := a.space.History(r.Context(), user, id, r.URL.Query())
		if e == nil && id != "" {
			return p.Items[0], nil
		}
		return p, e
	})
	r.Get("/me/history", history)
	r.Get("/me/history/{id}", history)
	csrf.Post("/me/history", handle(func(w http.ResponseWriter, r *http.Request, user string) (any, error) {
		var c personal.Start
		if !readJSON(w, r, &c) {
			return nil, errDecoded
		}
		return nil, a.space.Start(r.Context(), user, c)
	}))
	csrf.Patch("/me/history/{id}", handle(func(w http.ResponseWriter, r *http.Request, user string) (any, error) {
		var p personal.Progress
		if !readJSON(w, r, &p) {
			return nil, errDecoded
		}
		return nil, a.space.Progress(r.Context(), user, chi.URLParam(r, "id"), p)
	}))
}

var errDecoded = errors.New("request error already sent")

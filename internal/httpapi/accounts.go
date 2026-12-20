package httpapi

import (
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"hash/maphash"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/alexedwards/scs/v2"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/httprate"
	"syncroom/internal/auth"
	"syncroom/internal/catalog"
	"syncroom/internal/operations"
	"syncroom/internal/personal"
	"syncroom/internal/playback"
	"syncroom/internal/room"
)

type accountEndpoints struct {
	ops      *operations.Service
	space    *personal.Service
	security *sessionChanges
	rooms    *room.Service
	media    *catalog.Service
	playback *playback.Service
	accounts *auth.Accounts
	sessions *scs.SessionManager
}

func (a accountEndpoints) routes(r chi.Router) {
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if a.sessions == nil {
				sendError(w, http.StatusServiceUnavailable, "账号服务尚未连接数据库")
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	if a.sessions != nil {
		r.Use(serializeSession(a.sessions.Cookie.Name), a.sessions.LoadAndSave)
	}
	r.Use(a.orderWrites)
	a.operationRoutes(r)
	a.personalRoutes(r)
	a.mediaRoutes(r)
	a.discoverRoutes(r)
	a.playbackRoutes(r)
	a.roomRoutes(r)
	a.studyRoutes(r)
	r.Get("/me", a.me)
	r.With(httprate.LimitByIP(120, time.Minute)).Get("/auth/csrf", a.csrf)
	r.Group(func(writes chi.Router) {
		writes.Use(a.checkCSRF)
		limited := writes.With(httprate.Limit(20, time.Minute, httprate.WithKeyByIP(),
			httprate.WithLimitHandler(func(w http.ResponseWriter, _ *http.Request) {
				sendError(w, http.StatusTooManyRequests, "尝试过于频繁，请稍后重试")
			})))
		limited.Post("/auth/login", a.login)
		limited.Post("/auth/register", a.register)
		limited.With(httprate.LimitByIP(5, time.Minute)).Post("/auth/code", a.sendCode)
		writes.Post("/auth/logout", a.logout)
	})
}

// SCS refreshes idle sessions on reads. Finish each token's load/save cycle
// before logout deletes it, so a concurrent read cannot recreate the old row.
func serializeSession(cookieName string) func(http.Handler) http.Handler {
	var locks [256]sync.Mutex
	seed := maphash.MakeSeed()
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if cookie, err := r.Cookie(cookieName); err == nil && cookie.Value != "" {
				lock := &locks[maphash.String(seed, cookie.Value)%uint64(len(locks))]
				lock.Lock()
				defer lock.Unlock()
			}
			next.ServeHTTP(w, r)
		})
	}
}

func sendJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Warn("write account response")
	}
}

func sendCodedError(w http.ResponseWriter, status int, code, message string) {
	sendJSON(w, status, map[string]string{"code": code, "message": message})
}

func defaultErrorCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "VALIDATION_FAILED"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "FORBIDDEN"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusMethodNotAllowed:
		return "METHOD_NOT_ALLOWED"
	case http.StatusConflict:
		return "CONFLICT"
	case http.StatusRequestEntityTooLarge:
		return "PAYLOAD_TOO_LARGE"
	case http.StatusUnsupportedMediaType:
		return "UNSUPPORTED_MEDIA_TYPE"
	case http.StatusTooManyRequests:
		return "RATE_LIMITED"
	case http.StatusServiceUnavailable:
		return "DEPENDENCY_UNAVAILABLE"
	default:
		return "REQUEST_FAILED"
	}
}

func sendError(w http.ResponseWriter, status int, message string) {
	sendCodedError(w, status, defaultErrorCode(status), message)
}

// SessionError returns a generic response when the session store is unavailable.
func SessionError(w http.ResponseWriter, _ *http.Request, _ error) {
	slog.Error("session store operation failed")
	sendError(w, http.StatusServiceUnavailable, "账号服务暂时不可用，请稍后重试")
}

func (a accountEndpoints) csrf(w http.ResponseWriter, r *http.Request) {
	token := a.sessions.GetString(r.Context(), "csrf")
	if token == "" {
		token = rand.Text()
		a.sessions.Put(r.Context(), "csrf", token)
	}
	sendJSON(w, http.StatusOK, map[string]string{"csrf_token": token})
}

func (a accountEndpoints) checkCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host != r.Host {
				sendError(w, http.StatusForbidden, "请求来源无效")
				return
			}
		}
		token := a.sessions.GetString(r.Context(), "csrf")
		if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(r.Header.Get("X-CSRF-Token"))) != 1 {
			sendError(w, http.StatusForbidden, "登录页面已过期，请重试")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	return readBoundedJSON(w, r, dst, 8192)
}
func readBoundedJSON(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/json" {
		sendError(w, http.StatusUnsupportedMediaType, "请使用 JSON 请求")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil || decoder.Decode(new(any)) != io.EOF {
		sendError(w, http.StatusBadRequest, "请求格式无效")
		return false
	}
	return true
}

type loginInput struct {
	Code       string `json:"code"`
	Method     string `json:"method"`
	Identifier string `json:"identifier"`
	Password   string `json:"password"`
}

func (a accountEndpoints) login(w http.ResponseWriter, r *http.Request) {
	var input loginInput
	if !readJSON(w, r, &input) {
		return
	}
	var user auth.Identity
	var version int64
	var err error
	if input.Code != "" {
		user, version, err = a.accounts.LoginWithCode(r.Context(), input.Method, input.Identifier, input.Code, input.Password, a.sessions.GetString(r.Context(), "csrf"))
	} else {
		user, version, err = a.accounts.Login(r.Context(), input.Method, input.Identifier, input.Password)
	}
	switch {
	case errors.Is(err, auth.ErrRegistrationRequired):
		sendJSON(w, http.StatusConflict, map[string]string{"code": "REGISTRATION_REQUIRED", "message": "联系方式已验证，请设置昵称和密码完成注册。"})
	case errors.Is(err, auth.ErrLinkPassword):
		sendJSON(w, http.StatusConflict, map[string]string{"code": "CONTACT_PASSWORD_REQUIRED", "message": "首次验证此账号，请同时输入原密码"})
	case errors.Is(err, auth.ErrCode):
		sendError(w, http.StatusUnauthorized, "验证码错误或已失效")
	case errors.Is(err, auth.ErrIdentifier), errors.Is(err, auth.ErrCredentials):
		if input.Code != "" {
			sendError(w, http.StatusUnauthorized, "账号或验证信息有误")
		} else {
			sendError(w, http.StatusUnauthorized, "账号或密码有误")
		}
	case errors.Is(err, auth.ErrBusy):
		sendError(w, http.StatusTooManyRequests, "登录繁忙，请稍后重试")
	case err != nil:
		SessionError(w, r, err)
	default:
		if err := a.sessions.RenewToken(r.Context()); err != nil {
			SessionError(w, r, err)
			return
		}
		device, err := a.accounts.OpenDevice(r.Context(), user.ID, version, a.sessions.Token(r.Context()), r.UserAgent())
		if err != nil {
			_ = a.sessions.Destroy(r.Context())
			SessionError(w, r, err)
			return
		}
		a.sessions.Put(r.Context(), "device_id", device)
		a.sessions.Put(r.Context(), "user_id", user.ID)
		a.sessions.Put(r.Context(), "auth_version", version)
		a.sessions.Put(r.Context(), "csrf", rand.Text())
		sendJSON(w, http.StatusOK, user)
	}
}

func (a accountEndpoints) me(w http.ResponseWriter, r *http.Request) {
	user, ok := a.identity(w, r)
	if ok {
		sendJSON(w, http.StatusOK, user)
	}
}

func (a accountEndpoints) identity(w http.ResponseWriter, r *http.Request) (auth.Identity, bool) {
	ctx := r.Context()
	id := a.sessions.GetString(ctx, "user_id")
	if id == "" {
		sendError(w, http.StatusUnauthorized, "请先登录")
		return auth.Identity{}, false
	}
	user, err := a.accounts.DeviceIdentity(ctx, id, a.sessions.GetString(ctx, "device_id"), a.sessions.GetInt64(ctx, "auth_version"))
	if errors.Is(err, auth.ErrCredentials) {
		if err := a.sessions.Destroy(ctx); err != nil {
			SessionError(w, r, err)
			return auth.Identity{}, false
		}
		sendError(w, http.StatusUnauthorized, "请重新登录")
		return auth.Identity{}, false
	}
	if err != nil {
		SessionError(w, r, err)
		return auth.Identity{}, false
	}
	if expected := r.Header.Get("X-Account-ID"); expected != "" && expected != user.ID {
		sendError(w, 409, "当前账号已切换，请刷新页面")
		return auth.Identity{}, false
	}
	return user, true
}

func (a accountEndpoints) logout(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if device := a.sessions.GetString(ctx, "device_id"); device != "" {
		user := a.sessions.GetString(ctx, "user_id")
		err := a.accounts.RevokeDevice(ctx, user, device)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			SessionError(w, r, err)
			return
		}
		a.security.disconnect(user, device)
	}
	if err := a.sessions.Destroy(r.Context()); err != nil {
		SessionError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a accountEndpoints) register(w http.ResponseWriter, r *http.Request) {
	var input struct {
		loginInput
		Nickname string `json:"nickname"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	err := a.accounts.Register(r.Context(), input.Method, input.Identifier, input.Password, input.Nickname, input.Code, a.sessions.GetString(r.Context(), "csrf"))
	switch {
	case errors.Is(err, auth.ErrCode):
		sendError(w, http.StatusBadRequest, "请获取并输入有效验证码")
	case errors.Is(err, auth.ErrIdentifier):
		sendError(w, http.StatusBadRequest, "账号格式有误")
	case errors.Is(err, auth.ErrRegistration):
		sendError(w, http.StatusBadRequest, "请填写有效昵称和至少 8 个字符的密码")
	case errors.Is(err, auth.ErrUnavailableIdentifier):
		sendError(w, http.StatusConflict, "该账号标识暂不可用")
	case errors.Is(err, auth.ErrBusy):
		sendError(w, http.StatusTooManyRequests, "注册繁忙，请稍后重试")
	case err != nil:
		SessionError(w, r, err)
	default:
		w.WriteHeader(http.StatusCreated)
	}
}

func (a accountEndpoints) sendCode(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Method     string `json:"method"`
		Identifier string `json:"identifier"`
		Purpose    string `json:"purpose"`
	}
	if !readJSON(w, r, &input) {
		return
	}
	err := a.accounts.SendCode(r.Context(), input.Method, input.Identifier, input.Purpose, a.sessions.GetString(r.Context(), "csrf"))
	switch {
	case errors.Is(err, auth.ErrIdentifier):
		sendError(w, 400, "请检查手机号或邮箱地址")
	case errors.Is(err, auth.ErrCooldown):
		var limit *auth.SendLimitError
		if errors.As(err, &limit) {
			seconds := (limit.RetryAfter + time.Second - 1) / time.Second
			w.Header().Set("Retry-After", strconv.FormatInt(int64(seconds), 10))
		}
		sendError(w, 429, "发送过于频繁，请稍后再试")
	case err != nil:
		sendError(w, 503, "验证码发送失败，请稍后重试或联系管理员")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

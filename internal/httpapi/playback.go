package httpapi

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"syncroom/internal/auth"
	"syncroom/internal/catalog"
	"syncroom/internal/playback"
	"syncroom/internal/storage"
)

type playbackHandler func(http.ResponseWriter, *http.Request, auth.Identity) (int, any, error)

func (a accountEndpoints) playbackRoutes(r chi.Router) {
	handle := func(role string, fn playbackHandler) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if a.playback == nil {
				sendCodedError(w, http.StatusServiceUnavailable, "DEPENDENCY_UNAVAILABLE", "播放资源服务尚未连接数据库")
				return
			}
			var user auth.Identity
			if role == "optional" {
				if a.sessions != nil && a.sessions.GetString(r.Context(), "user_id") != "" {
					var ok bool
					user, ok = a.identity(w, r)
					if !ok {
						return
					}
				}
			} else if role != "public" {
				var ok bool
				user, ok = a.identity(w, r)
				if !ok {
					return
				}
				if role == "staff" && user.Role != "operator" && user.Role != "admin" {
					sendCodedError(w, http.StatusForbidden, "FORBIDDEN", "当前账号无权管理播放资源")
					return
				}
			}
			status, data, err := fn(w, r, user)
			if err != nil {
				sendPlaybackError(w, r, err)
				return
			}
			if data == nil {
				if status == 0 {
					status = http.StatusNoContent
				}
				w.WriteHeader(status)
				return
			}
			if status == 0 {
				status = http.StatusOK
			}
			sendJSON(w, status, data)
		}
	}

	r.Method(http.MethodGet, "/works/{work}/playback-sources", handle("optional", func(_ http.ResponseWriter, r *http.Request, u auth.Identity) (int, any, error) {
		result, err := a.playback.WorkPlaybackOptions(r.Context(), u.ID, chi.URLParam(r, "work"))
		return http.StatusOK, result, err
	}))
	r.Method(http.MethodGet, "/works/{work}/playback-sources/{source}", handle("public", func(_ http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		result, err := a.playback.WorkPlaybackSourceDetail(
			r.Context(),
			chi.URLParam(r, "work"),
			chi.URLParam(r, "source"),
			r.URL.Query().Get("vod_id"),
		)
		return http.StatusOK, result, err
	}))
	r.With(a.checkCSRF).Method(http.MethodPost, "/works/{work}/playback-sources/{source}/confirm", handle("user", func(w http.ResponseWriter, r *http.Request, u auth.Identity) (int, any, error) {
		var in struct {
			VodID string `json:"vod_id"`
		}
		if !readJSON(w, r, &in) {
			return 0, nil, nil
		}
		match, err := a.playback.ConfirmWorkPlayback(
			r.Context(), u.ID, chi.URLParam(r, "work"), chi.URLParam(r, "source"), in.VodID,
		)
		return http.StatusOK, match, err
	}))
	r.With(a.checkCSRF).Method(http.MethodDelete, "/works/{work}/playback-sources/{source}/confirm", handle("user", func(_ http.ResponseWriter, r *http.Request, u auth.Identity) (int, any, error) {
		err := a.playback.ResetWorkPlaybackConfirmation(
			r.Context(), u.ID, chi.URLParam(r, "work"), chi.URLParam(r, "source"),
		)
		return http.StatusNoContent, nil, err
	}))
	r.With(a.checkCSRF).Method(http.MethodPost, "/works/{work}/playback-items", handle("user", func(w http.ResponseWriter, r *http.Request, u auth.Identity) (int, any, error) {
		var in playback.DynamicPlaybackInput
		if !readJSON(w, r, &in) {
			return 0, nil, nil
		}
		result, err := a.playback.PrepareWorkPlayback(r.Context(), u.ID, chi.URLParam(r, "work"), in)
		return http.StatusOK, result, err
	}))

	r.Method(http.MethodGet, "/playback-resources/available", handle("user", func(_ http.ResponseWriter, r *http.Request, u auth.Identity) (int, any, error) {
		filter, err := parsePlaybackFilter(r)
		if err != nil {
			return 0, nil, err
		}
		page, err := a.playback.ListAvailable(r.Context(), u.ID, r.URL.Query().Get("room_id"), filter)
		return http.StatusOK, page, err
	}))
	r.Method(http.MethodGet, "/playback-resources", handle("public", func(_ http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		filter, err := parsePlaybackFilter(r)
		if err != nil {
			return 0, nil, err
		}
		page, err := a.playback.ListPublic(r.Context(), filter)
		return http.StatusOK, page, err
	}))
	r.Method(http.MethodGet, "/playback-resources/{id}", handle("public", func(_ http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		detail, err := a.playback.PublicDetail(r.Context(), chi.URLParam(r, "id"))
		return http.StatusOK, detail, err
	}))
	r.With(a.checkCSRF).Method(http.MethodPost, "/playback-resources/{id}/session", handle("user", func(w http.ResponseWriter, r *http.Request, u auth.Identity) (int, any, error) {
		roomID, personal, review, ok := playbackSessionOptions(w, r)
		if !ok {
			return 0, nil, nil
		}
		if review && u.Role != "admin" && u.Role != "operator" {
			return 0, nil, &playback.Fault{Code: "FORBIDDEN", Message: "仅运营或管理员可预览待审资源", Status: http.StatusForbidden}
		}
		session, err := a.openPlaybackSession(r, u, chi.URLParam(r, "id"), roomID, personal, review)
		return http.StatusOK, session, err
	}))
	r.With(a.checkCSRF).Method(http.MethodPost, "/playback-resources/{id}/sources/{source}/reports", handle("user", func(w http.ResponseWriter, r *http.Request, u auth.Identity) (int, any, error) {
		var in playback.SourceReportInput
		if !readJSON(w, r, &in) {
			return 0, nil, nil
		}
		result, err := a.playback.ReportSourceFailure(r.Context(), u.ID, chi.URLParam(r, "id"), chi.URLParam(r, "source"), in)
		return http.StatusOK, result, err
	}))

	r.Method(http.MethodGet, "/admin/playback-cms/sources", handle("staff", func(_ http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		result, err := a.playback.ListCMSSources(r.Context())
		return http.StatusOK, result, err
	}))
	r.With(a.checkCSRF).Method(http.MethodPost, "/admin/playback-cms/sources", handle("staff", func(w http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		var in playback.CMSSourceInput
		if !readJSON(w, r, &in) {
			return 0, nil, nil
		}
		source, err := a.playback.CreateCMSSource(r.Context(), in)
		return http.StatusCreated, source, err
	}))
	r.With(a.checkCSRF).Method(http.MethodPatch, "/admin/playback-cms/sources/{source}", handle("staff", func(w http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		var in playback.CMSSourceInput
		if !readJSON(w, r, &in) {
			return 0, nil, nil
		}
		source, err := a.playback.UpdateCMSSource(r.Context(), chi.URLParam(r, "source"), in)
		return http.StatusOK, source, err
	}))
	r.With(a.checkCSRF).Method(http.MethodDelete, "/admin/playback-cms/sources/{source}/learned-hosts/{host}", handle("staff", func(_ http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		source, err := a.playback.RemoveCMSLearnedHost(r.Context(), chi.URLParam(r, "source"), chi.URLParam(r, "host"))
		return http.StatusOK, source, err
	}))
	r.With(a.checkCSRF).Method(http.MethodPost, "/admin/playback-cms/sources/{source}/state", handle("staff", func(w http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		var in struct {
			Action string `json:"action"`
		}
		if !readJSON(w, r, &in) {
			return 0, nil, nil
		}
		source, err := a.playback.SetCMSSourceState(r.Context(), chi.URLParam(r, "source"), in.Action)
		return http.StatusOK, source, err
	}))
	r.With(a.checkCSRF).Method(http.MethodPost, "/admin/playback-cms/sources/{source}/probe", handle("staff", func(_ http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		source, err := a.playback.ProbeCMSSource(r.Context(), chi.URLParam(r, "source"))
		return http.StatusOK, source, err
	}))
	r.Method(http.MethodGet, "/admin/playback-cms/search", handle("staff", func(_ http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		page := 0
		if raw := r.URL.Query().Get("page"); raw != "" {
			value, err := strconv.Atoi(raw)
			if err != nil || value < 1 {
				return 0, nil, &playback.Fault{Code: "PLAYBACK_CMS_INPUT", Message: "CMS 页码无效", Status: http.StatusBadRequest}
			}
			page = value
		}
		result, err := a.playback.SearchCMS(r.Context(), r.URL.Query().Get("q"), page, r.URL.Query().Get("source_id"))
		return http.StatusOK, result, err
	}))
	r.Method(http.MethodGet, "/admin/playback-cms/items/{vod}", handle("staff", func(_ http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		item, err := a.playback.CMSItem(r.Context(), chi.URLParam(r, "vod"), r.URL.Query().Get("source_id"))
		return http.StatusOK, item, err
	}))
	r.With(a.checkCSRF).Method(http.MethodPost, "/admin/playback-cms/import", handle("staff", func(w http.ResponseWriter, r *http.Request, u auth.Identity) (int, any, error) {
		var in playback.CMSImportInput
		if !readJSON(w, r, &in) {
			return 0, nil, nil
		}
		result, err := a.playback.ImportCMS(r.Context(), u.ID, in)
		return http.StatusCreated, result, err
	}))

	r.Method(http.MethodGet, "/admin/playback-resources", handle("staff", func(_ http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		filter, err := parsePlaybackFilter(r)
		if err != nil {
			return 0, nil, err
		}
		page, err := a.playback.ListAdmin(r.Context(), filter)
		return http.StatusOK, page, err
	}))
	r.With(a.checkCSRF).Method(http.MethodPost, "/admin/playback-resources", handle("staff", func(w http.ResponseWriter, r *http.Request, u auth.Identity) (int, any, error) {
		var in playback.ResourceInput
		if !readJSON(w, r, &in) {
			return 0, nil, nil
		}
		detail, err := a.playback.CreateResource(r.Context(), u.ID, in)
		return http.StatusCreated, detail, err
	}))
	r.Method(http.MethodGet, "/admin/playback-resources/{id}", handle("staff", func(_ http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		detail, err := a.playback.AdminDetail(r.Context(), chi.URLParam(r, "id"))
		return http.StatusOK, detail, err
	}))
	r.With(a.checkCSRF).Method(http.MethodPatch, "/admin/playback-resources/{id}", handle("staff", func(w http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		var in playback.ResourceInput
		if !readJSON(w, r, &in) {
			return 0, nil, nil
		}
		detail, err := a.playback.UpdateResource(r.Context(), chi.URLParam(r, "id"), in)
		return http.StatusOK, detail, err
	}))
	r.With(a.checkCSRF).Method(http.MethodPost, "/admin/playback-resources/{id}/sources", handle("staff", func(w http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		var in playback.SourceInput
		if !readJSON(w, r, &in) {
			return 0, nil, nil
		}
		source, err := a.playback.AddSource(r.Context(), chi.URLParam(r, "id"), in)
		return http.StatusCreated, source, err
	}))
	r.With(a.checkCSRF).Method(http.MethodPost, "/admin/playback-resources/{id}/sources/{source}/probe", handle("staff", func(_ http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		source, err := a.playback.ProbeSource(r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "source"))
		return http.StatusOK, source, err
	}))
	r.With(a.checkCSRF).Method(http.MethodPost, "/admin/playback-resources/{id}/sources/{source}/state", handle("staff", func(w http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		var in struct {
			Action string `json:"action"`
		}
		if !readJSON(w, r, &in) {
			return 0, nil, nil
		}
		source, err := a.playback.SetSourceState(r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "source"), in.Action)
		return http.StatusOK, source, err
	}))
	r.With(a.checkCSRF).Method(http.MethodPatch, "/admin/playback-resources/{id}/sources/{source}", handle("staff", func(w http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		var in struct {
			Priority *int32 `json:"priority"`
		}
		if !readJSON(w, r, &in) {
			return 0, nil, nil
		}
		if in.Priority == nil {
			return 0, nil, &playback.Fault{Code: "PLAYBACK_SOURCE_INVALID", Message: "请填写线路优先级", Status: http.StatusBadRequest}
		}
		source, err := a.playback.UpdateSourcePriority(r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "source"), *in.Priority)
		return http.StatusOK, source, err
	}))
	r.With(a.checkCSRF).Method(http.MethodPost, "/admin/playback-resources/{id}/works/{work}", handle("staff", func(w http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		primary, ok := playbackLinkOptions(w, r)
		if !ok {
			return 0, nil, nil
		}
		err := a.playback.LinkWork(r.Context(), chi.URLParam(r, "work"), chi.URLParam(r, "id"), primary)
		return http.StatusNoContent, nil, err
	}))
	r.With(a.checkCSRF).Method(http.MethodDelete, "/admin/playback-resources/{id}/works/{work}", handle("staff", func(_ http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		err := a.playback.UnlinkWork(r.Context(), chi.URLParam(r, "work"), chi.URLParam(r, "id"))
		return http.StatusNoContent, nil, err
	}))
	r.With(a.checkCSRF).Method(http.MethodPost, "/admin/playback-resources/{id}/episodes/{episode}", handle("staff", func(w http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		primary, ok := playbackLinkOptions(w, r)
		if !ok {
			return 0, nil, nil
		}
		err := a.playback.LinkEpisode(r.Context(), chi.URLParam(r, "episode"), chi.URLParam(r, "id"), primary)
		return http.StatusNoContent, nil, err
	}))
	r.With(a.checkCSRF).Method(http.MethodDelete, "/admin/playback-resources/{id}/episodes/{episode}", handle("staff", func(_ http.ResponseWriter, r *http.Request, _ auth.Identity) (int, any, error) {
		err := a.playback.UnlinkEpisode(r.Context(), chi.URLParam(r, "episode"), chi.URLParam(r, "id"))
		return http.StatusNoContent, nil, err
	}))
}

func parsePlaybackFilter(r *http.Request) (playback.Filter, error) {
	q := r.URL.Query()
	var limit int32
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return playback.Filter{}, &playback.Fault{Code: "PLAYBACK_LIMIT_INVALID", Message: "分页数量无效", Status: http.StatusBadRequest}
		}
		limit = int32(n)
	}
	return playback.Filter{
		Query: q.Get("q"), Provider: q.Get("provider"), Status: q.Get("status"),
		WorkID: q.Get("work_id"), EpisodeID: q.Get("episode_id"), Cursor: q.Get("cursor"), Limit: limit,
	}, nil
}

func playbackSessionOptions(w http.ResponseWriter, r *http.Request) (string, bool, bool, bool) {
	var in struct {
		RoomID   string `json:"room_id"`
		Personal bool   `json:"personal"`
		Review   bool   `json:"review"`
	}
	if r.ContentLength != 0 {
		if !readJSON(w, r, &in) {
			return "", false, false, false
		}
	}
	roomID := in.RoomID
	if roomID == "" {
		roomID = r.URL.Query().Get("room_id")
	}
	personal := in.Personal || r.URL.Query().Get("personal") == "1"
	review := in.Review || r.URL.Query().Get("review") == "1"
	return roomID, personal, review, true
}

func playbackLinkOptions(w http.ResponseWriter, r *http.Request) (bool, bool) {
	var in struct {
		Primary bool `json:"primary"`
	}
	if r.ContentLength != 0 {
		if !readJSON(w, r, &in) {
			return false, false
		}
	}
	return in.Primary, true
}

func (a accountEndpoints) openPlaybackSession(r *http.Request, u auth.Identity, id, roomID string, personal, review bool) (playback.Session, error) {
	info, err := a.playback.Resource(r.Context(), id)
	if err != nil {
		return playback.Session{}, err
	}
	switch info.Kind {
	case "external":
		return a.playback.ExternalSession(r.Context(), id)
	case "peer":
		return a.playback.PeerSession(r.Context(), u.ID, roomID, id)
	case "upload":
		if a.media == nil {
			return playback.Session{}, &playback.Fault{Code: "PLAYBACK_UNAVAILABLE", Message: "视频存储服务尚未配置", Status: http.StatusServiceUnavailable}
		}
		var link string
		if roomID != "" {
			link, err = a.media.RoomPlayback(r.Context(), u.ID, roomID, id, personal)
		} else {
			link, err = a.media.ReadPlaybackResource(r.Context(), viewer(u), id, review)
		}
		if err != nil {
			return playback.Session{}, err
		}
		provider, delivery := info.Provider, info.Delivery
		if provider == "" {
			provider = "cos"
		}
		if delivery == "" {
			delivery = "mp4"
		}
		return playback.Session{
			ResourceID: id, Kind: "upload", Provider: provider, Delivery: delivery, URL: link,
			ExpiresAt: time.Now().Add(storage.URLTTL).UnixMilli(),
		}, nil
	default:
		return playback.Session{}, &playback.Fault{Code: "PLAYBACK_KIND_INVALID", Message: "不支持的播放资源类型", Status: http.StatusBadRequest}
	}
}

func sendPlaybackError(w http.ResponseWriter, r *http.Request, err error) {
	var fault *playback.Fault
	switch {
	case errors.As(err, &fault):
		sendCodedError(w, fault.Status, fault.Code, fault.Message)
	case errors.Is(err, sql.ErrNoRows):
		sendError(w, http.StatusNotFound, "播放资源不存在或无权访问")
	case errors.Is(err, catalog.ErrInput):
		sendError(w, http.StatusBadRequest, "提交内容无效，请检查填写的信息")
	case errors.Is(err, catalog.ErrState):
		sendError(w, http.StatusConflict, "播放资源状态已变化，请刷新后重试")
	case errors.Is(err, catalog.ErrSize):
		sendError(w, http.StatusUnprocessableEntity, "媒体文件校验失败")
	default:
		slog.Warn("playback request failed", "route", chi.RouteContext(r.Context()).RoutePattern(), "error_type", fmt.Sprintf("%T", err))
		sendCodedError(w, http.StatusServiceUnavailable, "DEPENDENCY_UNAVAILABLE", "播放资源服务暂时不可用，请稍后重试")
	}
}

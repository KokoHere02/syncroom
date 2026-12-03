package httpapi

import (
	"github.com/go-chi/chi/v5"
	"log/slog"
	"net/http"
	"strconv"
	"syncroom/internal/auth"
	"syncroom/internal/catalog"
)

func viewer(u auth.Identity) catalog.Viewer { return catalog.Viewer{ID: u.ID, Role: u.Role} }
func (a accountEndpoints) libraryRoutes(r chi.Router) {
	r.Get("/media/review-summary", a.mediaAction(func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
		if !viewer(u).Moderator() {
			sendError(w, 403, "仅运营或管理员可查看审核概况")
			return nil
		}
		result, err := a.media.ReviewSummary(r.Context())
		if err == nil {
			sendJSON(w, 200, result)
		}
		return err
	}))
	r.Get("/media/catalog", a.mediaHandler(true, func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
		q := r.URL.Query()
		scope := q.Get("scope")
		if scope == "" {
			scope = "all"
		}
		review := q.Get("review") == "1"
		if review && !viewer(u).Moderator() {
			sendError(w, 403, "仅运营或管理员可审核视频")
			return nil
		}
		if scope == "private" && u.ID == "" {
			sendError(w, 401, "请先登录")
			return nil
		}
		page := 1
		var err error
		if q.Has("page") {
			page, err = strconv.Atoi(q.Get("page"))
			if err != nil {
				return catalog.ErrInput
			}
		}
		result, err := a.media.Browse(r.Context(), viewer(u), catalog.Filter{PickerRoom: q.Get("room_id"), Page: page, Scope: scope, Keyword: q.Get("q"), Category: q.Get("category"), Review: review})
		if err == nil {
			sendJSON(w, 200, result)
		}
		return err
	}))
	r.Get("/media/{id}/detail", a.mediaHandler(true, func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
		result, err := a.media.Detail(r.Context(), viewer(u), chi.URLParam(r, "id"), r.URL.Query().Get("review") == "1")
		if err == nil {
			sendJSON(w, 200, result)
		}
		return err
	}))
	r.Get("/media/{id}/management", a.mediaAction(func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
		result, err := a.media.Management(r.Context(), viewer(u), chi.URLParam(r, "id"), r.URL.Query().Get("review") == "1")
		if err == nil {
			sendJSON(w, 200, result)
		}
		return err
	}))
	r.Get("/media/{id}/grant-room/{room}", a.mediaAction(func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
		data, err := a.media.GrantTarget(r.Context(), u.ID, chi.URLParam(r, "id"), chi.URLParam(r, "room"))
		if err == nil {
			sendJSON(w, 200, data)
		}
		return err
	}))
	r.Group(func(r chi.Router) {
		r.Use(a.checkCSRF)
		r.Post("/media/{id}/recipient", a.mediaAction(func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
			var in struct {
				Identifier string `json:"identifier"`
			}
			if !readBoundedJSON(w, r, &in, 2048) {
				return nil
			}
			result, err := a.media.Recipient(r.Context(), u.ID, chi.URLParam(r, "id"), in.Identifier)
			if err == nil {
				sendJSON(w, 200, result)
			}
			return err
		}))
		r.Post("/media/{id}/actions/{action}", a.mediaAction(func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
			var c catalog.Command
			if !readBoundedJSON(w, r, &c, 8192) {
				return nil
			}
			err := a.media.Apply(r.Context(), viewer(u), chi.URLParam(r, "id"), chi.URLParam(r, "action"), c)
			if err == nil {
				if a.rooms != nil {
					if notifyErr := a.rooms.MediaChanged(r.Context(), chi.URLParam(r, "id")); notifyErr != nil {
						slog.Warn("room capability refresh deferred")
					}
				}
				w.WriteHeader(204)
			}
			return err
		}))
	})
}

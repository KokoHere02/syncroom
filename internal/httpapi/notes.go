package httpapi

import (
	"github.com/go-chi/chi/v5"
	"net/http"
	"syncroom/internal/room"
)

func (a accountEndpoints) studyRoutes(r chi.Router) {
	type action func(*http.Request, string) (any, error)
	handle := func(admin bool, fn action) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			u, ok := a.identity(w, r)
			if !ok {
				return
			}
			if admin && u.Role != "admin" {
				roomResult(w, nil, room.ErrDenied)
				return
			}
			if a.rooms == nil {
				sendError(w, 503, "房间服务尚未连接数据库")
				return
			}
			v, err := fn(r, u.ID)
			roomResult(w, v, err)
		}
	}
	r.Get("/me/notes", handle(false, func(r *http.Request, actor string) (any, error) {
		return a.rooms.Notes(r.Context(), actor, r.URL.Query())
	}))
	r.Get("/me/notes/{id}", handle(false, func(r *http.Request, actor string) (any, error) {
		return a.rooms.Note(r.Context(), actor, chi.URLParam(r, "id"))
	}))
	r.Get("/rooms/{id}/archive", handle(false, func(r *http.Request, actor string) (any, error) {
		return a.rooms.Archive(r.Context(), actor, chi.URLParam(r, "id"))
	}))
	r.Get("/admin/rooms", handle(true, func(r *http.Request, actor string) (any, error) {
		return a.rooms.AdminRooms(r.Context(), actor, r.URL.Query())
	}))
	writes := r.With(a.checkCSRF)
	save := func(w http.ResponseWriter, r *http.Request) {
		var in room.NoteWrite
		if !readBoundedJSON(w, r, &in, 128<<10) {
			return
		}
		if r.Method != "POST" {
			in.ID = chi.URLParam(r, "id")
		}
		handle(false, func(r *http.Request, actor string) (any, error) {
			return a.rooms.WriteNote(r.Context(), actor, r.Method, in)
		})(w, r)
	}
	writes.Post("/me/notes", save)
	writes.Patch("/me/notes/{id}", save)
	writes.Delete("/me/notes/{id}", save)
	writes.Post("/admin/rooms/{id}/force-end", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ID     string `json:"command_id"`
			Reason string `json:"reason"`
		}
		if !readJSON(w, r, &in) {
			return
		}
		handle(true, func(r *http.Request, actor string) (any, error) {
			return a.rooms.ForceEnd(r.Context(), chi.URLParam(r, "id"), actor, in.ID, in.Reason)
		})(w, r)
	})
}

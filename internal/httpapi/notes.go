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
			w.Header().Set("Cache-Control", "no-store")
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
	r.Get("/admin/rooms/{id}", handle(true, func(r *http.Request, actor string) (any, error) {
		return a.rooms.AdminRoom(r.Context(), actor, chi.URLParam(r, "id"))
	}))
	writes := r.With(a.checkCSRF)
	listShares := handle(false, func(r *http.Request, actor string) (any, error) {
		items, err := a.rooms.NoteShares(r.Context(), actor, chi.URLParam(r, "id"), r.URL.Query().Get("room_id"), r.URL.Query().Get("cursor"))
		next := ""
		if len(items) > 30 {
			items = items[:30]
			next = items[29].ID
		}
		return map[string]any{"items": items, "next_cursor": next}, err
	})
	r.Get("/me/notes/{id}/shares", listShares)
	r.Get("/me/note-shares", listShares)
	r.Get("/note-shares/{share}", handle(false, func(r *http.Request, actor string) (any, error) {
		return a.rooms.ReadNoteShare(r.Context(), actor, chi.URLParam(r, "share"))
	}))
	writes.Post("/me/notes/{id}/shares", func(w http.ResponseWriter, r *http.Request) {
		var in room.ShareInput
		if !readJSON(w, r, &in) {
			return
		}
		handle(false, func(r *http.Request, actor string) (any, error) {
			id, err := a.rooms.ShareNote(r.Context(), actor, chi.URLParam(r, "id"), in)
			return map[string]string{"id": id}, err
		})(w, r)
	})
	writes.Delete("/me/notes/{id}/shares/{share}", handle(false, func(r *http.Request, actor string) (any, error) {
		return true, a.rooms.RevokeNoteShare(r.Context(), actor, chi.URLParam(r, "id"), chi.URLParam(r, "share"))
	}))
	writes.Post("/me/notes/export", func(w http.ResponseWriter, r *http.Request) {
		u, ok := a.identity(w, r)
		if !ok {
			return
		}
		if a.rooms == nil {
			sendError(w, 503, "笔记服务暂不可用")
			return
		}
		var in room.NoteExport
		if !readBoundedJSON(w, r, &in, 16<<10) {
			return
		}
		file, err := a.rooms.ExportNotes(r.Context(), u.ID, in)
		if err != nil {
			roomResult(w, nil, err)
			return
		}
		contentType := "text/plain; charset=utf-8"
		if in.Format == "md" {
			contentType = "text/markdown; charset=utf-8"
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Disposition", "attachment; filename=\"syncroom-notes."+in.Format+"\"")
		_, _ = w.Write([]byte(file))
	})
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

package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/go-sql-driver/mysql"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"syncroom/internal/auth"
	"syncroom/internal/catalog"
	"syncroom/internal/operations"
)

type operation func(*http.Request, auth.Identity) (any, error)

var errAdmin = errors.New("admin role required")
var errBody = errors.New("invalid body")

func (a accountEndpoints) operationRoutes(r chi.Router) {
	route := func(method, path, role string, fn operation) {
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var u auth.Identity
			if role != "public" {
				var ok bool
				u, ok = a.identity(w, r)
				if !ok {
					return
				}
				if role == "staff" && u.Role != "operator" && u.Role != "admin" || role == "admin" && u.Role != "admin" {
					sendError(w, 403, "当前账号无权执行此操作")
					return
				}
			}
			if a.ops == nil {
				sendError(w, 503, "运营服务尚未连接数据库")
				return
			}
			data, e := fn(r, u)
			var dbErr *mysql.MySQLError
			switch {
			case e == nil:
				if data == nil {
					w.WriteHeader(204)
				} else {
					sendJSON(w, 200, data)
				}
			case errors.Is(e, errAdmin):
				sendError(w, 403, "仅管理员可强制结束房间")
			case errors.Is(e, errBody), errors.Is(e, operations.ErrInput):
				sendError(w, 400, "请检查填写的内容")
			case errors.Is(e, sql.ErrNoRows):
				sendError(w, 404, "记录不存在或无权访问")
			case errors.Is(e, operations.ErrConflict), errors.As(e, &dbErr) && dbErr.Number == 1062:
				sendJSON(w, 409, map[string]string{"code": "REVISION_CONFLICT", "message": "记录已变更或名称重复，请刷新后重试"})
			case errors.Is(e, operations.ErrRate):
				sendError(w, 429, "提交过于频繁，请稍后重试")
			default:
				slog.Warn("operation failed", "route", path)
				sendError(w, 503, "操作暂时失败，请重试")
			}
		})
		if method == "GET" {
			r.Method(method, path, handler)
		} else {
			r.With(a.checkCSRF).Method(method, path, handler)
		}
	}
	for _, staff := range []bool{false, true} {
		role, prefix := "public", ""
		if staff {
			role, prefix = "staff", "/admin"
		}
		route("GET", prefix+"/collections", role, func(r *http.Request, u auth.Identity) (any, error) {
			return a.ops.Collections(r.Context(), staff, r.URL.Query().Get("q"), r.URL.Query().Get("category"))
		})
		route("GET", prefix+"/collections/{id}", role, func(r *http.Request, u auth.Identity) (any, error) {
			return a.ops.Collection(r.Context(), chi.URLParam(r, "id"), staff)
		})
	}
	route("GET", "/admin/terms", "staff", func(r *http.Request, u auth.Identity) (any, error) { return a.ops.Terms(r.Context()) })
	route("POST", "/admin/terms", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		var in operations.Term
		if decodeOp(r, &in) != nil {
			return nil, errBody
		}
		return nil, a.ops.SaveTerm(r.Context(), u.ID, in)
	})
	route("GET", "/admin/catalog-assets", "staff", func(r *http.Request, u auth.Identity) (any, error) { return a.ops.Assets(r.Context()) })
	route("PUT", "/admin/catalog-assets/{id}/terms", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		var in operations.Binding
		if decodeOp(r, &in) != nil {
			return nil, errBody
		}
		return nil, a.ops.Bind(r.Context(), u.ID, chi.URLParam(r, "id"), in)
	})
	for _, publish := range []bool{false, true} {
		path := "/admin/collections"
		if publish {
			path += "/{id}/publish"
		}
		route("POST", path, "staff", func(r *http.Request, u auth.Identity) (any, error) {
			var in operations.Collection
			if decodeOp(r, &in) != nil {
				return nil, errBody
			}
			if publish {
				in.ID = chi.URLParam(r, "id")
			}
			id, e := a.ops.SaveCollection(r.Context(), u.ID, in, publish)
			return map[string]string{"id": id}, e
		})
	}
	route("GET", "/admin/version-reviews", "staff", func(r *http.Request, u auth.Identity) (any, error) { return a.ops.Pending(r.Context()) })
	route("POST", "/reports", "user", func(r *http.Request, u auth.Identity) (any, error) {
		var in operations.Report
		if decodeOp(r, &in) != nil {
			return nil, errBody
		}
		id, e := a.ops.Report(r.Context(), u.ID, in)
		return map[string]string{"id": id}, e
	})
	for _, staff := range []bool{false, true} {
		role, path := "user", "/me/reports"
		if staff {
			role, path = "staff", "/admin/reports"
		}
		for _, detail := range []bool{false, true} {
			p := path
			if detail {
				p += "/{id}"
			}
			route("GET", p, role, func(r *http.Request, u auth.Identity) (any, error) {
				q := r.URL.Query()
				out, e := a.ops.Reports(r.Context(), u.ID, staff, chi.URLParam(r, "id"), q)
				if e != nil {
					return nil, e
				}
				if detail {
					if len(out) == 0 {
						return nil, sql.ErrNoRows
					}
					timeline, err := a.ops.ReportHistory(r.Context(), chi.URLParam(r, "id"), staff)
					if err != nil {
						return nil, err
					}
					out[0]["history"] = timeline
					return out[0], nil
				}
				return out, nil
			})
		}
	}
	route("POST", "/admin/reports/{id}/actions", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		var in operations.Decision
		if decodeOp(r, &in) != nil {
			return nil, errBody
		}
		if in.Action == "end" && u.Role != "admin" {
			return nil, errAdmin
		}
		var end operations.EndRoom
		if a.rooms != nil {
			end = func(ctx context.Context, id, user, op, note string) error {
				_, e := a.rooms.ForceEnd(ctx, id, user, op, note)
				return e
			}
		}
		asset, e := a.ops.Decide(r.Context(), u.ID, u.Role, chi.URLParam(r, "id"), in, end)
		if e == nil && asset != "" && a.rooms != nil {
			if err := a.rooms.MediaChanged(r.Context(), asset); err != nil {
				slog.Warn("room refresh pending")
			}
		}
		return nil, e
	})
	route("GET", "/admin/statistics", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		q := r.URL.Query()
		var from, to int64
		var e error
		if q.Has("from_ms") || q.Has("to_ms") {
			if from, e = strconv.ParseInt(q.Get("from_ms"), 10, 64); e != nil {
				return nil, errBody
			}
			if to, e = strconv.ParseInt(q.Get("to_ms"), 10, 64); e != nil {
				return nil, errBody
			}
		}
		return a.ops.Stats(r.Context(), from, to)
	})
	route("GET", "/me/room-limits", "user", func(r *http.Request, u auth.Identity) (any, error) {
		p, e := a.ops.Rules(r.Context())
		return map[string]int{"room_capacity": p.Capacity, "invite_hours": p.Hours, "owner_rooms": p.Rooms}, e
	})
	route("GET", "/me/storage-usage", "user", func(r *http.Request, u auth.Identity) (any, error) { return a.ops.Usage(r.Context(), u.ID) })
	route("GET", "/admin/rules", "admin", func(r *http.Request, u auth.Identity) (any, error) { return a.ops.Rules(r.Context()) })
	for _, preview := range []bool{true, false} {
		method, path := "PATCH", "/admin/rules"
		if preview {
			method, path = "POST", "/admin/rules/preview"
		}
		route(method, path, "admin", func(r *http.Request, u auth.Identity) (any, error) {
			var in operations.Rules
			if decodeOp(r, &in) != nil {
				return nil, errBody
			}
			return a.ops.ChangeRules(r.Context(), u.ID, in, preview)
		})
	}
}
func decodeOp(r *http.Request, in any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 65536))
	dec.DisallowUnknownFields()
	if e := dec.Decode(in); e != nil {
		return e
	}
	if e := dec.Decode(new(any)); e != io.EOF {
		return errBody
	}
	return nil
}

func (a accountEndpoints) versionRoutes(r chi.Router) {
	r.Get("/media/{id}/versions", a.mediaAction(func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
		v, e := a.media.Versions(r.Context(), viewer(u), chi.URLParam(r, "id"))
		if e == nil {
			sendJSON(w, 200, v)
		}
		return e
	}))
	writes := r.With(a.checkCSRF)
	writes.Post("/media/{id}/versions", a.mediaAction(func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
		var in catalog.Replacement
		if !readBoundedJSON(w, r, &in, 8192) {
			return nil
		}
		id, e := a.media.Replace(r.Context(), u.ID, chi.URLParam(r, "id"), in)
		if e == nil {
			sendJSON(w, 201, map[string]string{"version_id": id})
		}
		return e
	}))
	writes.Post("/media/{id}/versions/{version}/{action}", a.mediaAction(func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
		var c catalog.Command
		if !readBoundedJSON(w, r, &c, 8192) {
			return nil
		}
		id := chi.URLParam(r, "id")
		e := a.media.VersionAction(r.Context(), viewer(u), id, chi.URLParam(r, "version"), chi.URLParam(r, "action"), c)
		if e == nil {
			if a.rooms != nil {
				if err := a.rooms.MediaChanged(r.Context(), id); err != nil {
					slog.Warn("room refresh pending")
				}
			}
			w.WriteHeader(204)
		}
		return e
	}))
}

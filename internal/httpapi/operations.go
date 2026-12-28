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
	"strings"
	"syncroom/internal/auth"
	"syncroom/internal/bilibili"
	"syncroom/internal/catalog"
	"syncroom/internal/operations"
	"syncroom/internal/playback"
	"syncroom/internal/room"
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
					sendCodedError(w, 403, "FORBIDDEN", "当前账号无权执行此操作")
					return
				}
			}
			if a.ops == nil {
				sendCodedError(w, 503, "DEPENDENCY_UNAVAILABLE", "运营服务尚未连接数据库")
				return
			}
			data, e := fn(r, u)
			var dbErr *mysql.MySQLError
			var roomErr *room.Fault
			var playbackErr *playback.Fault
			var learningErr *operations.LearningPlaybackUnavailableError
			var bilibiliErr *bilibili.Error
			switch {
			case e == nil:
				if data == nil {
					w.WriteHeader(204)
				} else {
					sendJSON(w, 200, data)
				}
			case errors.Is(e, errAdmin):
				sendCodedError(w, 403, "FORBIDDEN", "仅管理员可强制结束房间")
			case errors.Is(e, operations.ErrAdminForbidden):
				sendCodedError(w, 403, "FORBIDDEN", "当前账号无权执行此操作")
			case errors.Is(e, operations.ErrReauthFailed):
				sendCodedError(w, 403, "REAUTH_FAILED", "当前管理员密码校验失败，请重试")
			case errors.Is(e, operations.ErrLastAdmin):
				sendCodedError(w, 409, "LAST_ADMIN", "至少需要保留一名有效管理员")
			case errors.Is(e, operations.ErrSelfAction):
				sendCodedError(w, 409, "SELF_ACTION_FORBIDDEN", "不能对当前登录账号执行此操作")
			case errors.Is(e, operations.ErrInvalidState):
				sendCodedError(w, 409, "INVALID_STATE", "当前账号状态不允许执行此操作")
			case errors.Is(e, errBody), errors.Is(e, operations.ErrInput), errors.Is(e, catalog.ErrInput):
				sendCodedError(w, 400, "VALIDATION_FAILED", "请检查填写的内容")
			case errors.Is(e, catalog.ErrUpstream):
				sendCodedError(w, 502, "UPSTREAM_UNAVAILABLE", "TMDB 服务暂时不可用，请稍后重试")
			case errors.Is(e, sql.ErrNoRows):
				sendCodedError(w, 404, "NOT_FOUND", "记录不存在或无权访问")
			case errors.As(e, &learningErr):
				sendCodedError(w, 422, "LEARNING_VIDEO_UNAVAILABLE", learningErr.Reason)
			case errors.As(e, &bilibiliErr):
				status := bilibiliErr.Status
				if status < 400 || status > 599 || status == 499 {
					status = 502
				}
				sendCodedError(w, status, bilibiliErr.Code, bilibiliErr.Message)
			case errors.As(e, &playbackErr):
				sendCodedError(w, playbackErr.Status, playbackErr.Code, playbackErr.Message)
			case errors.Is(e, operations.ErrConflict), errors.As(e, &dbErr) && dbErr.Number == 1062:
				sendCodedError(w, 409, "REVISION_CONFLICT", "记录已变更或名称重复，请刷新后重试")
			case errors.Is(e, operations.ErrRate):
				sendCodedError(w, 429, "RATE_LIMITED", "提交过于频繁，请稍后重试")
			case errors.As(e, &roomErr):
				sendCodedError(w, roomErr.Status, roomErr.Code, roomErr.Message)
			default:
				slog.Warn("operation failed", "route", path, "error", e)
				sendCodedError(w, 503, "DEPENDENCY_UNAVAILABLE", "操作暂时失败，请重试")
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
	route("GET", "/admin/homepage-config", "staff", func(r *http.Request, _ auth.Identity) (any, error) {
		if a.media == nil {
			return nil, errors.New("catalog service unavailable")
		}
		return a.media.HomepageAdmin(r.Context())
	})
	route("PUT", "/admin/homepage-config", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		var in catalog.HomepageConfigUpdate
		if decodeOp(r, &in) != nil {
			return nil, errBody
		}
		return a.ops.SaveHomepageConfig(r.Context(), u.ID, in)
	})
	route("GET", "/admin/terms", "staff", func(r *http.Request, u auth.Identity) (any, error) { return a.ops.Terms(r.Context()) })
	route("GET", "/admin/catalog-sync", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		return a.media.CatalogSyncJobs(r.Context())
	})
	route("POST", "/admin/catalog-sync", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		var in catalog.CatalogSyncInput
		if decodeOp(r, &in) != nil {
			return nil, errBody
		}
		return a.media.SubmitCatalogSync(r.Context(), in)
	})
	route("GET", "/admin/catalog-sync/search", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		q := r.URL.Query()
		page := 1
		if raw := strings.TrimSpace(q.Get("page")); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil {
				return nil, catalog.ErrInput
			}
			page = parsed
		}
		return a.media.SearchCatalogCandidates(r.Context(), catalog.CatalogSearchInput{
			Provider: q.Get("provider"), Type: catalog.WorkType(q.Get("type")),
			Query: q.Get("query"), Page: page,
		})
	})
	route("POST", "/admin/catalog-sync/import", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		var in catalog.CatalogImportInput
		if decodeOp(r, &in) != nil {
			return nil, errBody
		}
		return a.media.ImportCatalogSelection(r.Context(), in)
	})
	route("GET", "/admin/learning-resources", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		return a.ops.LearningResources(r.Context(), r.URL.Query())
	})
	route("GET", "/admin/bilibili/search", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		page := 1
		if raw := strings.TrimSpace(r.URL.Query().Get("page")); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil {
				return nil, operations.ErrInput
			}
			page = parsed
		}
		return a.ops.SearchBilibili(r.Context(), r.URL.Query().Get("q"), page)
	})
	route("POST", "/admin/bilibili/preview", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		var in struct {
			URL string `json:"url"`
		}
		if decodeOp(r, &in) != nil {
			return nil, errBody
		}
		return a.ops.PreviewBilibili(r.Context(), in.URL)
	})
	route("POST", "/admin/bilibili/episodes", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		var in struct {
			BVID string `json:"bvid"`
			Page int    `json:"page"`
		}
		if decodeOp(r, &in) != nil {
			return nil, errBody
		}
		return a.ops.ListBilibiliEpisodes(r.Context(), in.BVID, in.Page)
	})
	route("POST", "/admin/learning-resources/import-bilibili", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		var in operations.BilibiliImportInput
		if decodeOpLimit(r, &in, 1<<20) != nil {
			return nil, errBody
		}
		return a.ops.ImportBilibili(r.Context(), u.ID, in)
	})
	route("POST", "/admin/learning-resources/{id}/verify-playback", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		return a.ops.VerifyBilibiliPlayback(r.Context(), u.ID, chi.URLParam(r, "id"))
	})
	route("PATCH", "/admin/learning-resources/collections/{id}", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		var in operations.LearningResourceUpdate
		if decodeOp(r, &in) != nil {
			return nil, errBody
		}
		return a.ops.UpdateLearningCollection(r.Context(), u.ID, chi.URLParam(r, "id"), in)
	})
	route("PUT", "/admin/learning-resources/collections/{id}/tags", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		var in operations.LearningResourceTagsUpdate
		if decodeOp(r, &in) != nil {
			return nil, errBody
		}
		return a.ops.UpdateLearningCollectionTags(r.Context(), u.ID, chi.URLParam(r, "id"), in)
	})
	route("GET", "/learning-resources", "public", func(r *http.Request, u auth.Identity) (any, error) {
		return a.ops.PublicLearningResources(r.Context(), r.URL.Query())
	})
	route("GET", "/learning-resources/collections/{id}", "public", func(r *http.Request, u auth.Identity) (any, error) {
		return a.ops.PublicLearningCollection(r.Context(), chi.URLParam(r, "id"))
	})
	route("GET", "/learning-resources/{id}/playback", "public", func(r *http.Request, u auth.Identity) (any, error) {
		return a.ops.PublicLearningPlayback(r.Context(), chi.URLParam(r, "id"))
	})
	route("POST", "/learning-resources/{id}/room", "user", func(r *http.Request, u auth.Identity) (any, error) {
		return a.openLearningRoom(r.Context(), u.ID, chi.URLParam(r, "id"))
	})
	route("GET", "/admin/learning-sync-jobs", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		return a.ops.LearningSyncJobs(r.Context())
	})
	route("POST", "/admin/learning-sync", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		var in operations.LearningSyncInput
		if decodeOp(r, &in) != nil {
			return nil, errBody
		}
		return a.ops.SyncLearningResources(r.Context(), u.ID, in)
	})
	route("PATCH", "/admin/learning-resources/{id}", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		var in operations.LearningResourceUpdate
		if decodeOp(r, &in) != nil {
			return nil, errBody
		}
		return a.ops.UpdateLearningResource(r.Context(), u.ID, chi.URLParam(r, "id"), in)
	})
	route("PUT", "/admin/learning-resources/{id}/tags", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		var in operations.LearningResourceTagsUpdate
		if decodeOp(r, &in) != nil {
			return nil, errBody
		}
		return a.ops.UpdateLearningResourceTags(r.Context(), u.ID, chi.URLParam(r, "id"), in)
	})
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
	route("GET", "/admin/overview", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		days := 7
		if raw := r.URL.Query().Get("days"); raw != "" {
			var e error
			if days, e = strconv.Atoi(raw); e != nil {
				return nil, errBody
			}
		}
		return a.ops.AdminOverview(r.Context(), days)
	})
	route("GET", "/admin/users", "admin", func(r *http.Request, u auth.Identity) (any, error) {
		return a.ops.AdminUsers(r.Context(), r.URL.Query())
	})
	route("GET", "/admin/users/{id}", "admin", func(r *http.Request, u auth.Identity) (any, error) {
		return a.ops.AdminUser(r.Context(), chi.URLParam(r, "id"))
	})
	route("GET", "/admin/staff", "staff", func(r *http.Request, u auth.Identity) (any, error) {
		return a.ops.AdminStaff(r.Context())
	})
	route("PATCH", "/admin/users/{id}", "admin", func(r *http.Request, u auth.Identity) (any, error) {
		var in operations.AdminUserAction
		if decodeOp(r, &in) != nil {
			return nil, errBody
		}
		id := chi.URLParam(r, "id")
		result, e := a.ops.AdminUpdateUser(r.Context(), u.ID, id, in)
		if e == nil && a.security != nil {
			a.security.disconnect(id, "")
		}
		return result, e
	})
	route("GET", "/admin/audit-logs", "admin", func(r *http.Request, u auth.Identity) (any, error) {
		return a.ops.AdminAuditLogs(r.Context(), r.URL.Query())
	})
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
				if !detail && staff {
					return a.ops.AdminReports(r.Context(), u.ID, chi.URLParam(r, "id"), q)
				}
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
				var roomErr *room.Fault
				if errors.As(e, &roomErr) && roomErr.Code == "ROOM_CLOSED" {
					return nil
				}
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
	return decodeOpLimit(r, in, 65536)
}

func decodeOpLimit(r *http.Request, in any, limit int64) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, limit))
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

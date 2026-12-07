package httpapi

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-sql-driver/mysql"
	cos "github.com/tencentyun/cos-go-sdk-v5"

	"syncroom/internal/auth"
	"syncroom/internal/catalog"
	"syncroom/internal/storage"
)

type mediaAction func(http.ResponseWriter, *http.Request, auth.Identity) error

func (a accountEndpoints) mediaAction(action mediaAction) http.HandlerFunc {
	return a.mediaHandler(false, action)
}

func (a accountEndpoints) mediaHandler(optional bool, action mediaAction) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		var user auth.Identity
		if !optional || a.sessions.GetString(r.Context(), "user_id") != "" {
			var ok bool
			user, ok = a.identity(w, r)
			if !ok {
				return
			}
		}
		if a.media == nil {
			sendError(w, 503, "视频服务尚未配置 COS")
			return
		}
		err := action(w, r, user)
		var quota *catalog.QuotaError
		switch {
		case errors.As(err, &quota):
			sendJSON(w, 409, map[string]any{"code": "STORAGE_QUOTA", "message": "剩余存储空间不足", "remaining_bytes": quota.Remaining})
		case errors.Is(err, catalog.ErrFileLimit):
			sendError(w, 413, "单文件超过上传上限")
		case err == nil:
		case errors.Is(err, sql.ErrNoRows):
			sendError(w, 404, "视频不存在或无权访问")
		case errors.Is(err, catalog.ErrInput):
			sendError(w, 400, "提交内容无效，请检查填写的信息")
		case errors.Is(err, catalog.ErrSize):
			sendError(w, 422, "文件大小不符或超出上传上限")
		case errors.Is(err, catalog.ErrState):
			sendError(w, 409, "视频状态已变化，请刷新片库")
		case errors.Is(err, catalog.ErrIncomplete):
			sendError(w, 409, "仍有分块未上传，请继续上传")
		case errors.Is(err, catalog.ErrExpired):
			sendError(w, 409, "上传会话已过期，请重新选择原文件继续上传")
		case errors.Is(err, storage.ErrUnsupported):
			sendError(w, 422, "请使用 H.264 视频、AAC 音频或无音轨的 MP4")
		case errors.Is(err, storage.ErrProbe):
			sendError(w, 503, "媒体校验暂不可用，请重试或联系管理员检查 ffprobe 和播放域名")
		default:
			sendMediaServiceError(w, r, err)
		}
	}
}

func sendMediaServiceError(w http.ResponseWriter, r *http.Request, err error) {
	fields := []any{"route", chi.RouteContext(r.Context()).RoutePattern(), "error_type", fmt.Sprintf("%T", err)}
	var cosErr *cos.ErrorResponse
	var dbErr *mysql.MySQLError
	switch {
	case errors.As(err, &cosErr):
		fields = append(fields, "cos_code", cosErr.Code)
		if response := cosErr.Response; response != nil {
			fields = append(fields, "cos_status", response.StatusCode, "cos_request_id", response.Header.Get("X-Cos-Request-Id"))
		}
	case errors.As(err, &dbErr):
		fields = append(fields, "mysql_code", dbErr.Number)
	}
	// Raw SDK errors may contain a signed URL or other access credentials.
	slog.WarnContext(r.Context(), "media service request failed", fields...)
	if cosErr != nil && cosErr.Code == "AccessDenied" {
		sendJSON(w, http.StatusServiceUnavailable, map[string]string{
			"code": "COS_ACCESS_DENIED", "message": "COS 拒绝了视频服务请求，请检查后端密钥对该存储桶的授权",
		})
		return
	}
	sendError(w, http.StatusServiceUnavailable, "视频服务暂时不可用，请检查存储或数据库配置后重试")
}

func (a accountEndpoints) mediaRoutes(r chi.Router) {
	a.versionRoutes(r)
	a.libraryRoutes(r)
	r.Get("/media", a.mediaAction(func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
		videos, err := a.media.List(r.Context(), u.ID, r.URL.Query().Get("scope") == "library")
		if err == nil {
			sendJSON(w, 200, videos)
		}
		return err
	}))
	r.Get("/media/{id}/cover", a.mediaHandler(true, func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
		link, err := a.media.ReadMedia(r.Context(), viewer(u), chi.URLParam(r, "id"), true, r.URL.Query().Get("review") == "1")
		if err == nil {
			http.Redirect(w, r, link, 302)
		}
		return err
	}))
	r.Group(func(r chi.Router) {
		r.Use(a.checkCSRF)
		r.Post("/media/uploads", a.mediaAction(func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
			var in struct {
				catalog.Metadata
				Size int64  `json:"size_bytes"`
				Hash string `json:"file_sha256"`
			}
			if !readBoundedJSON(w, r, &in, 16384) {
				return nil
			}
			id, err := a.media.Start(r.Context(), u.ID, in.Metadata, in.Size, in.Hash)
			if err == nil {
				sendJSON(w, 201, map[string]string{"version_id": id})
			}
			return err
		}))
		r.Post("/media/sample", a.mediaAction(func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
			if u.Role != "admin" && u.Role != "operator" {
				sendError(w, 403, "仅运营或管理员可登记样片")
				return nil
			}
			var m catalog.Metadata
			if !readBoundedJSON(w, r, &m, 16384) {
				return nil
			}
			id, err := a.media.RegisterSample(r.Context(), u.ID, m)
			if err != nil {
				return err
			}
			if err = a.media.Finish(r.Context(), u.ID, id); err != nil {
				return err
			}
			sendJSON(w, 200, map[string]string{"version_id": id})
			return nil
		}))
		r.Post("/media/{id}/edit", a.mediaAction(func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
			var in struct {
				catalog.Metadata
				Cover []byte `json:"cover,omitempty"`
			}
			if !readBoundedJSON(w, r, &in, 3<<20) {
				return nil
			}
			err := a.media.EditWithCover(r.Context(), u.ID, chi.URLParam(r, "id"), in.Metadata, in.Cover)
			if err == nil {
				w.WriteHeader(204)
			}
			return err
		}))
		r.Post("/media/{id}/cover", a.mediaAction(func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
			data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
			if err != nil {
				sendError(w, 413, "封面最大 2 MiB")
				return nil
			}
			err = a.media.SetCover(r.Context(), u.ID, chi.URLParam(r, "id"), data)
			if err == nil {
				w.WriteHeader(204)
			}
			return err
		}))
		r.Post("/media/{id}/parts", a.mediaAction(func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
			parts, err := a.media.Parts(r.Context(), u.ID, chi.URLParam(r, "id"))
			if err == nil {
				sendJSON(w, 200, map[string]any{"part_size": catalog.PartSize, "completed": parts})
			}
			return err
		}))
		r.Post("/media/{id}/part-url", a.mediaAction(func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
			var in struct {
				Number int    `json:"part_number"`
				MD5    string `json:"content_md5"`
			}
			if !readBoundedJSON(w, r, &in, 16384) {
				return nil
			}
			link, err := a.media.PartURL(r.Context(), u.ID, chi.URLParam(r, "id"), in.Number, in.MD5)
			if err == nil {
				sendJSON(w, 200, map[string]string{"url": link})
			}
			return err
		}))
		r.Post("/media/{id}/complete", a.mediaAction(func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
			err := a.media.Finish(r.Context(), u.ID, chi.URLParam(r, "id"))
			if err == nil {
				w.WriteHeader(204)
			}
			return err
		}))
		r.Post("/media/{id}/playback-url", a.mediaAction(func(w http.ResponseWriter, r *http.Request, u auth.Identity) error {
			var link string
			var err error
			if roomID := r.URL.Query().Get("room_id"); roomID != "" {
				link, err = a.media.RoomPlayback(r.Context(), u.ID, roomID, chi.URLParam(r, "id"), r.URL.Query().Get("personal") == "1")
			} else {
				link, err = a.media.ReadMedia(r.Context(), viewer(u), chi.URLParam(r, "id"), false, r.URL.Query().Get("review") == "1")
			}
			if err == nil {
				sendJSON(w, 200, map[string]any{"url": link, "expires_at_ms": time.Now().Add(storage.URLTTL).UnixMilli()})
			}
			return err
		}))
	})
}

package httpapi

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"syncroom/internal/catalog"
)

func (a accountEndpoints) discoverRoutes(r chi.Router) {
	r.Get("/catalog-works", a.discoverHandler(func(w http.ResponseWriter, r *http.Request) error {
		q := r.URL.Query()
		page := 1
		if q.Has("page") {
			var err error
			page, err = strconv.Atoi(q.Get("page"))
			if err != nil {
				return catalog.ErrInput
			}
		}
		yearFrom := 0
		yearTo := 0
		if q.Has("year") {
			var err error
			yearFrom, err = strconv.Atoi(q.Get("year"))
			if err != nil {
				return catalog.ErrInput
			}
			yearTo = yearFrom
		}
		if q.Has("year_from") {
			var err error
			if yearFrom, err = strconv.Atoi(q.Get("year_from")); err != nil {
				return catalog.ErrInput
			}
		}
		if q.Has("year_to") {
			var err error
			if yearTo, err = strconv.Atoi(q.Get("year_to")); err != nil {
				return catalog.ErrInput
			}
		}
		result, err := a.media.Discover(r.Context(), catalog.DiscoverFilter{
			Type: q.Get("type"), Keyword: q.Get("q"), Genre: q.Get("genre"), Region: q.Get("region"),
			Status: q.Get("status"), Sort: q.Get("sort"), YearFrom: yearFrom, YearTo: yearTo, Page: page,
		})
		if err == nil {
			sendJSON(w, http.StatusOK, result)
		}
		return err
	}))
	r.Get("/home", a.discoverHandler(func(w http.ResponseWriter, r *http.Request) error {
		result, err := a.media.Home(r.Context())
		if err == nil {
			sendJSON(w, http.StatusOK, result)
		}
		return err
	}))
	r.Get("/catalog-works/{id}", a.discoverHandler(func(w http.ResponseWriter, r *http.Request) error {
		result, err := a.media.WorkDetail(r.Context(), chi.URLParam(r, "id"))
		if err == nil {
			sendJSON(w, http.StatusOK, result)
		}
		return err
	}))
}

func (a accountEndpoints) discoverHandler(action func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if a.media == nil {
			sendError(w, http.StatusServiceUnavailable, "目录服务尚未连接数据库")
			return
		}
		err := action(w, r)
		switch {
		case err == nil:
		case errors.Is(err, sql.ErrNoRows):
			sendError(w, http.StatusNotFound, "作品不存在或暂未收录")
		case errors.Is(err, catalog.ErrInput):
			sendError(w, http.StatusBadRequest, "筛选条件无效，请检查后重试")
		default:
			sendError(w, http.StatusServiceUnavailable, "目录服务暂时不可用，请稍后重试")
		}
	}
}

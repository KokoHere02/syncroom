package httpapi

import (
	"io"
	"log/slog"
	"net/http"

	"github.com/alexedwards/scs/v2"
	"github.com/go-chi/chi/v5"
	"syncroom/internal/auth"
	"syncroom/internal/catalog"
	"syncroom/internal/room"
)

// NewRouter registers the public HTTP endpoints.
func NewRouter(accounts *auth.Accounts, sessions *scs.SessionManager) http.Handler {
	return NewMediaRouter(accounts, sessions, nil)
}

func NewMediaRouter(accounts *auth.Accounts, sessions *scs.SessionManager, media *catalog.Service) http.Handler {
	return NewRoomRouter(accounts, sessions, media, nil)
}
func NewRoomRouter(accounts *auth.Accounts, sessions *scs.SessionManager, media *catalog.Service, rooms *room.Service) http.Handler {
	router := chi.NewRouter()
	router.Get("/api/v1/health", health)
	endpoints := accountEndpoints{accounts: accounts, sessions: sessions, media: media, rooms: rooms}
	router.Get("/ws/rooms/{id}", endpoints.roomSocket)
	router.Route("/api/v1", endpoints.routes)
	return router
}

func health(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if _, err := io.WriteString(w, `{"status":"ok"}`); err != nil {
		slog.Warn("write health response", "error", err)
	}
}

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/alexedwards/scs/mysqlstore"
	"github.com/alexedwards/scs/v2"

	"syncroom/internal/auth"
	"syncroom/internal/httpapi"
	"syncroom/internal/room"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "HTTP listen address")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *addr); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, addr string) error {
	db, err := openDatabase(ctx)
	if err != nil {
		return err
	}
	var accounts *auth.Accounts
	var sessions *scs.SessionManager
	if db != nil {
		defer db.Close()
		accounts, err = auth.NewAccounts(db)
		if err != nil {
			return err
		}
		secure := true
		if value := os.Getenv("SESSION_COOKIE_SECURE"); value != "" {
			secure, err = strconv.ParseBool(value)
			if err != nil {
				return errors.New("invalid SESSION_COOKIE_SECURE")
			}
		}
		store := mysqlstore.New(db)
		defer store.StopCleanup()
		sessions = scs.New()
		sessions.Store = store
		sessions.HashTokenInStore = true
		sessions.IdleTimeout = 2 * time.Hour
		sessions.Lifetime = 7 * 24 * time.Hour
		sessions.Cookie.Name = "syncroom_session"
		sessions.Cookie.Secure = secure
		if secure {
			sessions.Cookie.Name = "__Host-syncroom"
		}
		sessions.ErrorFunc = httpapi.SessionError
	} else {
		slog.Warn("login unavailable until DB_USER is configured in .env")
	}
	media, err := mediaService(db)
	if err != nil {
		return err
	}
	if media != nil {
		workerCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); media.RecoverChecks(workerCtx) }()
		defer func() { cancel(); <-done }()
	}
	var rooms *room.Service
	if db != nil {
		limit := 3
		if raw := os.Getenv("ROOM_OWNER_LIMIT"); raw != "" {
			limit, err = strconv.Atoi(raw)
			if err != nil || limit < 1 {
				return errors.New("invalid ROOM_OWNER_LIMIT")
			}
		}
		key, err := roomKey()
		if err != nil {
			return err
		}
		rooms = room.New(db, limit, key)
		if err = rooms.RecoverPeerPlayback(ctx); err != nil {
			return fmt.Errorf("recover peer playback: %w", err)
		}
		workerCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); rooms.RunExpiry(workerCtx) }()
		defer func() { cancel(); <-done }()
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	server := &http.Server{
		BaseContext:       func(net.Listener) context.Context { return ctx },
		Handler:           httpapi.NewRoomRouter(accounts, sessions, media, rooms),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       time.Minute,
	}
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- server.Serve(listener)
	}()
	slog.Info("server listening", "address", listener.Addr().String())

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shut down server: %w", err)
	}
	if err := <-serveErr; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

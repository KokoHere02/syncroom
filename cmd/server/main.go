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
	"github.com/joho/godotenv"

	"syncroom/internal/auth"
	"syncroom/internal/bilibili"
	"syncroom/internal/catalog"
	"syncroom/internal/httpapi"
	"syncroom/internal/operations"
	"syncroom/internal/personal"
	"syncroom/internal/playback"
	"syncroom/internal/room"
)

func main() {
	_ = godotenv.Load()
	listenAddr := "127.0.0.1:8083"
	if configured := os.Getenv("SYNCROOM_ADDR"); configured != "" {
		listenAddr = configured
	}
	addr := flag.String("addr", listenAddr, "HTTP listen address")
	recoveryUser := flag.String("recover-user", "", "issue a one-time reset link after manual identity verification (user UUID)")
	ticket := flag.String("recovery-ticket", "", "manual verification ticket reference")
	bootstrapAdmin := flag.Bool("bootstrap-admin", false, "create the initial administrator account and exit")
	adminUsername := flag.String("admin-username", "admin", "initial administrator username")
	adminNickname := flag.String("admin-nickname", "管理员", "initial administrator nickname")
	adminTicket := flag.String("admin-ticket", "", "manual approval ticket reference for -bootstrap-admin")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *bootstrapAdmin {
		if *recoveryUser != "" {
			slog.Error("cannot combine -bootstrap-admin with -recover-user")
			os.Exit(1)
		}
		result, err := bootstrapInitialAdmin(ctx, auth.InitialAdminInput{
			Username: *adminUsername,
			Nickname: *adminNickname,
			Ticket:   *adminTicket,
		})
		if err != nil {
			switch {
			case errors.Is(err, auth.ErrAdminExists):
				slog.Error("an active administrator already exists")
			case errors.Is(err, auth.ErrUnavailableIdentifier):
				slog.Error("administrator username is already in use")
			case errors.Is(err, auth.ErrBootstrapInput):
				slog.Error("invalid administrator details; check username, nickname, password, and -admin-ticket")
			default:
				slog.Error("cannot create initial administrator", "error", err)
			}
			os.Exit(1)
		}
		slog.Info("initial administrator created", "user_id", result.ID, "username", result.Username, "nickname", result.Nickname)
		return
	}
	if *recoveryUser != "" {
		if *ticket == "" {
			slog.Error("recovery ticket required")
			os.Exit(1)
		}
		if err := manualRecovery(ctx, *recoveryUser, *ticket); err != nil {
			slog.Error("cannot issue recovery link")
			os.Exit(1)
		}
		return
	}
	if err := run(ctx, *addr); err != nil {
		slog.Error("server stopped", "error", err)
		os.Exit(1)
	}
}

func bootstrapInitialAdmin(ctx context.Context, input auth.InitialAdminInput) (auth.InitialAdminResult, error) {
	db, err := openDatabase(ctx)
	if err != nil {
		return auth.InitialAdminResult{}, err
	}
	if db == nil {
		return auth.InitialAdminResult{}, errors.New("database required")
	}
	defer db.Close()
	password, ok := os.LookupEnv("SYNCROOM_ADMIN_PASSWORD")
	_ = os.Unsetenv("SYNCROOM_ADMIN_PASSWORD")
	if !ok || password == "" {
		return auth.InitialAdminResult{}, errors.New("SYNCROOM_ADMIN_PASSWORD is required")
	}
	accounts, err := auth.NewAccounts(db)
	if err != nil {
		return auth.InitialAdminResult{}, err
	}
	input.Password = password
	return accounts.CreateInitialAdmin(ctx, input)
}

func manualRecovery(ctx context.Context, user, ticket string) error {
	db, e := openDatabase(ctx)
	if e != nil {
		return e
	}
	if db == nil {
		return errors.New("database required")
	}
	defer db.Close()
	a, e := auth.NewAccounts(db)
	if e != nil {
		return e
	}
	link, e := a.ManualReset(ctx, user)
	if e != nil {
		return e
	}
	slog.Info("manual recovery issued", "user_id", user, "ticket", ticket)
	_, e = fmt.Fprintln(os.Stdout, link)
	return e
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
	fileLimit, err := configuredFileLimit()
	if err != nil {
		return err
	}
	media, err := mediaService(db, fileLimit)
	if err != nil {
		return err
	}
	if media != nil {
		workerCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); media.RecoverChecks(workerCtx) }()
		syncDone := make(chan struct{})
		go func() { defer close(syncDone); media.RunCatalogSync(workerCtx) }()
		defer func() { cancel(); <-done; <-syncDone }()
	}
	var ops *operations.Service
	var playbacks *playback.Service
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
		ops = operations.New(db, fileLimit, limit)
		playbacks = playback.New(db)
		bilibiliClient := bilibili.NewFromEnv()
		ops.ConfigureBilibili(bilibiliClient)
		ops.ConfigureLearningPlaybackVerifier(playbacks)
		playbacks.ConfigureBilibili(bilibiliClient)
		rooms = room.New(db, limit, key)
		rooms.ConfigureCatalog(playbacks)
		if err = rooms.ConfigureVoice(os.Getenv("LIVEKIT_URL"), os.Getenv("LIVEKIT_INTERNAL_URL"), os.Getenv("LIVEKIT_API_KEY"), os.Getenv("LIVEKIT_API_SECRET")); err != nil {
			slog.Warn("room voice disabled", "error", err)
		}
		if err = rooms.RecoverPeerPlayback(ctx); err != nil {
			return fmt.Errorf("recover peer playback: %w", err)
		}
		workerCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); rooms.RunExpiry(workerCtx) }()
		voiceDone := make(chan struct{})
		go func() { defer close(voiceDone); rooms.RunVoice(workerCtx) }()
		defer func() { cancel(); <-voiceDone }()
		statsDone := make(chan struct{})
		go func() { defer close(statsDone); ops.Run(workerCtx) }()
		defer func() { cancel(); <-statsDone }()
		healthDone := make(chan struct{})
		go func() { defer close(healthDone); playbacks.RunHealth(workerCtx) }()
		defer func() { cancel(); <-healthDone }()
		defer func() { cancel(); <-done }()
	}
	var space *personal.Service
	if accounts != nil {
		space = personal.New(db)
		workerCtx, cancel := context.WithCancel(ctx)
		mailDone, cleanupDone := make(chan struct{}), make(chan struct{})
		go func() { defer close(mailDone); accounts.RunResetMail(workerCtx) }()
		purge := func(ctx context.Context, user string) error {
			if media != nil {
				return media.PurgeDeletedMedia(ctx, user)
			}
			return catalog.PurgeWithoutStorage(ctx, db, user)
		}
		go func() { defer close(cleanupDone); accounts.RunDeletions(workerCtx, rooms.ArchiveDeletedOwner, purge) }()
		defer func() { cancel(); <-mailDone; <-cleanupDone }()
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}
	server := &http.Server{
		BaseContext:       func(net.Listener) context.Context { return ctx },
		Handler:           httpapi.NewPlatformRouter(accounts, sessions, media, rooms, space, ops, playbacks),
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

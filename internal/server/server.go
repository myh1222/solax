package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/austiecodes/solax/internal/auth"
	"github.com/austiecodes/solax/internal/errs"
	"github.com/austiecodes/solax/internal/server/delivery"
	"github.com/austiecodes/solax/internal/server/hub"
	"github.com/austiecodes/solax/internal/server/model"
	"github.com/austiecodes/solax/internal/server/router"
	"github.com/austiecodes/solax/internal/server/service"
	"github.com/austiecodes/solax/internal/server/stream"
	"github.com/austiecodes/solax/internal/server/workflow"
)

type Config struct {
	Addr   string
	DBPath string
	Secret []byte
}

func Init(ctx context.Context, cfg Config, clientName string) (string, error) {
	return initClient(ctx, cfg, clientName, false)
}

// RecoverInit issues a token when local bootstrap did not save its first token.
func RecoverInit(ctx context.Context, cfg Config, clientName string) (string, error) {
	return initClient(ctx, cfg, clientName, true)
}

func initClient(ctx context.Context, cfg Config, clientName string, recoverOwner bool) (string, error) {
	if err := model.Open(ctx, cfg.DBPath); err != nil {
		return "", err
	}
	defer model.Close()
	owner, err := service.InitOwner(ctx)
	if err != nil && !(recoverOwner && errors.Is(err, errs.ErrConflict)) {
		return "", err
	}
	// An empty owner ID resolves to the owner that already exists.
	token, _, err := auth.CreateClient(ctx, owner.ID, clientName)
	return token, err
}

type App struct {
	Handler http.Handler
	hub     *hub.Hub
	loop    *delivery.Loop
	runner  *workflow.Runner
	log     *slog.Logger
}

func New(secret []byte, log *slog.Logger) *App {
	auth.SetSecret(secret)
	h := hub.New(log)
	st := stream.New()
	loop := delivery.New(h, log)

	service.Send, service.Online, service.Disconnect = h.Send, h.Online, h.Disconnect
	service.Publish = st.Publish
	service.IssueToken = auth.IssueToken
	service.Wake = loop.Kick

	runner := workflow.New(log)
	service.CheckWorkflow = runner.Check
	service.RunWorkflow, service.StopWorkflow, service.WakeWorkflow = runner.Start, runner.Stop, runner.Wake

	return &App{
		Handler: router.New(h, st),
		hub:     h,
		loop:    loop,
		runner:  runner,
		log:     log,
	}
}

func (a *App) Close() {
	a.hub.Close()
	a.runner.Close()
}

func (a *App) Start(ctx context.Context, errc chan<- error) {
	go func() { errc <- a.loop.Run(ctx) }()
	if err := a.runner.Resume(ctx); err != nil {
		a.log.Error("workflow: resume", "err", err)
	}
}

func Serve(ctx context.Context, cfg Config, ln net.Listener, log *slog.Logger) error {
	if err := model.Open(ctx, cfg.DBPath); err != nil {
		ln.Close()
		return err
	}
	defer model.Close()
	app := New(cfg.Secret, log)
	srv := &http.Server{Handler: app.Handler, ReadHeaderTimeout: 10 * time.Second}

	errc := make(chan error, 4)
	app.Start(ctx, errc)
	go func() {
		log.Info("listening", "addr", ln.Addr().String())
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			errc <- err
		}
	}()
	var err error
	select {
	case <-ctx.Done():
	case err = <-errc:
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = errors.Join(err, srv.Shutdown(shutdown))
	app.Close()
	return err
}

func LoadSecret(env, file string) ([]byte, error) {
	if env != "" {
		return []byte(env), nil
	}
	if b, err := os.ReadFile(file); err == nil && len(b) >= 32 {
		return b, nil
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	secret := []byte(hex.EncodeToString(raw[:]))
	return secret, os.WriteFile(file, secret, 0o600)
}

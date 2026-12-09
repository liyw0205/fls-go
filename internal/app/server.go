package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/httpapi"
	"fls-go/internal/operations"
	"fls-go/internal/platform"
	"fls-go/internal/store"
)

func Run(ctx context.Context, cfg Config, logger *slog.Logger) error {
	if err := os.MkdirAll(cfg.DataDir, 0700); err != nil {
		return err
	}
	lock, err := platform.AcquireLock(filepath.Join(cfg.DataDir, "instance.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	dataRoot, err := os.OpenRoot(cfg.DataDir)
	if err != nil {
		return err
	}
	err = lock.Verify(dataRoot, "instance.lock")
	dataRoot.Close()
	if err != nil {
		return err
	}
	if cfg.InstallationRoot != "" {
		if err := platform.CheckInstallationReady(cfg.InstallationRoot); err != nil {
			return err
		}
	}
	database, err := store.Open(ctx, cfg.DataDir)
	if err != nil {
		return err
	}
	defer database.Close()
	authentication, err := auth.New(ctx, database, cfg.DataDir)
	if err != nil {
		return err
	}
	receipts := operations.New(database)
	if err := receipts.Recover(ctx); err != nil {
		return err
	}
	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	identity := make([]byte, 16)
	if _, err := rand.Read(identity); err != nil {
		return err
	}
	server := &http.Server{Handler: httpapi.NewRouter(hex.EncodeToString(identity), time.Now(), authentication, receipts), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	logger.Info("listening", "address", listener.Addr().String())
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := server.Shutdown(shutdown)
		if err != nil {
			err = errors.Join(err, server.Close())
		}
		serveErr := <-done
		if errors.Is(serveErr, http.ErrServerClosed) {
			serveErr = nil
		}
		return errors.Join(err, serveErr)
	}
}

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
	"fls-go/internal/jobs"
	"fls-go/internal/onboarding"
	"fls-go/internal/operations"
	"fls-go/internal/platform"
	"fls-go/internal/scheduler"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
	"fls-go/internal/video"
)

func Run(ctx context.Context, cfg Config, logger *slog.Logger) (runErr error) {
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
	taskService := tasks.New(database, receipts)
	jobService, err := jobs.New(database, receipts, jobs.Options{})
	if err != nil {
		return err
	}
	if err = jobService.Register("tasks.bulk", taskService.BulkHandler); err != nil {
		return err
	}
	if err = jobService.RegisterReconciler("tasks.bulk", taskService.ReconcileBulk); err != nil {
		return err
	}
	if err = taskService.RegisterPreviews(true); err != nil {
		return err
	}
	schedulerRuntime, err := scheduler.NewRuntime(func(ctx context.Context) ([]scheduler.Task, error) {
		page, err := taskService.List(ctx, 1, 100, "", "", nil)
		if err != nil {
			return nil, err
		}
		items := make([]scheduler.Task, 0, page.Total)
		appendPage := func(tasks []tasks.Task) {
			for _, task := range tasks {
				items = append(items, scheduler.Task{ID: task.ID, Name: task.Name, Cron: task.Cron, Enabled: task.Enabled})
			}
		}
		appendPage(page.Items)
		for page.Page*page.PageSize < page.Total {
			page.Page++
			next, listErr := taskService.List(ctx, page.Page, page.PageSize, "", "", nil)
			if listErr != nil {
				return nil, listErr
			}
			appendPage(next.Items)
		}
		return items, nil
	}, time.Local, 0)
	if err != nil {
		return err
	}
	if err := schedulerRuntime.Start(ctx, time.Minute); err != nil {
		return err
	}
	if err := jobService.Recover(ctx); err != nil {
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
	if err = jobService.Start(); err != nil {
		return err
	}
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		stopErr := jobService.Stop(shutdown)
		if stopErr != nil {
			logger.Error("job shutdown incomplete", "code", "workers_pending")
		}
		// Never release the database or instance lock while an executor still runs.
		jobService.Wait()
		runErr = errors.Join(runErr, stopErr)
	}()
	server := &http.Server{Handler: httpapi.NewRouter(hex.EncodeToString(identity), time.Now(), authentication, receipts, httpapi.Services{Tasks: taskService, Jobs: jobService, Scheduler: schedulerRuntime, Video: video.New(database, receipts), Onboarding: onboarding.New(database, receipts)}), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	server.BaseContext = func(listener net.Listener) context.Context {
		return httpapi.WithSetupListener(context.Background(), listener.Addr())
	}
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

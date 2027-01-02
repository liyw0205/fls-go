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
	"sync/atomic"
	"time"

	"fls-go/internal/apitokens"
	"fls-go/internal/auth"
	"fls-go/internal/backupweb"
	"fls-go/internal/bots"
	"fls-go/internal/chrootenv"
	"fls-go/internal/cleanup"
	"fls-go/internal/dependencies"
	"fls-go/internal/envmanage"
	"fls-go/internal/files"
	"fls-go/internal/httpapi"
	"fls-go/internal/jobs"
	"fls-go/internal/legacyimport"
	"fls-go/internal/logmanage"
	"fls-go/internal/notify"
	"fls-go/internal/onboarding"
	"fls-go/internal/onlinescripts"
	"fls-go/internal/operations"
	"fls-go/internal/panelsettings"
	"fls-go/internal/panelupdate"
	"fls-go/internal/platform"
	"fls-go/internal/proxies"
	"fls-go/internal/runner"
	"fls-go/internal/scheduler"
	"fls-go/internal/servicecontrol"
	"fls-go/internal/serviceproxy"
	"fls-go/internal/store"
	"fls-go/internal/subscriptions"
	"fls-go/internal/tasks"
	"fls-go/internal/webhooks"

	"golang.org/x/net/http2"
)

func Run(ctx context.Context, cfg Config, logger *slog.Logger) (runErr error) {
	serviceMode := os.Getenv("FLS_GO_SERVICE_MODE")
	if serviceMode != "" {
		return run(ctx, cfg, logger, nil)
	}
	// Unmanaged `serve`: loop in-process on restart requests so restores and
	// service restart work even without systemd supervision.
	for {
		err := run(ctx, cfg, logger, nil)
		if errors.Is(err, servicecontrol.ErrRestart) && ctx.Err() == nil {
			logger.Info("restarting service in-process")
			continue
		}
		return err
	}
}

func RunWithReady(ctx context.Context, cfg Config, logger *slog.Logger, ready func()) (runErr error) {
	return run(ctx, cfg, logger, ready)
}

func run(ctx context.Context, cfg Config, logger *slog.Logger, ready func()) (runErr error) {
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
	if err := cfg.saveDefaultListen(); err != nil {
		return err
	}
	appliedRestore, err := store.ApplyPendingBusinessRestore(ctx, cfg.DataDir)
	if err != nil {
		return err
	}
	database, err := store.Open(ctx, cfg.DataDir)
	if err != nil {
		return err
	}
	defer database.Close()
	if err := legacyimport.CheckFilesReady(ctx, database); err != nil {
		return err
	}
	// Senders capture their transport when constructed, including the login sender.
	proxyMgr := serviceproxy.New(database)
	notify.SetProxyProvider(proxyMgr.SenderTransport)
	bots.SetProxyProvider(proxyMgr.SenderTransport)
	defer notify.SetProxyProvider(nil)
	defer bots.SetProxyProvider(nil)
	authentication, err := auth.New(ctx, database, cfg.DataDir)
	if err != nil {
		return err
	}
	if !cfg.ManualSetup {
		_, _, generated, err := authentication.EnsureInitialAccount(ctx, cfg.DataDir)
		if err != nil {
			return err
		}
		if generated {
			logger.Info("Initial administrator account created. Read the password on this device.", "file", filepath.Join(cfg.DataDir, auth.InitialCredentialsFileName))
		}
	}
	receipts := operations.New(database)
	taskService := tasks.New(database, receipts)
	proxyService := proxies.New(database, receipts)
	notifyService := notify.New(database, receipts)
	apiTokens := apitokens.New(database)
	botService := bots.New(database, receipts)
	llmService := bots.NewLLMService(database)
	botService.SetLLMService(llmService)
	notifyService.SetBotSender(botService)
	jobService, err := jobs.New(database, receipts, jobs.Options{PerKindLimit: map[string]int{
		notify.EventKind: operations.MaxOperations, notify.ScriptKind: operations.MaxOperations,
		bots.CommandKind: operations.MaxOperations, bots.QQCommandKind: operations.MaxOperations, bots.OneBotCommandKind: operations.MaxOperations,
		subscriptions.SyncKind: operations.MaxOperations, subscriptions.ManifestKind: operations.MaxOperations,
		backupweb.WebDAVScheduleKind: operations.MaxOperations,
	}})
	if err != nil {
		return err
	}
	onlineScriptService, err := onlinescripts.New(database, nil)
	if err != nil {
		return err
	}
	onlineScriptService.SetProxyManager(proxyMgr)
	if err := onlineScriptService.SetRuntimeRoot(cfg.DataDir); err != nil {
		return err
	}
	defer onlineScriptService.Close()
	dependencyService, err := dependencies.New(database, receipts, cfg.DataDir)
	if err != nil {
		return err
	}
	defer func() { runErr = errors.Join(runErr, dependencyService.Close()) }()
	// The native Android module exports FLS_GO_CHROOT/FLS_GO_MODULE_DIR; on
	// every other host New() returns nil and behavior is unchanged.
	chrootManager := chrootenv.New(cfg.DataDir)
	dependencyService.SetChroot(chrootManager)
	if chrootManager != nil {
		if err = jobService.Register(chrootenv.PrepareKind, chrootManager.PrepareHandler); err != nil {
			return err
		}
		if err = jobService.RegisterReconciler(chrootenv.PrepareKind, chrootManager.Reconcile); err != nil {
			return err
		}
		if status := chrootManager.Status(); status.State == chrootenv.StateBroken {
			logger.Warn("chroot runtime environment needs rebuild", "error", status.Error)
		}
	}
	if err := onlineScriptService.EnsureDefault(ctx); err != nil {
		return err
	}
	if err = jobService.Register(onlinescripts.RefreshKind, onlineScriptService.Handler); err != nil {
		return err
	}
	if err = jobService.Register(onlinescripts.InstallKind, onlineScriptService.InstallHandler); err != nil {
		return err
	}
	if err = jobService.Register(dependencies.PackageKind, dependencyService.PackageHandler); err != nil {
		return err
	}
	if err = jobService.Register(dependencies.RuntimeKind, dependencyService.RuntimeHandler); err != nil {
		return err
	}
	if err = jobService.RegisterReconciler(dependencies.PackageKind, dependencyService.Reconcile); err != nil {
		return err
	}
	if err = jobService.RegisterReconciler(dependencies.RuntimeKind, dependencyService.Reconcile); err != nil {
		return err
	}
	if err = jobService.Register("tasks.bulk", taskService.BulkHandler); err != nil {
		return err
	}
	if err = jobService.Register(proxies.CheckKind, proxyService.CheckHandler); err != nil {
		return err
	}
	if err = jobService.Register(notify.DeliveryKind, notifyService.DeliveryHandler); err != nil {
		return err
	}
	if err = jobService.Register(notify.EventKind, notifyService.DeliveryHandler); err != nil {
		return err
	}
	if err = jobService.Register(notify.ScriptKind, notifyService.DeliveryHandler); err != nil {
		return err
	}
	if err = jobService.Register(bots.TestKind, botService.TestHandler); err != nil {
		return err
	}
	if err = jobService.Register(bots.CommandKind, botService.CommandHandler); err != nil {
		return err
	}
	if err = jobService.Register(bots.QQTestKind, botService.ForKind("qq").TestHandler); err != nil {
		return err
	}
	if err = jobService.Register(bots.QQCommandKind, botService.ForKind("qq").CommandHandler); err != nil {
		return err
	}
	if err = jobService.Register(bots.OneBotTestKind, botService.ForKind("onebot-v11").TestHandler); err != nil {
		return err
	}
	if err = jobService.Register(bots.OneBotCommandKind, botService.ForKind("onebot-v11").CommandHandler); err != nil {
		return err
	}
	if err = jobService.RegisterReconciler("tasks.bulk", taskService.ReconcileBulk); err != nil {
		return err
	}
	if err = taskService.RegisterPreviews(true); err != nil {
		return err
	}
	fileService, err := files.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer func() { runErr = errors.Join(runErr, fileService.Close()) }()
	if err := fileService.RecoverReadSnapshots(ctx); err != nil {
		return err
	}
	importService, err := files.NewImportService(database, receipts, fileService, cfg.DataDir)
	if err != nil {
		return err
	}
	if err = jobService.Register(files.ImportKind, importService.Handler); err != nil {
		return err
	}
	if err = jobService.RegisterReconciler(files.ImportKind, importService.Reconcile); err != nil {
		return err
	}
	repoService, err := files.NewRepoService(database, receipts, fileService, cfg.DataDir)
	if err != nil {
		return err
	}
	if err = jobService.Register(files.RepoKind, repoService.Handler); err != nil {
		return err
	}
	if err = jobService.RegisterReconciler(files.RepoKind, repoService.Reconcile); err != nil {
		return err
	}
	subscriptionService, err := subscriptions.New(database, receipts, cfg.DataDir)
	if err != nil {
		return err
	}
	subscriptionService.SetTaskService(taskService)
	subscriptionService.SetQueue(jobService)
	if err = subscriptionService.RegisterManifests(dependencyService); err != nil {
		return err
	}
	if err = jobService.Register(subscriptions.SyncKind, subscriptionService.Handler); err != nil {
		return err
	}
	schedulerRuntime, err := scheduler.NewRuntime(taskService.SchedulerTasks, time.Local, 0)
	if err != nil {
		return err
	}
	if err := schedulerRuntime.SetClockSource(taskService.SchedulerClock); err != nil {
		return err
	}
	taskService.SetScheduler(schedulerRuntime)
	subscriptionScheduler, err := subscriptionService.NewRuntime(taskService)
	if err != nil {
		return err
	}
	if err = jobService.Register("scheduler.reload", httpapi.SchedulerReloadHandler(schedulerRuntime)); err != nil {
		return err
	}
	shutdownCtx, cancelShutdown := context.WithCancel(ctx)
	defer cancelShutdown()
	var restartRequested atomic.Bool
	triggerRestart := func() {
		restartRequested.Store(true)
		cancelShutdown()
	}
	backupService, err := backupweb.NewWithRestart(cfg.DataDir, triggerRestart, receipts)
	if err != nil {
		return err
	}
	defer backupService.Close()
	dav := backupService.AttachWebDAV(database, proxyMgr)
	if err := dav.RegisterSchedule(jobService, taskService.SchedulerClock, notifyService); err != nil {
		return err
	}
	if err := jobService.Recover(ctx); err != nil {
		return err
	}
	if appliedRestore != nil {
		if finalizeErr := backupweb.FinalizeRestore(ctx, cfg.DataDir, receipts, appliedRestore); finalizeErr != nil {
			logger.Error("restore receipt finalize failed", "error", finalizeErr)
		}
		logger.Info("backup restore activation completed", "restore_id", appliedRestore.Pending.RestoreID, "failed", appliedRestore.ApplyErr != "")
	}
	webhookService := webhooks.New(database)
	// Script-initiated notifications need the delivery queue workers, the
	// generated compatibility files and the loopback endpoint ready before the
	// first Run can start. Start jobs first, then the endpoint, then the runner:
	// defer order then closes the runner before the endpoint and the queue, so
	// scripts shutting down can still send.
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
	shimDir, err := notify.EnsureShimFiles(cfg.DataDir)
	if err != nil {
		return err
	}
	runServer, err := notifyService.StartRunServer(jobService)
	if err != nil {
		return err
	}
	defer func() { runErr = errors.Join(runErr, runServer.Close()) }()
	runnerService, err := runner.NewService(database, receipts, runner.Options{RuntimeRoot: cfg.DataDir, Notifications: notifyService, Builder: runner.Config{
		Chroot: func() runner.ChrootEnvironment {
			if chrootManager == nil || !chrootManager.Configured() {
				return nil
			}
			return chrootManager
		},
	}})
	if err != nil {
		return err
	}
	runnerService.SetNotifyCompat(runServer.URL(), shimDir)
	panelSettingsService := panelsettings.New(database, receipts, runnerService, schedulerRuntime)
	if err := panelSettingsService.Initialize(ctx); err != nil {
		return err
	}
	logService, err := logmanage.New(database, receipts, cfg.DataDir)
	if err != nil {
		return err
	}
	defer logService.Close()
	logService.Start(ctx)
	cleanupService := cleanup.New(database, logService)
	cleanupService.Start(ctx)
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		stopErr := runnerService.Close(shutdown)
		if stopErr != nil {
			logger.Error("runner shutdown incomplete", "code", "execution_pending")
		}
		runnerService.Wait()
		runErr = errors.Join(runErr, stopErr)
	}()
	fileWriter := files.NewWriter(database, receipts, fileService)
	fileWriter.SetChangeCoordinator(runnerService.WithFileChange)
	fileWriter.SetChangeReferenceInspector(func(ctx context.Context, source, destination string) (string, bool, bool, error) {
		return taskService.InspectFileChangeReferences(ctx, fileService, source, destination)
	})
	defer func() { runErr = errors.Join(runErr, fileWriter.Close()) }()
	if err := fileWriter.Recover(ctx); err != nil {
		return err
	}
	if err := fileWriter.RegisterPreview(); err != nil {
		return err
	}
	if err := runnerService.Start(ctx); err != nil {
		return err
	}
	taskService.SetRunCoordinator(runnerService)
	botService.SetCommandRuntime(taskService, runnerService, jobService, dependencyService)
	if err := schedulerRuntime.SetDispatcher(func(ctx context.Context, entry scheduler.Entry) (scheduler.DispatchResult, error) {
		submission, err := runnerService.SubmitCron(ctx, entry.TaskID, entry.TaskRevision, runner.Scheduled{Cron: entry.Cron, At: entry.NextReal, Virtual: entry.NextVirtual})
		if err == nil {
			return scheduler.DispatchResult{State: "accepted", RunID: submission.Run.ID, OperationID: submission.Operation.ID}, nil
		}
		code, state := "execution_unavailable", "failed"
		switch {
		case errors.Is(err, runner.ErrBusy):
			code, state = "resource_busy", "skipped"
		case errors.Is(err, runner.ErrQueue):
			code, state = "queue_full", "skipped"
		case errors.Is(err, runner.ErrStale), errors.Is(err, runner.ErrScheduleChanged), errors.Is(err, operations.ErrNotFound):
			code, state = "task_changed", "skipped"
		case errors.Is(err, runner.ErrUnsupported):
			code, state = "unsupported_operation", "skipped"
		case errors.Is(err, runner.ErrClosed):
			code, state = "service_closing", "skipped"
		case errors.Is(err, operations.ErrCorrupt):
			code = "maintenance_required"
		}
		return scheduler.DispatchResult{State: state, Code: code}, nil
	}); err != nil {
		return err
	}
	network := "tcp"
	if host, _, _ := net.SplitHostPort(cfg.Listen); net.ParseIP(host).To4() != nil {
		network = "tcp4"
	}
	tlsConfig, err := cfg.tlsConfig()
	if err != nil {
		return err
	}
	listener, err := net.Listen(network, cfg.Listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	identity := make([]byte, 16)
	if _, err := rand.Read(identity); err != nil {
		return err
	}
	instanceID := hex.EncodeToString(identity)
	serviceMode := os.Getenv("FLS_GO_SERVICE_MODE")
	serviceControl := servicecontrol.New(receipts, instanceID, serviceMode, func(action string) {
		if action == "restart" {
			restartRequested.Store(true)
		}
		cancelShutdown()
	})
	schedulerCtx, cancelScheduler := context.WithCancel(ctx)
	if err := schedulerRuntime.Start(schedulerCtx, time.Minute); err != nil {
		cancelScheduler()
		return err
	}
	defer func() {
		cancelScheduler()
		schedulerRuntime.Wait()
	}()
	subscriptionSchedulerCtx, cancelSubscriptionScheduler := context.WithCancel(ctx)
	if err := subscriptionScheduler.Start(subscriptionSchedulerCtx, time.Minute); err != nil {
		cancelSubscriptionScheduler()
		return err
	}
	defer func() {
		cancelSubscriptionScheduler()
		subscriptionScheduler.Wait()
	}()
	dispatchCtx, cancelDispatch := context.WithCancel(ctx)
	dispatchDone := make(chan struct{})
	go func() {
		defer close(dispatchDone)
		notifyService.RunDispatcher(dispatchCtx, jobService, func(err error) {
			logger.Error("notification event admission pending", "code", "notification_pending")
		})
	}()
	defer func() { cancelDispatch(); <-dispatchDone }()
	botCtx, cancelBots := context.WithCancel(ctx)
	botDone := make(chan struct{})
	go func() { defer close(botDone); botService.Run(botCtx, jobService) }()
	defer func() { cancelBots(); <-botDone }()
	stopBackupSchedule := dav.StartSchedule(shutdownCtx)
	defer stopBackupSchedule()
	currentExecutable, _ := os.Executable()
	updateMgr := panelupdate.New(cfg.DataDir, currentExecutable)
	updateMgr.SetProxyManager(proxyMgr)
	updateMgr.SetListenAddr(listener.Addr().String())
	access := httpapi.ActivePanelAccess(listener.Addr().(*net.TCPAddr))
	server := &http.Server{Handler: httpapi.NewRouter(instanceID, time.Now(), authentication, receipts, httpapi.Services{PanelUpdate: updateMgr, ServiceProxies: proxyMgr, DataDir: cfg.DataDir, PanelAccess: access, Files: fileService, Writer: fileWriter, Import: importService, Repo: repoService, Tasks: taskService, Runner: runnerService, Webhooks: webhookService, Jobs: jobService, Scheduler: schedulerRuntime, Onboarding: onboarding.New(database, receipts, notifyService, jobService, botService), Proxies: proxyService, Notify: notifyService, Bots: botService, BotLLM: llmService, OnlineScripts: onlineScriptService, Subscriptions: subscriptionService, Dependencies: dependencyService, Chroot: chrootManager, Logs: logService, Environment: envmanage.New(database, receipts), PanelSettings: panelSettingsService, Backup: backupService, Cleanup: cleanupService, ServiceControl: serviceControl, TrustedProxies: cfg.TrustedProxies, APITokens: apiTokens}), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second}
	defer server.Close()
	server.BaseContext = func(listener net.Listener) context.Context {
		return httpapi.WithSetupListener(context.Background(), listener.Addr())
	}
	if tlsConfig != nil {
		server.TLSConfig = tlsConfig
		// Go 1.24 removed net/http's automatic HTTP/2 wiring; h2 plus HTTP/1.1.
		if err := http2.ConfigureServer(server, &http2.Server{}); err != nil {
			return err
		}
	}
	done := make(chan error, 1)
	go func() {
		if tlsConfig != nil {
			// Empty file names make ServeTLS use server.TLSConfig.Certificates.
			done <- server.ServeTLS(listener, "", "")
			return
		}
		done <- server.Serve(listener)
	}()
	if tlsConfig != nil && cfg.RedirectAddress() != "" {
		redirectAddr := cfg.RedirectAddress()
		redirectNetwork := "tcp"
		if host, _, _ := net.SplitHostPort(redirectAddr); net.ParseIP(host).To4() != nil {
			redirectNetwork = "tcp4"
		}
		redirectListener, redirectErr := net.Listen(redirectNetwork, redirectAddr)
		if redirectErr != nil {
			return redirectErr
		}
		defer redirectListener.Close()
		tlsAddr := listener.Addr().(*net.TCPAddr)
		redirectServer := &http.Server{Handler: tlsRedirectHandler(tlsAddr.Port), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second}
		redirectDone := make(chan error, 1)
		go func() { redirectDone <- redirectServer.Serve(redirectListener) }()
		defer func() {
			shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := redirectServer.Shutdown(shutdown); err != nil {
				runErr = errors.Join(runErr, redirectServer.Close())
			}
			if err := <-redirectDone; err != nil && !errors.Is(err, http.ErrServerClosed) {
				runErr = errors.Join(runErr, err)
			}
		}()
		logger.Info("redirect listening", "address", redirectListener.Addr().String())
	}
	if ready != nil {
		ready()
	}
	logger.Info("listening", "address", listener.Addr().String(), "tls", tlsConfig != nil)
	select {
	case err := <-done:
		return err
	case <-shutdownCtx.Done():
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
		if restartRequested.Load() {
			// Unmanaged runs loop in Run(); supervised runs exit non-zero so
			// systemd (Restart=on-failure) relaunches supervised runs.
			return errors.Join(err, serveErr, servicecontrol.ErrRestart)
		}
		return errors.Join(err, serveErr)
	}
}

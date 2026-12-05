package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	// The IANA zone database, embedded so grant schedules read PORTUNUS_TIMEZONE
	// the same on every host, including a Pi without system tzdata.
	_ "time/tzdata"

	_ "modernc.org/sqlite"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/reflection"

	pb "github.com/BrandonDHaskell/Portunus/server/api/portunus/v1"
	"github.com/BrandonDHaskell/Portunus/server/internal/config"
	"github.com/BrandonDHaskell/Portunus/server/internal/db"
	"github.com/BrandonDHaskell/Portunus/server/internal/grpcapi"
	"github.com/BrandonDHaskell/Portunus/server/internal/httpapi"
	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/service"
	"github.com/BrandonDHaskell/Portunus/server/internal/replay"

	"github.com/BrandonDHaskell/Portunus/server/internal/portunus/store"
	sqlitestore "github.com/BrandonDHaskell/Portunus/server/internal/portunus/store/sqlite"
)

func main() {
	// Host commands run instead of the server, without its configuration.
	if len(os.Args) > 1 && os.Args[1] == "admin" {
		os.Exit(runAdmin(context.Background(), os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "archive" {
		os.Exit(runArchive(context.Background(), os.Args[2:], os.Stdout, os.Stderr))
	}

	cfg, err := config.FromEnv()
	logger := log.New(os.Stdout, "portunus-server ", log.LstdFlags|log.LUTC)
	if err != nil {
		logger.Fatalf("configuration error: %v", err)
	}

	if err := cfg.Validate(); err != nil {
		logger.Fatalf("configuration error:\n%v", err)
	}

	// Everything that can stop startup runs before the database is opened, so
	// a bad setting (a wrong cert path, a port in use) fails without creating
	// a database, an admin account or a password file, and without sweeping
	// credentials on every systemd restart (SRV-CFG-01).
	credentialHashSecret := []byte(cfg.CredentialHashSecret)
	if cfg.CredentialHashSecret == "" {
		if !cfg.AllowUnkeyedCredentialHash {
			logger.Fatalf("PORTUNUS_CREDENTIAL_HASH_SECRET is not set. " +
				"Starting without a key stores reversible credential hashes. " +
				"Set PORTUNUS_CREDENTIAL_HASH_SECRET or, for dev/test only, " +
				"set PORTUNUS_ALLOW_UNKEYED_CREDENTIAL_HASH=true to override.")
		}
		logger.Printf("WARNING: PORTUNUS_CREDENTIAL_HASH_SECRET not set — credential IDs hashed without a key (INSECURE, dev/test only)")
	}

	// Acquire the serving certificate once. prod loads it from PEM files; ci
	// generates an ephemeral self-signed cert in-process. Both the HTTP and the
	// gRPC listener serve with this same certificate.
	var servingCert tls.Certificate
	tlsEnabled := false
	switch {
	case cfg.TLSCertFile != "" && cfg.TLSKeyFile != "":
		c, err := tls.LoadX509KeyPair(cfg.TLSCertFile, cfg.TLSKeyFile)
		if err != nil {
			logger.Fatalf("TLS cert load error: %v", err)
		}
		servingCert, tlsEnabled = c, true
	case cfg.Env == config.EnvCI:
		c, err := config.EphemeralCert()
		if err != nil {
			logger.Fatalf("ci ephemeral cert error: %v", err)
		}
		servingCert, tlsEnabled = c, true
		logger.Printf("TLS: ephemeral self-signed cert (ci profile, in-memory)")
	}

	if cfg.LogArchiveEnabled() {
		if err := ensureWritableDir(cfg.LogArchiveDir); err != nil {
			logger.Fatalf("log archive directory: %v", err)
		}
	}

	httpLis, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		logger.Fatalf("HTTP listen error: %v", err)
	}
	var grpcLis net.Listener
	if cfg.GRPCAddr != "" {
		l, err := net.Listen("tcp", cfg.GRPCAddr)
		if err != nil {
			logger.Fatalf("gRPC listen error: %v", err)
		}
		grpcLis = grpcapi.LimitListener(l)
	}

	// Hold the database's lock for as long as the server runs, so a host
	// command that writes (archive restore, admin reset-password) cannot run
	// beside it, and two servers cannot share one database.
	if cfg.DBPath != ":memory:" && !strings.Contains(cfg.DBPath, "mode=memory") {
		if err := os.MkdirAll(filepath.Dir(cfg.DBPath), 0o750); err != nil {
			logger.Fatalf("database directory: %v", err)
		}
		release, err := db.Lock(cfg.DBPath)
		if err != nil {
			logger.Fatalf("database lock: %v", err)
		}
		defer release()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// --- Open / migrate / (dev) seed SQLite
	dbConn, err := db.Open(ctx, db.Config{Path: cfg.DBPath, Logger: logger})
	if err != nil {
		logger.Fatalf("db open/init error: %v", err)
	}
	defer dbConn.Close()

	writer := db.NewWorker(dbConn)
	defer writer.Close()

	deviceStore := sqlitestore.NewDeviceStore(dbConn, writer)
	heartbeatStore := sqlitestore.NewHeartbeatStore(dbConn, writer)
	accessEventStore := sqlitestore.NewAccessEventStore(dbConn, writer)
	moduleAdminStore := sqlitestore.NewModuleAdminStore(dbConn, writer)
	adminUserStore := sqlitestore.NewAdminUserStore(dbConn, writer)
	sessionStore := sqlitestore.NewSessionStore(dbConn, writer)
	roleStore := sqlitestore.NewRoleStore(dbConn, writer)
	credentialStore := sqlitestore.NewCredentialStore(dbConn, writer)
	doorGrantStore := sqlitestore.NewDoorGrantStore(dbConn, writer)
	auditStore := sqlitestore.NewAuditStore(dbConn, writer)
	settingsStore := sqlitestore.NewSettingsStore(dbConn, writer)
	logArchiveStore := sqlitestore.NewLogArchiveStore(dbConn, writer)

	// Services
	registry := service.NewDeviceRegistry(deviceStore)
	heartbeatSvc := service.NewHeartbeatService(heartbeatStore, registry)
	heartbeatSvc.SetLogger(logger)

	// Heartbeat pruner (background goroutine)
	pruner := service.NewHeartbeatPruner(heartbeatStore, service.PrunerConfig{
		RetentionDays: cfg.HeartbeatRetentionDays,
		IntervalHours: cfg.PruneIntervalHours,
	}, logger)

	accessSvc := service.NewAccessService(registry, service.AccessPolicy{
		AllowAll: cfg.AllowAll,
	}, accessEventStore)

	accessSvc.SetCredentialHashSecret(credentialHashSecret)
	accessSvc.SetTimeZone(cfg.TimeZone)
	if cfg.TimeZoneName == "" {
		logger.Printf("door schedules: site time zone UTC (PORTUNUS_TIMEZONE unset)")
	} else {
		logger.Printf("door schedules: site time zone %s", cfg.TimeZone)
	}
	accessSvc.SetLogger(logger)
	accessSvc.SetAuditStore(auditStore)
	// Records found contradicting themselves (audit Q6): one monitor for the
	// decision, the PEU and the sweep, reported on /admin/v1/health.
	integrity := service.NewIntegrityMonitor()
	accessSvc.SetIntegrityMonitor(integrity)

	// Credential access + module authorization services.
	credentialSvc := service.NewCredentialService(credentialStore, auditStore, credentialHashSecret)
	doorGrantSvc := service.NewDoorGrantService(doorGrantStore, credentialStore, auditStore)

	// Enable credentials + module_authorizations path in the access service.
	accessSvc.SetCredentialStore(credentialStore)
	accessSvc.SetDoorGrantStore(doorGrantStore)
	if err := accessSvc.Validate(); err != nil {
		logger.Fatalf("access service wiring error: %v", err)
	}

	// Expiry worker: moves credentials past their hard expiry or inactivity limit
	// to 'inactive', and archives long-inactive and never-granted ones, on a schedule.
	expiryWorker := service.NewExpiryWorker(credentialStore, auditStore, service.ExpiryWorkerConfig{
		IntervalMinutes:  cfg.ExpiryWorkerIntervalMinutes,
		PendingTTLDays:   cfg.PendingTTLDays,
		ArchiveAfterDays: cfg.CredentialArchiveAfterDays,
	}, logger)
	expiryWorker.SetIntegrityMonitor(integrity)

	// Provisioning service: handles device-initiated provisioning from PROVISIONING_CONSOLE modules.
	provisionSvc := service.NewProvisionService(registry, credentialStore, accessEventStore, credentialHashSecret, auditStore)
	provisionSvc.SetIntegrityMonitor(integrity)

	// Admin service for module and door management via REST API.
	adminSvc := service.NewAdminService(moduleAdminStore, auditStore)

	// Auth service: session-based admin authentication.
	authSvc := service.NewAuthService(adminUserStore, sessionStore, roleStore, logger, auditStore)
	// Write the first-run admin password to a private file instead of the log
	// stream (F-9).  Skip for in-memory DBs used in dev/test.
	if cfg.DBPath != ":memory:" && !strings.Contains(cfg.DBPath, "mode=memory") {
		authSvc.SetBootstrapPasswordFile(filepath.Join(filepath.Dir(cfg.DBPath), "initial-admin-password.txt"))
	}

	// Admin user and role management services.
	adminUserSvc := service.NewAdminUserService(adminUserStore, roleStore, sessionStore, auditStore)
	roleSvc := service.NewRoleService(roleStore, auditStore)

	// Console settings, and the nightly runner that reads its start time
	// from them and reschedules when it changes.
	settingsSvc := service.NewSettingsService(settingsStore, auditStore)
	nightly := service.NewNightlyJobs(settingsSvc.NightlyStartTime, logger)
	settingsSvc.OnStartTimeChange(nightly.Reschedule)

	// The nightly log archive job (docs/log_archive_plan.md).
	archiveCfg := service.LogArchiveConfig{}
	if cfg.LogArchiveEnabled() {
		archiveCfg = service.LogArchiveConfig{
			AccessLogAfterDays: cfg.AccessLogArchiveAfterDays,
			AuditLogAfterDays:  cfg.AuditLogArchiveAfterDays,
		}
	}
	logArchiver := service.NewLogArchiver(logArchiveStore, func(ctx context.Context, year int) (store.LogArchiveFile, error) {
		return sqlitestore.OpenArchiveFile(ctx, cfg.LogArchiveDir, year)
	}, auditStore, archiveCfg, logger)
	if logArchiver.Enabled() {
		nightly.Add(service.NightlyJob{Name: "log_archive", Run: logArchiver.Run})
		logger.Printf("log archive: door events after %dd, audit entries after %dd, into %s",
			cfg.AccessLogArchiveAfterDays, cfg.AuditLogArchiveAfterDays, cfg.LogArchiveDir)
	} else {
		logger.Printf("log archive: off")
	}

	// Session sweeper: cleans up expired session rows hourly (F-11).
	sessionSweeper := service.NewSessionSweeper(sessionStore, time.Hour, logger)

	// Shared replay store: one namespace for HTTP and gRPC so a nonce cannot be
	// replayed across transports (F-3).  Only allocated when HMAC is enabled.
	var sharedReplayStore *replay.Store
	if cfg.HMACSecret != "" {
		heartbeatSvc.RequireChallenge()
		sharedReplayStore = replay.NewStore(60 * time.Second)
	}

	// Shared record of device requests whose HMAC signature was missing or
	// wrong, per claimed module id, from either transport. Surfaces a module
	// whose NVS hmac_secret no longer matches the server.
	deviceAuthMonitor := service.NewDeviceAuthMonitor(logger)

	// Read-only view for the admin dashboard: module health, pending
	// enrollments and recent denials.
	dashboardSvc, err := service.NewDashboardService(service.DashboardDeps{
		Modules:      moduleAdminStore,
		Health:       heartbeatStore,
		Events:       accessEventStore,
		Credentials:  credentialStore,
		AuthFailures: deviceAuthMonitor,
	}, time.Duration(cfg.ModuleStaleAfterSeconds)*time.Second)
	if err != nil {
		logger.Fatalf("dashboard service: %v", err)
	}
	accessLogSvc, err := service.NewAccessLogService(accessEventStore, moduleAdminStore)
	if err != nil {
		logger.Fatalf("access log service: %v", err)
	}
	auditLogSvc, err := service.NewAuditLogService(auditStore, adminUserStore, moduleAdminStore)
	if err != nil {
		logger.Fatalf("audit log service: %v", err)
	}

	// The first writes beyond the migrations: every wiring check above has
	// passed.
	if cfg.Env == config.EnvLocal {
		if err := db.SeedDev(ctx, dbConn, db.SeedDevOptions{KnownModules: cfg.KnownModules}); err != nil {
			logger.Fatalf("db seed error: %v", err)
		}
	}
	// "ci" and "prod" intentionally skip dev seeding — CI manages its own
	// fixtures and prod must never auto-seed.
	if err := authSvc.Bootstrap(ctx); err != nil {
		logger.Fatalf("auth bootstrap error: %v", err)
	}
	if err := service.RecordStartup(ctx, auditStore, cfg.AuditSummary()); err != nil {
		logger.Printf("WARN could not audit startup configuration: %v", err)
	}

	// HTTP
	srv := httpapi.NewServer(httpapi.Dependencies{
		Logger:            logger,
		Addr:              cfg.HTTPAddr,
		HeartbeatService:  heartbeatSvc,
		AccessService:     accessSvc,
		ProvisionService:  provisionSvc,
		AdminService:      adminSvc,
		AuthService:       authSvc,
		AdminUserService:  adminUserSvc,
		RoleService:       roleSvc,
		CredentialService: credentialSvc,
		DoorGrantService:  doorGrantSvc,
		DashboardService:  dashboardSvc,
		AccessLogService:  accessLogSvc,
		AuditLogService:   auditLogSvc,
		HMACSecret:        cfg.HMACSecret,
		ReplayStore:       sharedReplayStore,
		DeviceAuthMonitor: deviceAuthMonitor,
		IntegrityMonitor:  integrity,
		SettingsService:   settingsSvc,
		NightlyJobs:       nightly,
		LogArchiver:       logArchiver,
		TLSEnabled:        tlsEnabled,
	})

	go func() {
		if tlsEnabled {
			logger.Printf("listening (TLS) on %s", cfg.HTTPAddr)
			if err := srv.ServeTLS(httpLis, servingCert); err != nil {
				logger.Printf("server error: %v", err)
				stop()
			}
		} else {
			logger.Printf("listening (plain HTTP, not recommended for production) on %s", cfg.HTTPAddr)
			if err := srv.Serve(httpLis); err != nil {
				logger.Printf("server error: %v", err)
				stop()
			}
		}
	}()

	// ── gRPC server (optional — for ESP32 modules with gRPC firmware) ────
	var grpcServer *grpc.Server
	if cfg.GRPCAddr != "" {
		// Build interceptor chain: logging → HMAC auth.
		interceptors := []grpc.UnaryServerInterceptor{
			grpcapi.LoggingInterceptor(logger),
		}
		if cfg.HMACSecret != "" {
			interceptors = append(interceptors, grpcapi.HMACInterceptor(cfg.HMACSecret, sharedReplayStore, deviceAuthMonitor))
			logger.Printf("gRPC HMAC auth: ENABLED (replay window: 60s)")
		} else {
			logger.Printf("gRPC HMAC auth: DISABLED (set PORTUNUS_HMAC_SECRET to enable)")
		}

		opts := append(grpcapi.LimitOptions(cfg.HMACSecret != ""),
			grpc.ChainUnaryInterceptor(interceptors...),
			grpc.KeepaliveParams(keepalive.ServerParameters{
				MaxConnectionIdle: 5 * time.Minute,
				Time:              2 * time.Minute,
				Timeout:           20 * time.Second,
			}),
			grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
				MinTime:             30 * time.Second,
				PermitWithoutStream: true,
			}),
		)

		// TLS for gRPC: the same certificate the HTTP server serves.
		if tlsEnabled {
			opts = append(opts, grpc.Creds(credentials.NewTLS(&tls.Config{
				Certificates: []tls.Certificate{servingCert},
				MinVersion:   tls.VersionTLS12,
				NextProtos:   []string{"h2"},
			})))
		} else {
			logger.Printf("gRPC: running WITHOUT TLS (not recommended for production)")
		}

		grpcServer = grpc.NewServer(opts...)

		grpcHandler := grpcapi.NewServer(grpcapi.Dependencies{
			Logger:           logger,
			HeartbeatService: heartbeatSvc,
			AccessService:    accessSvc,
			ProvisionService: provisionSvc,
			HMACSecret:       cfg.HMACSecret,
		})
		pb.RegisterPortunusServiceServer(grpcServer, grpcHandler)
		if cfg.Env != config.EnvProd {
			reflection.Register(grpcServer)
			logger.Printf("gRPC reflection: ENABLED (non-prod)")
		} else {
			logger.Printf("gRPC reflection: DISABLED (prod)")
		}

		go func() {
			logger.Printf("gRPC listening on %s", cfg.GRPCAddr)
			if err := grpcServer.Serve(grpcLis); err != nil {
				logger.Printf("gRPC server error: %v", err)
				stop()
			}
		}()
	} else {
		logger.Printf("gRPC: DISABLED (set PORTUNUS_GRPC_ADDR to enable, e.g. :50051)")
	}

	// Background workers start once both listeners serve, so a server that
	// cannot serve never sweeps (SRV-CFG-01).
	pruner.Start(ctx)
	defer pruner.Stop()
	expiryWorker.Start(ctx)
	defer expiryWorker.Stop()
	sessionSweeper.Start(ctx)
	defer sessionSweeper.Stop()
	nightly.Start(ctx)
	defer nightly.Stop()

	<-ctx.Done()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)

	// Gracefully stop the gRPC server if it was started.
	if grpcServer != nil {
		stopped := make(chan struct{})
		go func() {
			grpcServer.GracefulStop()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			grpcServer.Stop()
		}
	}
}

// ensureWritableDir creates dir (mode 0750) if needed and checks the server
// can write in it, so a bad archive directory stops startup rather than every
// nightly run.
func ensureWritableDir(dir string) error {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".write-check-*")
	if err != nil {
		return fmt.Errorf("%s is not writable: %w", dir, err)
	}
	name := f.Name()
	_ = f.Close()
	return os.Remove(name)
}

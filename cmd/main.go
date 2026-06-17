package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"

	"go-mail/internal/cache"
	"go-mail/internal/config"
	"go-mail/internal/handlers"
	"go-mail/internal/metrics"
	"go-mail/internal/queue"
	"go-mail/internal/scheduler"
	"go-mail/internal/workers"
)

const (
	defaultConfigPath = "config.json"
)

func main() {
	configPath := os.Getenv("CONFIG_PATH")
	if configPath == "" {
		configPath = defaultConfigPath
	}

	if err := config.LoadConfig(configPath); err != nil {
		log.Fatalf("failed to load config: %v", err)
	}
	cfg := config.GetConfig()
	log.Printf("config loaded: port=%d sync_interval=%ds max_attachment_mb=%d data_dir=%s accounts=%d",
		cfg.Server.Port, cfg.Server.SyncIntervalSec, cfg.Server.MaxAttachmentSizeMB, cfg.Server.DataDir, len(cfg.Accounts))

	go config.WatchConfig(configPath, 3*time.Second)

	cacheMgr := cache.NewManager(cfg.Server.DataDir)
	metricsStore := metrics.NewStore()
	for id := range cfg.Accounts {
		metricsStore.SetAccount(id)
	}

	sched := scheduler.NewScheduler()
	if err := sched.Start(); err != nil {
		log.Fatalf("failed to start scheduler: %v", err)
	}
	defer sched.Stop()

	q := queue.NewQueue(metricsStore)

	downloadBase := fmt.Sprintf("http://localhost:%d", cfg.Server.Port)
	if env := os.Getenv("DOWNLOAD_BASE_URL"); env != "" {
		downloadBase = env
	}

	syncPool := workers.NewSyncPool(cacheMgr, metricsStore, sched, downloadBase)
	if err := syncPool.StartAll(); err != nil {
		log.Printf("warn: start sync pool: %v", err)
	}
	defer syncPool.StopAll()

	senderWorkerCount := 4
	if n := cfg.Server.SenderWorkerCount; n > 0 {
		senderWorkerCount = n
	}
	senderPool := workers.NewSenderPool(q, sched, metricsStore, cacheMgr, senderWorkerCount)
	senderPool.Start()
	defer senderPool.Stop()

	hm := handlers.NewManager(syncPool, senderPool, q, cacheMgr, metricsStore, downloadBase,
		handlers.WithConfigPath(configPath))

	if os.Getenv("GIN_MODE") == "" {
		gin.SetMode(gin.ReleaseMode)
	}
	r := gin.Default()
	hm.RegisterRoutes(r)

	addr := fmt.Sprintf(":%d", cfg.Server.Port)
	srv := &http.Server{
		Addr:         addr,
		Handler:      r,
		ReadTimeout:  60 * time.Second,
		WriteTimeout: 120 * time.Second,
	}

	go func() {
		log.Printf("mail service listening on %s", addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Println("shutdown signal received, gracefully stopping...")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("server shutdown error: %v", err)
	}
	log.Println("service stopped")
}

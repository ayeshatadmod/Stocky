// Stocky's entry point. It wires everything together and starts the web server.
package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/sirupsen/logrus"

	"Stocky/internal/config"
	"Stocky/internal/db"
	"Stocky/internal/handlers"
	"Stocky/internal/jobs"
	"Stocky/internal/ledger"
	"Stocky/internal/pricing"
	"Stocky/internal/service"
)

func main() {
	log := logrus.New()
	log.SetFormatter(&logrus.TextFormatter{FullTimestamp: true})

	// 1. settings from .env
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	if level, err := logrus.ParseLevel(cfg.LogLevel); err == nil {
		log.SetLevel(level)
	}
	gin.SetMode(cfg.GinMode)

	// this context is cancelled on Ctrl+C, which tells everything to shut down nicely
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 2. database: connect, then make sure the tables exist
	pool, err := db.Connect(ctx, cfg.DSN(), log)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, log); err != nil {
		log.Fatalf("migrate: %v", err)
	}

	// 3. build the pieces, from the bottom up
	prices := pricing.NewService(pool, pricing.NewMock(cfg.MockFailRate), cfg.PriceStaleAfter, log)
	fees := ledger.FeeModel{
		BrokeragePct: cfg.FeeBrokeragePct, STTPct: cfg.FeeSTTPct,
		ExchangePct: cfg.FeeExchangePct, GSTPct: cfg.FeeGSTPct,
	}
	svc := service.New(pool, prices, fees, cfg.Location, log)

	// 4. fetch prices now, then every hour, in the background
	go jobs.RunPriceRefresher(ctx, prices, cfg.PriceRefreshInterval, log)

	// 5. start the web server
	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           handlers.NewRouter(svc, prices, log),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		log.Infof("Stocky API listening on :%s", cfg.Port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	// 6. wait for Ctrl+C, then give running requests a few seconds to finish
	<-ctx.Done()
	log.Info("shutting down...")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}

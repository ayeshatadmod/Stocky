package main

import (
	"context"

	"github.com/sirupsen/logrus"

	"Stocky/internal/config"
	"Stocky/internal/db"
)

func main() {
	log := logrus.New()
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	ctx := context.Background()
	pool, err := db.Connect(ctx, cfg.DSN(), log)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool, log); err != nil {
		log.Fatalf("migrate: %v", err)
	}
	log.Info("connected to database and migrations are up to date")
}

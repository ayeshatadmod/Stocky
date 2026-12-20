// Package config loads settings from environment variables (.env supported).
package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"time"

	"github.com/joho/godotenv"
	"github.com/shopspring/decimal"
)

type Config struct {
	Port     string
	GinMode  string
	LogLevel string
	Location *time.Location // business timezone: defines what "today" means

	DBHost, DBPort, DBUser, DBPassword, DBName, DBSSLMode string

	PriceRefreshInterval time.Duration
	PriceStaleAfter      time.Duration
	MockFailRate         float64

	FeeBrokeragePct decimal.Decimal
	FeeSTTPct       decimal.Decimal
	FeeExchangePct  decimal.Decimal
	FeeGSTPct       decimal.Decimal
}

func Load() (*Config, error) {
	_ = godotenv.Load() // optional: real environment variables win over .env

	tz := get("APP_TIMEZONE", "Asia/Kolkata")
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("invalid APP_TIMEZONE %q: %w", tz, err)
	}
	c := &Config{
		Port:       get("APP_PORT", "8080"),
		GinMode:    get("GIN_MODE", "debug"),
		LogLevel:   get("LOG_LEVEL", "info"),
		Location:   loc,
		DBHost:     get("DB_HOST", "localhost"),
		DBPort:     get("DB_PORT", "5432"),
		DBUser:     get("DB_USER", "postgres"),
		DBPassword: get("DB_PASSWORD", "postgres"),
		DBName:     get("DB_NAME", "assignment"),
		DBSSLMode:  get("DB_SSLMODE", "disable"),
	}
	if c.PriceRefreshInterval, err = time.ParseDuration(get("PRICE_REFRESH_INTERVAL", "1h")); err != nil {
		return nil, fmt.Errorf("PRICE_REFRESH_INTERVAL: %w", err)
	}
	if c.PriceStaleAfter, err = time.ParseDuration(get("PRICE_STALE_AFTER", "3h")); err != nil {
		return nil, fmt.Errorf("PRICE_STALE_AFTER: %w", err)
	}
	if c.MockFailRate, err = strconv.ParseFloat(get("MOCK_PRICE_FAIL_RATE", "0"), 64); err != nil {
		return nil, fmt.Errorf("MOCK_PRICE_FAIL_RATE: %w", err)
	}
	if c.FeeBrokeragePct, err = decimal.NewFromString(get("FEE_BROKERAGE_PCT", "0.03")); err != nil {
		return nil, fmt.Errorf("FEE_BROKERAGE_PCT: %w", err)
	}
	if c.FeeSTTPct, err = decimal.NewFromString(get("FEE_STT_PCT", "0.10")); err != nil {
		return nil, fmt.Errorf("FEE_STT_PCT: %w", err)
	}
	if c.FeeExchangePct, err = decimal.NewFromString(get("FEE_EXCHANGE_PCT", "0.00345")); err != nil {
		return nil, fmt.Errorf("FEE_EXCHANGE_PCT: %w", err)
	}
	if c.FeeGSTPct, err = decimal.NewFromString(get("FEE_GST_PCT", "18")); err != nil {
		return nil, fmt.Errorf("FEE_GST_PCT: %w", err)
	}
	return c, nil
}

// DSN builds the connection URL: postgres://user:password@host:port/dbname?sslmode=...
// The password is URL-escaped, so special characters are safe.
func (c *Config) DSN() string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(c.DBUser, c.DBPassword),
		Host:     c.DBHost + ":" + c.DBPort,
		Path:     c.DBName,
		RawQuery: "sslmode=" + c.DBSSLMode,
	}
	return u.String()
}

// get returns the env var, or a default if it is unset or empty.
func get(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return def
}

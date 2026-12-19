package api

import (
	"os"
	"strconv"
	"time"
)

type ServerConfig struct {
	BaseURL     string
	HTTPTimeout time.Duration
	TLSEnabled  bool
	DBPoolSize  int
	LogLevel    string
}

func LoadServerConfig(cfg map[string]string) ServerConfig {
	poolSize, _ := strconv.Atoi(os.Getenv("DB_POOL_MAX_SIZE"))
	timeout, _ := time.ParseDuration(cfg["http.timeout"])
	tlsEnabled := os.Getenv("SECURITY_TLS_ENABLED") == "true"

	return ServerConfig{
		BaseURL:     os.Getenv("API_BASE_URL"),
		HTTPTimeout: timeout,
		TLSEnabled:  tlsEnabled,
		DBPoolSize:  poolSize,
		LogLevel:    cfg["logging.level"],
	}
}

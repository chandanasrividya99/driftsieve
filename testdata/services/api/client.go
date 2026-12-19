package api

import (
	"net/http"
	"os"
	"time"
)

func NewHTTPClient() *http.Client {
	timeout, err := time.ParseDuration(os.Getenv("HTTP_TIMEOUT"))
	if err != nil {
		timeout = 5 * time.Second
	}
	return &http.Client{Timeout: timeout}
}

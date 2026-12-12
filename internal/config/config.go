package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	ListenAddr     string
	UpstreamURL    string
	RequestTimeout time.Duration
	MaxBodyBytes   int64
}

func Load() (Config, error) {
	upstream := strings.TrimRight(strings.TrimSpace(os.Getenv("SUB2API_URL")), "/")
	if upstream == "" {
		return Config{}, fmt.Errorf("SUB2API_URL is required, for example http://sub2api:8080")
	}

	listenAddr := strings.TrimSpace(os.Getenv("SUB2NEW_LISTEN_ADDR"))
	if listenAddr == "" {
		listenAddr = ":8080"
	}

	timeout, err := durationEnv("SUB2NEW_REQUEST_TIMEOUT", 60*time.Second)
	if err != nil {
		return Config{}, err
	}
	maxBody, err := int64Env("SUB2NEW_MAX_BODY_BYTES", 32<<20)
	if err != nil || maxBody < 1 {
		if err == nil {
			err = fmt.Errorf("must be greater than zero")
		}
		return Config{}, fmt.Errorf("SUB2NEW_MAX_BODY_BYTES: %w", err)
	}

	return Config{
		ListenAddr:     listenAddr,
		UpstreamURL:    upstream,
		RequestTimeout: timeout,
		MaxBodyBytes:   maxBody,
	}, nil
}

func durationEnv(name string, fallback time.Duration) (time.Duration, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		if err == nil {
			err = fmt.Errorf("must be greater than zero")
		}
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	return d, nil
}

func int64Env(name string, fallback int64) (int64, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	return n, nil
}

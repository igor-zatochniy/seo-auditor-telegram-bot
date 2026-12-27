package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

// ServeHealth відповідає Docker, чи живий бот. Адреса доступна лише всередині контейнера.
func (a *App) ServeHealth(ctx context.Context, address string) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ready", func(w http.ResponseWriter, r *http.Request) {
		check, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := a.Healthy(check); err != nil {
			slog.Warn("bot is not healthy", "error", err)
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ready\n"))
	})
	server := &http.Server{Addr: address, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	stop := context.AfterFunc(ctx, func() { _ = server.Close() })
	defer stop()
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("health server stopped", "error", err)
	}
}

// AskHealth — перевірка для HEALTHCHECK у Dockerfile.
func AskHealth(address string) error {
	client := &http.Client{Timeout: 4 * time.Second}
	response, err := client.Get("http://" + address + "/ready")
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("bot answered %d", response.StatusCode)
	}
	return nil
}

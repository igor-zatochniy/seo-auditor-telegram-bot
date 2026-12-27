// Команда seobot запускає Telegram-бота SEO Auditor.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/app"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/auditor"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/config"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/pulse"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/store"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/telegram"
)

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(); err != nil {
		slog.Error("bot stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		return app.AskHealth(cfg.HealthAddr)
	}
	if err != nil {
		return err
	}
	if len(os.Args) > 1 {
		if os.Args[1] == "check" {
			return check(cfg)
		}
		return fmt.Errorf("unknown command %q", os.Args[1])
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	opening, cancel := context.WithTimeout(ctx, time.Minute)
	database, err := store.Open(opening, cfg.DatabaseURL)
	cancel()
	if err != nil {
		return err
	}
	defer database.Close()

	bot := app.New(cfg, app.DefaultPace(), database, telegram.New(cfg.TelegramURL, cfg.Token), auditor.NewClient(cfg.AuditorURL, cfg.AuditorToken), pulse.NewChecker(),
		func(ctx context.Context) bool { return pulse.Online(ctx, "api.telegram.org:443") })
	go bot.ServeHealth(ctx, cfg.HealthAddr)
	return bot.Run(ctx)
}

// check — команда для сервера: що працює, а що ні.
func check(cfg config.Config) error {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	engine := auditor.NewClient(cfg.AuditorURL, cfg.AuditorToken)
	var problems error
	for _, part := range []struct {
		name string
		ask  func() error
	}{
		{"База", func() error { return store.Reach(ctx, cfg.DatabaseURL) }},
		{"SEO Auditor", func() error { return engine.Ready(ctx) }},
		{"Сайти для SEO Auditor", func() error { return engine.Reach(ctx, "https://example.com/") }},
		{"Telegram", func() error {
			_, err := telegram.New(cfg.TelegramURL, cfg.Token).Me(ctx)
			return err
		}},
	} {
		err := part.ask()
		if errors.Is(err, auditor.ErrBusy) {
			fmt.Println(part.name + ": саме триває перевірка сайту, спробуйте після неї")
			continue
		}
		if err != nil {
			problems = errors.Join(problems, fmt.Errorf("%s: %w", part.name, err))
			fmt.Println(part.name + ": не відповідає")
			continue
		}
		fmt.Println(part.name + ": працює")
	}
	return problems
}

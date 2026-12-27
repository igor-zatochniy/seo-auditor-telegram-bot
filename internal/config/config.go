// Package config читає налаштування бота зі змінних середовища.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// Limits — скільки дозволено одному чату.
type Limits struct {
	Pages  int // сторінок за одну перевірку
	Checks int // перевірок на добу; 0 — без обмеження
	Sites  int // сайтів під наглядом
}

type Config struct {
	Token        string
	TelegramURL  string
	DatabaseURL  string
	AuditorURL   string
	AuditorToken string
	// OwnerCode — одноразовий код із посилання, яке друкує встановлення: хто відкриє його першим, той і власник.
	OwnerCode string
	Owner     Limits
	Guest     Limits
	// ContactURL — куди веде кнопка «Допомогти з правками»; порожня прибирає кнопку.
	ContactURL string
	ProgramURL string
	HealthAddr string
}

func Load() (Config, error) {
	cfg := Config{
		Token:        value("TELEGRAM_BOT_TOKEN", ""),
		TelegramURL:  value("TELEGRAM_API_URL", "https://api.telegram.org"),
		DatabaseURL:  value("DATABASE_URL", ""),
		AuditorURL:   value("AUDITOR_URL", "http://egress-guard:8080"),
		AuditorToken: value("AUDITOR_TOKEN", ""),
		OwnerCode:    value("OWNER_CODE", ""),
		ContactURL:   value("CONTACT_URL", ""),
		ProgramURL:   value("PROGRAM_URL", "https://github.com/igor-zatochniy/seo-auditor/releases/latest"),
		HealthAddr:   value("HEALTH_ADDR", "127.0.0.1:8081"),
	}
	var problems []error
	for _, required := range []struct{ name, value string }{
		{"TELEGRAM_BOT_TOKEN", cfg.Token}, {"DATABASE_URL", cfg.DatabaseURL}, {"AUDITOR_TOKEN", cfg.AuditorToken}, {"OWNER_CODE", cfg.OwnerCode},
	} {
		if required.value == "" {
			problems = append(problems, fmt.Errorf("%s is required", required.name))
		}
	}
	if cfg.OwnerCode != "" && len(cfg.OwnerCode) < 16 {
		problems = append(problems, errors.New("OWNER_CODE must have at least 16 characters"))
	}
	for _, link := range []struct{ name, value string }{{"CONTACT_URL", cfg.ContactURL}, {"PROGRAM_URL", cfg.ProgramURL}} {
		if link.value == "" {
			continue
		}
		if parsed, err := url.Parse(link.value); err != nil || parsed.Scheme != "https" || parsed.Host == "" {
			problems = append(problems, fmt.Errorf("%s must be an https:// link", link.name))
		}
	}
	for _, limit := range []struct {
		name          string
		target        *int
		def, min, max int
	}{
		{"OWNER_PAGES", &cfg.Owner.Pages, 2000, 1, 20000}, {"OWNER_CHECKS_PER_DAY", &cfg.Owner.Checks, 0, 0, 10000}, {"OWNER_SITES", &cfg.Owner.Sites, 50, 1, 1000},
		{"GUEST_PAGES", &cfg.Guest.Pages, 200, 1, 20000}, {"GUEST_CHECKS_PER_DAY", &cfg.Guest.Checks, 5, 1, 1000}, {"GUEST_SITES", &cfg.Guest.Sites, 3, 1, 100},
	} {
		number, err := strconv.Atoi(value(limit.name, strconv.Itoa(limit.def)))
		if err != nil || number < limit.min || number > limit.max {
			problems = append(problems, fmt.Errorf("%s must be a number from %d to %d", limit.name, limit.min, limit.max))
			continue
		}
		*limit.target = number
	}
	return cfg, errors.Join(problems...)
}

func value(name, fallback string) string {
	if text := strings.TrimSpace(os.Getenv(name)); text != "" {
		return text
	}
	return fallback
}

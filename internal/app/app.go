// Package app — сценарії бота: перевірка сайту, правки, сторож і перелік сайтів.
package app

import (
	"context"
	_ "embed" // аватар бота
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/auditor"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/config"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/pulse"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/store"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/telegram"
)

// Engine — SEO Auditor, який робить повну перевірку.
type Engine interface {
	Start(ctx context.Context, address string, pages int, fast bool) (string, error)
	Progress(ctx context.Context, id string) (auditor.Progress, error)
	Report(ctx context.Context, id string) (*auditor.Report, error)
	Cancel(ctx context.Context, id string) error
	Resume(ctx context.Context, id string) error
	Delete(ctx context.Context, id string) error
	Export(ctx context.Context, id, format string, limit int64) ([]byte, error)
}

// Watcher — швидка перевірка головної сторінки.
type Watcher interface {
	Check(ctx context.Context, address string) pulse.Result
}

// Pace — як часто бот робить фонову роботу. Тести прискорюють її.
type Pace struct {
	Poll     time.Duration // скільки чекати нових повідомлень Telegram
	Progress time.Duration // як часто питати SEO Auditor про хід перевірки
	Refresh  time.Duration // як часто оновлювати повідомлення про хід
	Queue    time.Duration // як часто перевіряти черги без сигналу
	Pulse    time.Duration // як часто сторож дивиться на кожен сайт
	Again    time.Duration // коли перевірити вдруге, якщо сайт не відкрився
	Audit    time.Duration // найдовша перевірка одного сайту
	Turn     time.Duration // скільки перевірка триває без перерви, коли в черзі чекає інший сайт
}

func DefaultPace() Pace {
	return Pace{Poll: 50 * time.Second, Progress: 2 * time.Second, Refresh: 4 * time.Second, Queue: 5 * time.Second,
		Pulse: 10 * time.Minute, Again: time.Minute, Audit: 40 * time.Minute, Turn: 3 * time.Minute}
}

type App struct {
	cfg     config.Config
	pace    Pace
	store   *store.Store
	bot     *telegram.Client
	engine  Engine
	watcher Watcher
	online  func(ctx context.Context) bool
	now     func() time.Time
	name    string // нікнейм бота без @

	audits, notes chan struct{} // будять черги одразу після запису в базу

	mu       sync.Mutex
	polledAt time.Time
}

func New(cfg config.Config, pace Pace, database *store.Store, bot *telegram.Client, engine Engine, watcher Watcher, online func(context.Context) bool) *App {
	return &App{cfg: cfg, pace: pace, store: database, bot: bot, engine: engine, watcher: watcher, online: online, now: time.Now,
		audits: make(chan struct{}, 1), notes: make(chan struct{}, 1)}
}

// Run працює, доки не скасують ctx, і чекає завершення розпочатого.
func (a *App) Run(ctx context.Context) error {
	me, err := a.connect(ctx)
	if err != nil {
		return err
	}
	a.name = me.Username
	slog.Info("bot started", "username", a.name)
	if err := a.bot.SetProfile(ctx, profile()); err != nil {
		slog.Warn("bot profile was not updated", "error", err)
	}
	if err := a.setAvatar(ctx, me.ID); err != nil {
		slog.Warn("bot avatar was not set", "error", err)
	}
	var group sync.WaitGroup
	for _, loop := range []func(context.Context){a.receive, a.runAudits, a.sendNotes, a.watch, a.schedule, a.tidy} {
		group.Go(func() { loop(ctx) })
	}
	group.Wait()
	return nil
}

//go:embed avatar.jpg
var avatar []byte

// setAvatar ставить аватар один раз і лише боту без аватара: той, що власник вибрав у
// BotFather або прибрав, лишається як є.
func (a *App) setAvatar(ctx context.Context, bot int64) error {
	done, err := a.store.State(ctx, stateAvatar)
	if err != nil || done == id(bot) {
		return err
	}
	exists, err := a.bot.HasPhoto(ctx, bot)
	if err != nil {
		return err
	}
	if !exists {
		if err := a.bot.SetPhoto(ctx, avatar); err != nil {
			return err
		}
	}
	return a.store.SetState(ctx, stateAvatar, id(bot))
}

// connect чекає на Telegram: після перезавантаження сервера мережа з'являється не одразу.
func (a *App) connect(ctx context.Context) (telegram.User, error) {
	for wait := time.Second; ; wait = min(2*wait, time.Minute) {
		me, err := a.bot.Me(ctx)
		if err == nil || telegram.Rejected(err) {
			return me, err
		}
		slog.Warn("telegram is unavailable", "error", err, "retry_in", wait)
		if !sleep(ctx, wait) {
			return me, ctx.Err()
		}
	}
}

// Healthy — бот читає повідомлення, а база відповідає.
func (a *App) Healthy(ctx context.Context) error {
	a.mu.Lock()
	polled := a.polledAt
	a.mu.Unlock()
	if a.now().Sub(polled) > a.pace.Poll+2*time.Minute {
		return errors.New("telegram updates are not received")
	}
	return a.store.Ping(ctx)
}

func sleep(ctx context.Context, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// pause чекає сигналу про нову роботу або wait, якщо сигнал загубився.
func pause(ctx context.Context, signal <-chan struct{}, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-signal:
	case <-timer.C:
	}
	return true
}

func wake(signal chan struct{}) {
	select {
	case signal <- struct{}{}:
	default:
	}
}

// failed пише в журнал помилку, якщо це не звичайна зупинка бота.
func failed(ctx context.Context, what string, err error, details ...any) {
	if err != nil && ctx.Err() == nil {
		slog.Error(what, append([]any{"error", err}, details...)...)
	}
}

package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/store"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/telegram"
)

// Види повідомлень, які бот надсилає сам.
const (
	noteResult   = "result"   // перевірку, яку просили, зроблено
	noteChange   = "change"   // планова перевірка: пишемо, лише якщо щось змінилося
	noteIncident = "incident" // сторож помітив подію
	noteLead     = "lead"     // власникові: людина просить про повний аудит або правки
)

type auditNote struct {
	Audit   int64 `json:"audit"`
	Message int64 `json:"message,omitempty"`
}

type incidentNote struct {
	Incident int64 `json:"incident"`
	Closed   bool  `json:"closed,omitempty"`
}

// noteLifetime — запізніле на добу повідомлення вже нікому не допоможе.
const noteLifetime = 24 * time.Hour

func (a *App) sendNotes(ctx context.Context) {
	for ctx.Err() == nil {
		note, err := a.store.NextNote(ctx)
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				failed(ctx, "outgoing messages were not read", err)
			}
			if !pause(ctx, a.notes, a.pace.Queue) {
				return
			}
			continue
		}
		a.settle(ctx, note, a.sendNote(ctx, note))
	}
}

// settle вирішує долю повідомлення: доставлено, спробувати ще або вже марно.
func (a *App) settle(ctx context.Context, note store.Note, err error) {
	switch {
	case err == nil || errors.Is(err, errOld) || errors.Is(err, store.ErrNotFound):
		err = a.store.DropNote(ctx, note.ID)
	case ctx.Err() != nil:
		return
	case telegram.Gone(err):
		err = a.store.Leave(ctx, note.Chat)
	case telegram.Rejected(err) || note.Kind != noteLead && a.now().Sub(note.Created) > noteLifetime:
		slog.Error("message was dropped", "kind", note.Kind, "error", err)
		err = a.store.DropNote(ctx, note.ID)
	default:
		slog.Warn("message will be sent later", "kind", note.Kind, "attempt", note.Attempts+1, "error", err)
		wait := min(10*time.Second<<min(note.Attempts, 6), 10*time.Minute)
		err = a.store.DelayNote(ctx, note.ID, max(wait, telegram.RetryAfter(err)))
	}
	failed(ctx, "message state was not saved", err)
}

func (a *App) sendNote(ctx context.Context, note store.Note) error {
	switch note.Kind {
	case noteResult:
		var data auditNote
		if err := json.Unmarshal(note.Data, &data); err != nil {
			return errOld
		}
		audit, err := a.store.Audit(ctx, data.Audit)
		if err != nil {
			return err
		}
		if audit.Status == store.Done {
			err = a.deliver(ctx, note.Chat, audit)
		} else {
			failure := telegram.Outgoing{Text: failureText(audit)}
			if audit.Reason == reasonThrottled {
				owner, err := a.owner(ctx)
				if err != nil {
					return err
				}
				if failure.Keyboard, err = a.beyond(ctx, audit.Site.Host, owner == note.Chat); err != nil {
					return err
				}
				if owner != note.Chat {
					failure.Text += "\n\nАбо замовте повний аудит: сайт перевірить розробник."
				}
			}
			_, err = a.send(ctx, note.Chat, failure)
		}
		if err == nil && data.Message != 0 {
			// Хід перевірки більше не потрібен. Якщо видалити не вийшло, повідомлення просто лишиться.
			_ = a.bot.Delete(ctx, note.Chat, data.Message)
		}
		return err
	case noteChange:
		var data auditNote
		if err := json.Unmarshal(note.Data, &data); err != nil {
			return errOld
		}
		return a.sendChange(ctx, note, data.Audit)
	case noteIncident:
		var data incidentNote
		if err := json.Unmarshal(note.Data, &data); err != nil {
			return errOld
		}
		incident, err := a.store.Incident(ctx, data.Incident)
		if err != nil {
			return err
		}
		if !data.Closed {
			incident.Closed = nil
		}
		screen, err := a.incidentScreen(ctx, incident)
		if err != nil {
			return err
		}
		if err := a.offerRescue(ctx, note.Chat, incident, &screen); err != nil {
			return err
		}
		screen.Silent = note.Quiet && night(a.now())
		_, err = a.send(ctx, note.Chat, screen)
		return err
	case noteLead:
		var data leadNote
		if err := json.Unmarshal(note.Data, &data); err != nil {
			return errOld
		}
		screen, err := a.leadScreen(ctx, data)
		if err != nil {
			return err
		}
		screen.Silent = note.Quiet && night(a.now())
		_, err = a.send(ctx, note.Chat, screen)
		return err
	}
	return errOld
}

// sendChange порівнює планову перевірку з тим, що чат бачив востаннє.
func (a *App) sendChange(ctx context.Context, note store.Note, auditID int64) error {
	audit, err := a.store.Audit(ctx, auditID)
	if err != nil {
		return err
	}
	seen, err := a.store.Seen(ctx, note.Chat, audit.Site.ID)
	if err != nil {
		return err
	}
	if !seen.Watched {
		return errOld
	}
	shown, err := a.open(ctx, note.Chat, auditID)
	if err != nil {
		return err
	}
	if shown.previous != nil {
		if found := compare(shown.previous, shown.result, shown.result == audit.Changed); found != nil {
			screen, err := a.changeScreen(shown, found)
			if err != nil {
				return err
			}
			screen.Silent = note.Quiet && night(a.now())
			if _, err = a.send(ctx, note.Chat, screen); err != nil {
				return err
			}
		}
	}
	return a.store.Show(ctx, note.Chat, audit)
}

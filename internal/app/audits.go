package app

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"log/slog"
	"time"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/auditor"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/plan"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/pulse"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/store"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/telegram"
)

var errEngineGone = auditor.ErrNotFound

func escape(text string) string { return html.EscapeString(text) }

// engineSilence — скільки SEO Auditor може мовчати, перш ніж про це дізнається власник.
const engineSilence = 5 * time.Minute

// runAudits робить перевірки по одній: стільки ж одночасно виконує й SEO Auditor.
func (a *App) runAudits(ctx context.Context) {
	var lostSince time.Time
	reported := false
	for ctx.Err() == nil {
		audit, err := a.store.NextAudit(ctx)
		if errors.Is(err, store.ErrNotFound) {
			if !pause(ctx, a.audits, a.pace.Queue) {
				return
			}
			continue
		}
		if err == nil {
			err = a.runAudit(ctx, audit)
		}
		if err == nil {
			if reported {
				a.tellOwner(ctx, textEngineFound)
			}
			lostSince, reported = time.Time{}, false
			continue
		}
		if !errors.Is(err, auditor.ErrBusy) {
			failed(ctx, "audit did not run", err)
			if lostSince.IsZero() {
				lostSince = a.now()
			}
			if !reported && a.now().Sub(lostSince) >= engineSilence {
				a.tellOwner(ctx, textEngineLost)
				reported = true
			}
		}
		if !sleep(ctx, a.pace.Queue) {
			return
		}
	}
}

func (a *App) tellOwner(ctx context.Context, text string) {
	owner, err := a.store.State(ctx, stateOwner)
	if err != nil || owner == "" {
		return
	}
	var chat int64
	if json.Unmarshal([]byte(owner), &chat) == nil {
		a.say(ctx, chat, text)
	}
}

func (a *App) runAudit(ctx context.Context, audit *store.Audit) error {
	if audit.Status == store.Queued {
		run, err := a.engine.Start(ctx, audit.URL, audit.Pages, audit.Priority >= priorityOwner)
		var rejected *auditor.RejectedError
		if errors.As(err, &rejected) {
			slog.Warn("address was rejected", "audit", audit.ID, "reason", rejected.Message)
			return a.finish(ctx, audit, store.Outcome{Status: store.Failed, Reason: reasonRejected})
		}
		if err != nil {
			return err
		}
		// Номер аудиту записуємо навіть під час зупинки бота, інакше після запуску його не знайти.
		saved, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		started, err := a.store.StartAudit(saved, audit.ID, run)
		if err != nil || !started {
			return errors.Join(err, a.cancelRun(saved, run))
		}
		now := a.now()
		audit.Run, audit.Started, audit.Status = run, &now, store.Running
		slog.Info("audit started", "audit", audit.ID, "site", audit.Site.Host, "pages", audit.Pages)
	}
	return a.follow(ctx, audit)
}

func (a *App) cancelRun(ctx context.Context, run string) error {
	if err := a.engine.Cancel(ctx, run); err != nil && !errors.Is(err, auditor.ErrNotFound) {
		// Аудит міг завершитися саме зараз: тоді зупиняти вже нічого.
		slog.Info("audit was not canceled", "run", run, "error", err)
	}
	return nil
}

// timeLeft — скільки ще може тривати обхід, щоб повільний сайт не затримав решту черги.
func (a *App) timeLeft(audit *store.Audit) time.Duration {
	limit := max(a.pace.Audit, time.Duration(audit.Pages)*time.Second/2)
	if audit.Started == nil {
		return limit
	}
	return limit - a.now().Sub(*audit.Started)
}

// maxResumes — скільки разів продовжуємо обхід, який обірвав перезапуск SEO Auditor.
const maxResumes = 3

// follow показує хід перевірки й чекає її завершення.
func (a *App) follow(ctx context.Context, audit *store.Audit) error {
	shown := map[int64]string{}
	var refreshed time.Time
	cut, resumes := false, 0
	for {
		status, err := a.store.AuditStatus(ctx, audit.ID)
		if err != nil {
			return err
		}
		if status == store.Canceled {
			return a.cancelRun(ctx, audit.Run)
		}
		progress, err := a.engine.Progress(ctx, audit.Run)
		if errors.Is(err, auditor.ErrNotFound) {
			return a.finish(ctx, audit, store.Outcome{Status: store.Failed, Reason: reasonEmpty})
		}
		if err != nil {
			return err
		}
		late := a.timeLeft(audit) <= 0
		if progress.Run.Interrupted() && !cut && !late && resumes < maxResumes {
			err := a.engine.Resume(ctx, audit.Run)
			if err == nil {
				resumes++
				slog.Warn("interrupted audit continues", "audit", audit.ID, "site", audit.Site.Host, "attempt", resumes)
			} else if !errors.Is(err, auditor.ErrBusy) {
				return err
			}
			if !pause(ctx, a.audits, a.pace.Progress) {
				return ctx.Err()
			}
			continue
		}
		if progress.Run.Done() {
			return a.complete(ctx, audit, cut || late && progress.Run.Interrupted())
		}
		if progress.Run.Interrupted() {
			// Обхід більше ніхто не веде, тож сам він уже не завершиться.
			return a.finish(ctx, audit, store.Outcome{Status: store.Failed, Reason: reasonEmpty})
		}
		if !cut && late {
			// Повільний сайт не має затримувати решту черги: показуємо те, що встигли.
			cut = true
			if err := a.cancelRun(ctx, audit.Run); err != nil {
				return err
			}
		}
		if a.now().Sub(refreshed) >= a.pace.Refresh {
			refreshed = a.now()
			a.refreshProgress(ctx, audit, progress, shown)
		}
		if !pause(ctx, a.audits, a.pace.Progress) {
			return ctx.Err()
		}
	}
}

func (a *App) refreshProgress(ctx context.Context, audit *store.Audit, progress auditor.Progress, shown map[int64]string) {
	waiters, err := a.store.Waiters(ctx, audit.ID)
	if err != nil {
		failed(ctx, "waiters were not read", err)
		return
	}
	text := progressText(audit.Site.Host, progress, audit.Pages, a.timeLeft(audit))
	for _, waiter := range waiters {
		if waiter.Message == 0 || shown[waiter.Chat] == text {
			continue
		}
		shown[waiter.Chat] = text
		err := a.bot.Edit(ctx, waiter.Chat, waiter.Message, telegram.Outgoing{Text: text, Keyboard: stopKeyboard(audit.ID)})
		if err != nil && !telegram.Unchanged(err) && !telegram.Rejected(err) && telegram.RetryAfter(err) == 0 {
			failed(ctx, "progress was not shown", err)
		}
	}
}

// complete забирає результат. Підсумок рахується ще кілька секунд після обходу.
func (a *App) complete(ctx context.Context, audit *store.Audit, cut bool) error {
	var report *auditor.Report
	var err error
	for range 60 {
		if report, err = a.engine.Report(ctx, audit.Run); !errors.Is(err, auditor.ErrNotReady) {
			break
		}
		if !sleep(ctx, a.pace.Progress) {
			return ctx.Err()
		}
	}
	if err != nil && !errors.Is(err, auditor.ErrNotFound) {
		return err
	}
	if report == nil {
		return a.finish(ctx, audit, store.Outcome{Status: store.Failed, Reason: reasonEmpty})
	}
	overview := report.Overview
	if !opened(overview) {
		return a.finish(ctx, audit, store.Outcome{Status: store.Failed, Reason: failureReason(report)})
	}
	result := plan.Build(overview, nil)
	result.Partial, result.Cut = result.Partial || cut, cut
	outcome := store.Outcome{Status: store.Done, Result: &result}
	if since := report.Since; since != nil && (since.Gone != nil || len(since.Fresh) > 0) {
		changed := plan.Build(overview, since)
		changed.Partial, changed.Cut = result.Partial, result.Cut
		outcome.Changed, outcome.SinceRun = &changed, since.ID
	}
	return a.finish(ctx, audit, outcome)
}

// opened — чи відкрилася хоч одна сторінка: інакше оцінка описувала б не сайт, а збій зв'язку.
func opened(overview *auditor.Overview) bool {
	for _, section := range overview.Sections {
		for _, page := range section.Pages {
			if page.Code >= 200 && page.Code < 400 {
				return true
			}
		}
	}
	return false
}

func failureReason(report *auditor.Report) string {
	if notice := report.Overview.Notice; notice != nil {
		switch notice.Kind {
		case auditor.NoticeOffline:
			return reasonOffline
		case auditor.NoticeThrottled:
			return reasonThrottled
		case auditor.NoticeExternal:
			return reasonExternal
		}
	}
	for _, issue := range report.Overview.Issues {
		if issue.Key == "robots_blocked" || issue.Key == "googlebot_blocked" {
			return reasonClosed
		}
	}
	if sections := report.Overview.Sections; len(sections) > 0 && len(sections[0].Pages) > 0 {
		switch sections[0].Pages[0].Code {
		case 401, 403, 429, 503:
			return reasonThrottled
		}
		return reasonOffline
	}
	return reasonEmpty
}

// finish записує результат і ставить у чергу повідомлення тим, хто його чекає.
func (a *App) finish(ctx context.Context, audit *store.Audit, outcome store.Outcome) error {
	waiters, err := a.store.Waiters(ctx, audit.ID)
	if err != nil {
		return err
	}
	var messages []store.Message
	asked := map[int64]bool{}
	for _, waiter := range waiters {
		asked[waiter.Chat] = true
		data, err := json.Marshal(auditNote{Audit: audit.ID, Message: waiter.Message})
		if err != nil {
			return err
		}
		messages = append(messages, store.Message{Chat: waiter.Chat, Kind: noteResult, Data: data})
	}
	if outcome.Status == store.Done {
		watchers, err := a.store.Watchers(ctx, audit.Site.ID)
		if err != nil {
			return err
		}
		for _, chat := range watchers {
			if asked[chat] {
				continue
			}
			data, err := json.Marshal(auditNote{Audit: audit.ID})
			if err != nil {
				return err
			}
			messages = append(messages, store.Message{Chat: chat, Kind: noteChange, Data: data})
		}
	}
	finished, err := a.store.FinishAudit(ctx, audit.ID, outcome, messages)
	if err != nil {
		return err
	}
	slog.Info("audit finished", "audit", audit.ID, "site", audit.Site.Host, "status", outcome.Status, "reason", outcome.Reason, "delivered", finished)
	wake(a.notes)
	return nil
}

// schedule раз на хвилину ставить у чергу щотижневі перевірки.
func (a *App) schedule(ctx context.Context) {
	for {
		sites, err := a.store.DueAudits(ctx, 20)
		failed(ctx, "scheduled audits were not read", err)
		for _, site := range sites {
			// Планова перевірка охоплює стільки ж сторінок, скільки бачив найвимогливіший із тих, хто стежить.
			pages, err := a.store.WatchedPages(ctx, site.ID, a.cfg.Guest.Pages)
			if err == nil {
				_, err = a.store.Request(ctx, 0, site, pages, priorityPlanned)
			}
			if err == nil {
				err = a.store.ScheduleAudit(ctx, site.ID, nextMonday(a.now(), site.ID))
			}
			failed(ctx, "scheduled audit was not queued", err, "site", site.Host)
		}
		if len(sites) > 0 {
			wake(a.audits)
		}
		if !sleep(ctx, min(time.Minute, 12*a.pace.Queue)) {
			return
		}
	}
}

// tidy прибирає старі аудити і в SEO Auditor, і в базі бота, щоб диск не заповнювався.
func (a *App) tidy(ctx context.Context) {
	for {
		if !sleep(ctx, time.Hour) {
			return
		}
		a.clean(ctx)
	}
}

func (a *App) clean(ctx context.Context) {
	stale, err := a.store.StaleRuns(ctx)
	failed(ctx, "old audits were not read", err)
	for audit, run := range stale {
		if err := a.engine.Delete(ctx, run); err != nil {
			failed(ctx, "old audit was not deleted", err, "audit", audit)
			continue
		}
		failed(ctx, "old audit was not marked", a.store.MarkClean(ctx, audit), "audit", audit)
	}
	failed(ctx, "old data was not deleted", a.store.Tidy(ctx))
}

var _ Watcher = (*pulse.Checker)(nil)

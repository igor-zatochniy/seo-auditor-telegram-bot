package app

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/pulse"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/store"
)

const (
	pulseBatch = 40
	pulseLanes = 8
	// Сертифікат зазвичай оновлюється сам задовго до кінця. Останній тиждень, а для
	// коротких сертифікатів остання п'ята частина строку, означає, що оновлення зламалося.
	certificateNotice = 7 * 24 * time.Hour
	certificateShare  = 5
)

// watch — сторож: дивиться на кожен сайт раз на 10 хвилин.
func (a *App) watch(ctx context.Context) {
	for ctx.Err() == nil {
		due, err := a.store.DuePulses(ctx, pulseBatch)
		failed(ctx, "watched sites were not read", err)
		if len(due) == 0 {
			if !sleep(ctx, a.pace.Queue) {
				return
			}
			continue
		}
		var group sync.WaitGroup
		lanes := make(chan struct{}, pulseLanes)
		for _, site := range due {
			lanes <- struct{}{}
			group.Go(func() {
				defer func() { <-lanes }()
				failed(ctx, "site was not watched", a.look(ctx, site), "site", site.Host)
			})
		}
		group.Wait()
	}
}

func (a *App) look(ctx context.Context, site store.Due) error {
	seen := a.watcher.Check(ctx, site.URL)
	if ctx.Err() != nil {
		return nil
	}
	if seen.Network() && !a.online(ctx) {
		// Зв'язку немає в самого сервера: про сайт це нічого не каже.
		return a.store.Postpone(ctx, site.ID, a.pace.Again)
	}
	if seen.State == pulse.Down && site.Fails == 0 {
		// Одна невдача ще не аварія: дивимося вдруге за хвилину.
		return a.store.Record(ctx, site.ID, store.Beat{State: seen.State, Code: seen.Code, Took: seen.Took, Next: a.pace.Again, Fails: 1})
	}
	open, err := a.store.OpenIncidents(ctx, site.ID)
	if err != nil {
		return err
	}
	beat := store.Beat{State: seen.State, Code: seen.Code, Took: seen.Took, Next: a.pace.Pulse, Announce: site.Baseline, Kind: noteIncident,
		Data: func(incident int64, closed bool) ([]byte, error) {
			return json.Marshal(incidentNote{Incident: incident, Closed: closed})
		}}
	if seen.State == pulse.Down {
		beat.Fails = site.Fails + 1
	}
	beat.Open, beat.Close = a.events(site.Host, seen, open)
	if err := a.store.Record(ctx, site.ID, beat); err != nil {
		return err
	}
	if len(beat.Open)+len(beat.Close) > 0 {
		wake(a.notes)
	}
	return nil
}

// events порівнює побачене з відкритими подіями: що почалося і що закінчилося.
func (a *App) events(host string, seen pulse.Result, open []store.Incident) (opened, closed []store.Incident) {
	current := map[string]store.Incident{}
	for _, incident := range open {
		current[incident.Kind] = incident
	}
	set := func(kind string, on bool, reason string, code int, since time.Time) {
		incident, exists := current[kind]
		switch {
		case on && !exists:
			opened = append(opened, store.Incident{Kind: kind, Reason: reason, Code: code, Opened: since})
		case !on && exists:
			closed = append(closed, incident)
		}
	}
	switch seen.State {
	case pulse.Blocked:
		// Сайт не пустив бота: ні про аварію, ні про її кінець судити не можна.
		return nil, nil
	case pulse.Down:
		// Перша невдача була хвилину тому, від неї й рахуємо.
		set(store.KindDown, true, seen.Reason, seen.Code, a.now().Add(-a.pace.Again))
		return opened, nil
	}
	set(store.KindDown, false, "", 0, time.Time{})
	moved := seen.Host() != host
	set(store.KindMoved, moved, seen.Host(), 0, a.now())
	if moved {
		// Решта стосується вже чужого сайту.
		return opened, closed
	}
	set(store.KindNoIndex, seen.NoIndex, "", 0, a.now())
	set(store.KindRobots, seen.RobotsClosed, "", 0, a.now())
	if !seen.CertificateEnds.IsZero() {
		set(store.KindCertificate, seen.CertificateEnds.Sub(a.now()) < min(certificateNotice, seen.CertificateLife/certificateShare), day(seen.CertificateEnds), 0, a.now())
	}
	return opened, closed
}

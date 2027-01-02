package app

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/cards"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/plan"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/store"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/telegram"
)

func digits(value int) string { return strconv.Itoa(value) }

func action(text string, parts ...string) telegram.Button {
	return telegram.Button{Text: text, Data: strings.Join(parts, ":")}
}

func id(value int64) string { return strconv.FormatInt(value, 10) }

func link(text, address string) telegram.Button { return telegram.Button{Text: text, URL: address} }

func (a *App) head(site string, date string) cards.Head {
	return cards.Head{Site: host(site), Date: date, Bot: "@" + a.name}
}

func whole(score *float64) *int {
	if score == nil {
		return nil
	}
	value := plan.Whole(*score)
	return &value
}

func (a *App) programButton() telegram.Button {
	return link("Програма для Windows", a.cfg.ProgramURL)
}

func (a *App) startScreen(greeting string) (telegram.Outgoing, error) {
	picture, err := cards.Start{Head: cards.Head{Bot: "@" + a.name}, Tiles: demoTiles()}.PNG()
	return telegram.Outgoing{Text: greeting + textStart, Photo: picture, Keyboard: telegram.Keyboard{{action("Подивитися приклад", "score", "0")}}}, err
}

// view — результат аудиту очима конкретного чату: з тим, що змінилося від його минулої перевірки.
type view struct {
	audit    *store.Audit
	result   *plan.Result
	previous *plan.Result
	seen     store.Seen
	// owner — дивиться власник бота: йому не пропонуємо його ж допомогу.
	owner bool
	// order — повний аудит, якщо перевірено не весь сайт; без тексту, якщо пропонувати його нікому.
	order telegram.Button
}

var errOld = errors.New("the audit result is gone")

// open готує результат для чату. Чужий результат відкрити не можна.
func (a *App) open(ctx context.Context, chat, auditID int64) (*view, error) {
	if auditID == 0 {
		return demoView(), nil
	}
	audit, err := a.store.Audit(ctx, auditID)
	if errors.Is(err, store.ErrNotFound) || err == nil && audit.Result == nil {
		return nil, errOld
	}
	if err != nil {
		return nil, err
	}
	seen, err := a.store.Seen(ctx, chat, audit.Site.ID)
	if err != nil {
		return nil, err
	}
	owner, err := a.owner(ctx)
	if err != nil {
		return nil, err
	}
	if seen.Audit == 0 && !seen.Watched {
		if owner != chat {
			return nil, errOld
		}
		// Власник відкриває результат із заявки.
		if err := a.store.Show(ctx, chat, audit); err != nil {
			return nil, err
		}
		seen.Audit = audit.ID
	}
	shown := &view{audit: audit, result: audit.Result, seen: seen, owner: owner == chat}
	if !shown.owner && (audit.Result.Limited() || audit.Result.Cut) {
		if shown.order, err = a.orderButton(ctx, audit.Site.Host); err != nil {
			return nil, err
		}
	}
	before := seen.Previous
	if seen.Audit != audit.ID {
		before = seen.Audit
	}
	if before == 0 || before >= audit.ID {
		return shown, nil
	}
	old, err := a.store.Audit(ctx, before)
	if errors.Is(err, store.ErrNotFound) {
		return shown, nil
	}
	if err != nil {
		return nil, err
	}
	shown.previous = old.Result
	if audit.Changed != nil && audit.SinceRun == old.Run {
		shown.result = audit.Changed
	}
	return shown, nil
}

func (a *App) scoreScreen(v *view) (telegram.Outgoing, error) {
	result := v.result
	date := a.checked(v.audit)
	card := cards.Score{Head: a.head(v.audit.Site.Host, day(date)), Now: whole(result.Score), Tiles: result.Tiles, Legend: result.Legend, Pages: plan.Pages(result.Pages)}
	if v.previous != nil {
		card.Was = whole(v.previous.Score)
	}
	switch {
	case result.Score == nil:
		card.Note = "сторінки закриті від Google"
	case result.Starters > 0:
		card.After = plan.Whole(*result.After)
		card.Note = "після " + plan.Count(result.Starters, "правки", "правок", "правок")
		if card.After <= *card.Now {
			card.After, card.Note = 0, "сайт у порядку"
		}
	default:
		card.Note = "сайт у порядку"
	}
	picture, err := card.PNG()
	if err != nil {
		return telegram.Outgoing{}, err
	}
	var keyboard telegram.Keyboard
	audit := id(v.audit.ID)
	if v.order.Text != "" {
		keyboard = append(keyboard, []telegram.Button{v.order})
	}
	if result.Starters > 0 {
		fixes := action("Що виправити першим", "fix", audit, "0")
		if v.order.Text == "" {
			fixes = fixes.Primary()
		}
		keyboard = append(keyboard, []telegram.Button{fixes})
	}
	if v.audit.ID == 0 {
		return telegram.Outgoing{Text: "Це приклад на вигаданому магазині. Надішліть адресу свого сайту, і покажу те саме для нього.", Photo: picture, Keyboard: keyboard}, nil
	}
	if help, wanted := v.helpButton(); wanted {
		keyboard = append(keyboard, []telegram.Button{help})
	}
	watch := action("Стежити за сайтом", "watch", id(v.audit.Site.ID))
	if v.seen.Watched {
		watch = action("Мої сайти", "sites")
	}
	keyboard = append(keyboard, []telegram.Button{watch, action("Звіт PDF", "file", audit)})
	var extra []telegram.Button
	if a.now().Sub(date) > freshResult {
		extra = append(extra, action("Перевірити ще раз", "again", id(v.audit.Site.ID)))
	}
	if v.seen.Watched {
		extra = append(extra, action("Не стежити", "unwatch", id(v.audit.Site.ID)))
	}
	if len(extra) > 0 {
		keyboard = append(keyboard, extra)
	}
	if result.Limited() || result.Cut {
		keyboard = append(keyboard, []telegram.Button{a.programButton()})
	}
	return telegram.Outgoing{Text: a.resultText(v), Photo: picture, Keyboard: keyboard}, nil
}

func (a *App) fixScreen(v *view, at int) (telegram.Outgoing, error) {
	total := v.result.Starters
	if at < 0 || at >= total {
		return telegram.Outgoing{}, errOld
	}
	fix := v.result.Fixes[at]
	date := a.checked(v.audit)
	picture, err := cards.Fix{Head: a.head(v.audit.Site.Host, day(date)), Fix: fix, Position: at + 1, Total: total, Origin: v.result.Origin}.PNG()
	if err != nil {
		return telegram.Outgoing{}, err
	}
	audit := id(v.audit.ID)
	var steps []telegram.Button
	if at > 0 {
		steps = append(steps, action("‹ Попередня", "fix", audit, digits(at-1)))
	}
	if at+1 < total {
		steps = append(steps, action("Наступна ›", "fix", audit, digits(at+1)))
	}
	keyboard := telegram.Keyboard{{action("Завдання для виконавця", "task", audit, digits(at)).Primary()}}
	if len(steps) > 0 {
		keyboard = append(keyboard, steps)
	}
	last := []telegram.Button{action("До оцінки", "score", audit)}
	if help, wanted := v.helpButton(); wanted {
		last = append(last, help)
	}
	return telegram.Outgoing{Text: fixText(&fix), Photo: picture, Keyboard: append(keyboard, last)}, nil
}

// buckets зводить перевірки за добу до потрібної кількості рисок.
func buckets(marks []store.Mark, now time.Time, count int) []int {
	const span = 24 * time.Hour
	result := make([]int, count)
	for _, mark := range marks {
		age := now.Sub(mark.At)
		if age < 0 || age >= span {
			continue
		}
		at := count - 1 - int(age*time.Duration(count)/span)
		switch mark.State {
		case "down":
			result[at] = cards.BeatDown
		case "up":
			if result[at] != cards.BeatDown {
				result[at] = cards.BeatUp
			}
		}
	}
	return result
}

// sitesOnCard — стільки сайтів вміщує картка; решту видно на кнопках.
const sitesOnCard = 8

func (a *App) sitesScreen(ctx context.Context, chat int64) (telegram.Outgoing, error) {
	watched, err := a.store.WatchedSites(ctx, chat)
	if err != nil {
		return telegram.Outgoing{}, err
	}
	if len(watched) == 0 {
		return telegram.Outgoing{Text: textNoSites}, nil
	}
	now := a.now()
	card := cards.Sites{Head: a.head("", day(now))}
	var keyboard telegram.Keyboard
	for i, site := range watched {
		row := cards.Site{Name: host(site.Host), Text: "чекає першої перевірки"}
		if site.Audit != 0 {
			audit, err := a.store.Audit(ctx, site.Audit)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return telegram.Outgoing{}, err
			}
			if err == nil && audit.Result != nil {
				row.Score = whole(audit.Result.Score)
				if audit.Finished != nil {
					row.Text = "весь сайт перевірено " + day(*audit.Finished)
				}
				if site.Previous != 0 && row.Score != nil {
					if old, err := a.store.Audit(ctx, site.Previous); err == nil && old.Result != nil && old.Result.Score != nil {
						row.Delta = *row.Score - plan.Whole(*old.Result.Score)
					}
				}
			}
		}
		incidents, err := a.store.OpenIncidents(ctx, site.ID)
		if err != nil {
			return telegram.Outgoing{}, err
		}
		for _, incident := range incidents {
			row.Bad = true
			switch incident.Kind {
			case store.KindDown:
				row.Text = "не відкривається з " + moment(incident.Opened, now)
			case store.KindNoIndex, store.KindRobots:
				row.Text = "закритий від Google"
			case store.KindMoved:
				row.Text = "веде на " + host(incident.Reason)
			case store.KindCertificate:
				row.Text = "сертифікат діє до " + incident.Reason
			}
			if incident.Kind == store.KindDown {
				break
			}
		}
		if i < sitesOnCard {
			marks, err := a.store.Beats(ctx, site.ID, 24*time.Hour)
			if err != nil {
				return telegram.Outgoing{}, err
			}
			row.Beats = buckets(marks, now, 48)
			card.Sites = append(card.Sites, row)
		}
		button := action(host(site.Host), "site", id(site.ID))
		if len(keyboard) > 0 && len(keyboard[len(keyboard)-1]) < 2 {
			keyboard[len(keyboard)-1] = append(keyboard[len(keyboard)-1], button)
		} else {
			keyboard = append(keyboard, []telegram.Button{button})
		}
	}
	picture, err := card.PNG()
	text := "Стежу за " + plan.Count(len(watched), "сайтом", "сайтами", "сайтами") + ". Натисніть сайт, щоб відкрити правки, або надішліть нову адресу."
	return telegram.Outgoing{Text: text, Photo: picture, Keyboard: keyboard}, err
}

func settingsScreen(chat store.Chat) telegram.Outgoing {
	sound, next := "Уночі: зі звуком", "on"
	text := "Повідомлення сторожа приходять зі звуком у будь-який час."
	if chat.QuietNights {
		sound, next = "Уночі: без звуку", "off"
		text = "З 23:00 до 07:00 за Києвом повідомлення сторожа приходять без звуку."
	}
	return telegram.Outgoing{Text: bold("Налаштування") + "\n" + text, Keyboard: telegram.Keyboard{{action(sound, "quiet", next)}, {action("Видалити мої дані", "forget")}}}
}

func (a *App) incidentScreen(ctx context.Context, incident store.Incident) (telegram.Outgoing, error) {
	site, err := a.store.SiteByID(ctx, incident.Site)
	if err != nil {
		return telegram.Outgoing{}, err
	}
	marks, err := a.store.Beats(ctx, site.ID, 24*time.Hour)
	if err != nil {
		return telegram.Outgoing{}, err
	}
	now := a.now()
	title, text := incidentTitle(incident), incidentText(incident, now)
	picture, err := cards.Pulse{Head: a.head(site.Host, clock(now)), Title: title, Text: text, Beats: buckets(marks, now, 72), Bad: incident.Closed == nil}.PNG()
	if err != nil {
		return telegram.Outgoing{}, err
	}
	return telegram.Outgoing{Text: bold(host(site.Host)+": "+lowerFirst(title)) + "\n" + text, Photo: picture,
		Keyboard: telegram.Keyboard{{link("Відкрити сайт", site.URL), action("Мої сайти", "sites")}}}, nil
}

func upperFirst(text string) string {
	runes := []rune(text)
	return strings.ToUpper(string(runes[:1])) + string(runes[1:])
}

func lowerFirst(text string) string {
	runes := []rune(text)
	return strings.ToLower(string(runes[:1])) + string(runes[1:])
}

// changeRows — стільки рядків вміщує картка змін.
const changeRows = 5

func (a *App) changeScreen(v *view, change *change) (telegram.Outgoing, error) {
	card := cards.Change{Head: a.head(v.audit.Site.Host, day(a.now())), Now: whole(v.result.Score), Title: change.title(), Bad: len(change.fresh) > 0}
	if v.previous != nil {
		card.Was = whole(v.previous.Score)
	}
	next := action("Відкрити результат", "score", id(v.audit.ID))
	if card.Bad {
		first := change.fresh[0]
		if len(change.fresh) == 1 && (first.Key == "gone" || len(first.Rows) > 1 && first.Rows[0].HTTP != "") {
			for _, row := range first.Rows[:min(len(first.Rows), changeRows)] {
				card.Rows = append(card.Rows, cards.Row{Text: plan.Path(row.URL), Code: row.HTTP})
			}
			card.More = max(0, first.Count-len(card.Rows))
		} else {
			for _, fix := range change.fresh[:min(len(change.fresh), changeRows)] {
				card.Rows = append(card.Rows, cards.Row{Text: fix.Act, Bad: true})
			}
			card.More = len(change.fresh) - len(card.Rows)
		}
		// Нові проблеми стоять у плані першими.
		next = action("Що виправити", "fix", id(v.audit.ID), "0")
	} else {
		for _, fix := range change.closed[:min(len(change.closed), changeRows)] {
			card.Rows = append(card.Rows, cards.Row{Text: fix.Act, Done: true})
		}
		card.More = len(change.closed) - len(card.Rows)
	}
	picture, err := card.PNG()
	if err != nil {
		return telegram.Outgoing{}, err
	}
	text := bold(host(v.audit.Site.Host) + ": " + lowerFirst(card.Title))
	if card.Was != nil && card.Now != nil && *card.Was != *card.Now {
		text += "\nОцінка " + digits(*card.Was) + " → " + digits(*card.Now) + "."
	}
	keyboard := telegram.Keyboard{{next.Primary()}}
	if help, wanted := v.helpButton(); wanted && card.Bad {
		keyboard = append(keyboard, []telegram.Button{help})
	}
	return telegram.Outgoing{Text: text, Photo: picture, Keyboard: append(keyboard, []telegram.Button{action("Мої сайти", "sites")})}, nil
}

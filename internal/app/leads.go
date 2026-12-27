package app

import (
	"context"
	"encoding/json"
	"html"
	"strconv"
	"strings"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/plan"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/store"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/telegram"
)

// leadNote — заявка на шляху до власника. Після відправлення запис видаляється, тому ім'я
// людини лишається тільки в його чаті.
type leadNote struct {
	Audit    int64  `json:"audit"`
	Chat     int64  `json:"chat"`
	User     int64  `json:"user"`
	Name     string `json:"name"`
	Username string `json:"username,omitempty"`
}

const textHelpWanted = "Допомогти з правками"

// owner — чат власника; 0, доки бота ніхто не взяв собі.
func (a *App) owner(ctx context.Context) (int64, error) {
	value, err := a.store.State(ctx, stateOwner)
	if err != nil || value == "" {
		return 0, err
	}
	return strconv.ParseInt(value, 10, 64)
}

// helpButton — заявка власнику. Самому власникові й здоровому сайту вона ні до чого.
func (v *view) helpButton() (telegram.Button, bool) {
	if v.audit.ID == 0 || v.owner || v.result.Starters == 0 || v.result.Healthy() {
		return telegram.Button{}, false
	}
	return action(textHelpWanted, "help", id(v.audit.ID)), true
}

// offerHelp пояснює, що саме побачить розробник, перш ніж щось надсилати.
func (a *App) offerHelp(v *view, user telegram.User) telegram.Outgoing {
	text := "Надішлю розробнику бота заявку: ваше ім'я в Telegram, сайт " + bold(host(v.audit.Site.Host)) + ", оцінку й перелік правок. Він відповість вам у Telegram."
	keyboard := telegram.Keyboard{{action("Надіслати заявку", "lead", id(v.audit.ID)).Primary()}}
	if user.Username == "" && a.cfg.ContactURL != "" {
		text += "\n\nУ вас немає нікнейма, тому розробник може не зуміти вам написати. Надійніше написати йому самим."
		keyboard = append(keyboard, []telegram.Button{link("Написати розробнику", a.cfg.ContactURL)})
	}
	return telegram.Outgoing{Text: text, Keyboard: append(keyboard, []telegram.Button{action("Не треба", "close")})}
}

// offerRescue додає заявку під повідомлення сторожа: саме тоді допомога потрібна найбільше.
func (a *App) offerRescue(ctx context.Context, chat int64, incident store.Incident, screen *telegram.Outgoing) error {
	if incident.Closed != nil {
		return nil
	}
	owner, err := a.owner(ctx)
	if err != nil || owner == 0 || owner == chat {
		return err
	}
	seen, err := a.store.Seen(ctx, chat, incident.Site)
	if err != nil || seen.Audit == 0 {
		return err
	}
	screen.Keyboard = append(telegram.Keyboard{{action("Потрібна допомога", "help", id(seen.Audit))}}, screen.Keyboard...)
	return nil
}

func (a *App) sendLead(ctx context.Context, v *view, chat int64, user telegram.User) (telegram.Outgoing, error) {
	owner, err := a.owner(ctx)
	if err != nil {
		return telegram.Outgoing{}, err
	}
	if owner == 0 {
		return telegram.Outgoing{}, errOld
	}
	data, err := json.Marshal(leadNote{Audit: v.audit.ID, Chat: chat, User: user.ID, Name: strings.TrimSpace(user.FirstName + " " + user.LastName), Username: user.Username})
	if err != nil {
		return telegram.Outgoing{}, err
	}
	added, err := a.store.AddLead(ctx, chat, v.audit.Site.ID, store.Message{Chat: owner, Kind: noteLead, Data: data})
	if err != nil {
		return telegram.Outgoing{}, err
	}
	text := "Заявку щодо " + bold(host(v.audit.Site.Host)) + " уже надіслано."
	if added {
		text = "Заявку щодо " + bold(host(v.audit.Site.Host)) + " надіслано. Розробник бачить оцінку й правки та відповість вам у Telegram."
		wake(a.notes)
	}
	var keyboard telegram.Keyboard
	if a.cfg.ContactURL != "" {
		text += "\n\nЯкщо хочете щось додати, напишіть йому самі."
		keyboard = telegram.Keyboard{{link("Написати розробнику", a.cfg.ContactURL)}}
	}
	return telegram.Outgoing{Text: text, Keyboard: keyboard}, nil
}

// leadScreen — готова заявка для власника: хто, який сайт і що виправляти.
func (a *App) leadScreen(ctx context.Context, lead leadNote) (telegram.Outgoing, error) {
	audit, err := a.store.Audit(ctx, lead.Audit)
	if err != nil {
		return telegram.Outgoing{}, err
	}
	if audit.Result == nil {
		return telegram.Outgoing{}, errOld
	}
	incidents, err := a.store.OpenIncidents(ctx, audit.Site.ID)
	if err != nil {
		return telegram.Outgoing{}, err
	}
	source, err := a.store.SourceOf(ctx, lead.Chat)
	if err != nil {
		return telegram.Outgoing{}, err
	}
	name := lead.Name
	if name == "" {
		name = "Без імені"
	}
	from := `<a href="tg://user?id=` + id(lead.User) + `">` + html.EscapeString(clip(name, 100)) + "</a>"
	keyboard := telegram.Keyboard{{action("Відкрити результат", "score", id(audit.ID))}}
	if lead.Username != "" {
		from += ", @" + html.EscapeString(lead.Username)
		keyboard = append(telegram.Keyboard{{link("Написати", "https://t.me/"+lead.Username).Primary()}}, keyboard...)
	}
	result := audit.Result
	lines := []string{bold("Заявка: " + host(audit.Site.Host)), from, ""}
	if result.Score != nil {
		lines = append(lines, "Оцінка "+digits(plan.Whole(*result.Score))+" зі 100. "+promise(result, plan.Whole(*result.Score)))
	}
	lines = append(lines, "Перевірено "+plan.Count(result.Pages, "сторінку", "сторінки", "сторінок")+".")
	if top := topFixes(result); top != "" {
		lines = append(lines, "", top)
	}
	for _, incident := range incidents {
		lines = append(lines, "", "Зараз: "+html.EscapeString(lowerFirst(incidentTitle(incident)))+".")
	}
	if source != "" {
		lines = append(lines, "", "Мітка посилання: "+html.EscapeString(source))
	}
	return telegram.Outgoing{Text: strings.Join(lines, "\n"), Keyboard: keyboard}, nil
}

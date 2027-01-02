package app

import (
	"context"
	"encoding/json"
	"errors"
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
	// Service — ключ послуги. Порожній у заявках, які стояли в черзі до появи повного аудиту.
	Service string `json:"service,omitempty"`
	Site    int64  `json:"site,omitempty"`
	// Price — ціна, яку людина бачила, коли надсилала заявку.
	Price    string `json:"price,omitempty"`
	Audit    int64  `json:"audit,omitempty"`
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

// offer описує послугу, ціну й те, що саме побачить розробник, перш ніж щось надсилати.
func (a *App) offer(ctx context.Context, wanted request, user telegram.User, send telegram.Button) (telegram.Outgoing, error) {
	cost, err := a.price(ctx, wanted.service)
	if err != nil {
		return telegram.Outgoing{}, err
	}
	shared := "ваше ім'я в Telegram і сайт"
	if wanted.audit != 0 {
		shared = "ваше ім'я в Telegram, сайт, оцінку й перелік правок"
	}
	text := bold(wanted.service.name+": "+host(wanted.site.Host)) + "\n\n" + wanted.service.work + "\n\n" + cost.terms(wanted.service.size) +
		"\n\nНадішлю розробнику бота заявку: " + shared + ". Він відповість вам у Telegram."
	keyboard := telegram.Keyboard{{send.Primary()}}
	if user.Username == "" && a.cfg.ContactURL != "" {
		text += "\n\nУ вас немає нікнейма, тому розробник може не зуміти вам написати. Надійніше написати йому самим."
		keyboard = append(keyboard, []telegram.Button{link("Написати розробнику", a.cfg.ContactURL)})
	}
	return telegram.Outgoing{Text: text, Keyboard: append(keyboard, []telegram.Button{action("Не треба", "close")})}, nil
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

func (a *App) sendLead(ctx context.Context, wanted request, chat int64, user telegram.User) (telegram.Outgoing, error) {
	owner, err := a.owner(ctx)
	if err != nil {
		return telegram.Outgoing{}, err
	}
	if owner == 0 {
		return telegram.Outgoing{}, errOld
	}
	cost, err := a.price(ctx, wanted.service)
	if err != nil {
		return telegram.Outgoing{}, err
	}
	data, err := json.Marshal(leadNote{Service: wanted.service.key, Site: wanted.site.ID, Price: cost.String(), Audit: wanted.audit,
		Chat: chat, User: user.ID, Name: strings.TrimSpace(user.FirstName + " " + user.LastName), Username: user.Username})
	if err != nil {
		return telegram.Outgoing{}, err
	}
	about := wanted.service.about
	if about == "" {
		about = "щодо "
	}
	about = "Заявку " + about + bold(host(wanted.site.Host))
	added, err := a.store.AddLead(ctx, chat, wanted.site.ID, wanted.service.key, store.Message{Chat: owner, Kind: noteLead, Data: data})
	text, more := about+" уже надіслано.", "Якщо хочете щось додати, напишіть йому самі."
	switch {
	case errors.Is(err, store.ErrManyLeads):
		text, more = "Цю заявку не надіслано: на сьогодні їх від вас уже забагато.", "Напишіть розробнику самі або спробуйте завтра."
	case err != nil:
		return telegram.Outgoing{}, err
	case added:
		text = about + " надіслано. Розробник відповість вам у Telegram."
		if wanted.audit != 0 {
			text = about + " надіслано. Розробник бачить оцінку й правки та відповість вам у Telegram."
		}
		wake(a.notes)
	}
	var keyboard telegram.Keyboard
	if a.cfg.ContactURL != "" {
		text += "\n\n" + more
		keyboard = telegram.Keyboard{{link("Написати розробнику", a.cfg.ContactURL)}}
	}
	return telegram.Outgoing{Text: text, Keyboard: keyboard}, nil
}

// leadAudit — результат, із яким прийшла заявка. Якщо його немає, лишається сам сайт.
func (a *App) leadAudit(ctx context.Context, lead leadNote) (*store.Audit, error) {
	if lead.Audit != 0 {
		audit, err := a.store.Audit(ctx, lead.Audit)
		if err == nil || lead.Site == 0 || !errors.Is(err, store.ErrNotFound) {
			return audit, err
		}
	}
	site, err := a.store.SiteByID(ctx, lead.Site)
	return &store.Audit{Site: site}, err
}

// leadScreen — готова заявка для власника: хто, який сайт, чого хоче і що виправляти.
func (a *App) leadScreen(ctx context.Context, lead leadNote) (telegram.Outgoing, error) {
	audit, err := a.leadAudit(ctx, lead)
	if err != nil {
		return telegram.Outgoing{}, err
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
	var keyboard telegram.Keyboard
	if audit.Result != nil {
		keyboard = telegram.Keyboard{{action("Відкрити результат", "score", id(audit.ID))}}
	}
	if lead.Username != "" {
		from += ", @" + html.EscapeString(lead.Username)
		keyboard = append(telegram.Keyboard{{link("Написати", "https://t.me/"+lead.Username).Primary()}}, keyboard...)
	}
	lines := []string{bold(strings.TrimSpace("Заявка "+serviceOf(lead.Service).about) + ": " + host(audit.Site.Host)), from}
	if lead.Price != "" {
		lines = append(lines, "Ціна в боті: "+html.EscapeString(lead.Price))
	}
	lines = append(lines, "")
	if audit.Result != nil {
		lines = append(lines, foundText(audit.Result)...)
	} else {
		reason, err := a.store.LastFailure(ctx, audit.Site.ID)
		if err != nil {
			return telegram.Outgoing{}, err
		}
		if reason != "" {
			lines = append(lines, "Перевірка не вдалася: "+reasonText(reason)+".")
		} else {
			lines = append(lines, "Бот цей сайт для людини не перевірив.")
		}
	}
	for _, incident := range incidents {
		lines = append(lines, "", "Зараз: "+html.EscapeString(lowerFirst(incidentTitle(incident)))+".")
	}
	if source != "" {
		lines = append(lines, "", "Мітка посилання: "+html.EscapeString(source))
	}
	return telegram.Outgoing{Text: strings.Join(lines, "\n"), Keyboard: keyboard}, nil
}

// foundText — що показала перевірка сайту, з якою прийшла заявка.
func foundText(result *plan.Result) []string {
	var lines []string
	if result.Score != nil {
		lines = append(lines, "Оцінка "+digits(plan.Whole(*result.Score))+" зі 100. "+promise(result, plan.Whole(*result.Score)))
	}
	if result.Limited() || result.Cut {
		lines = append(lines, coverage(result))
	} else {
		lines = append(lines, "Перевірено "+plan.Count(result.Pages, "сторінку", "сторінки", "сторінок")+".")
	}
	if top := topFixes(result); top != "" {
		lines = append(lines, "", top)
	}
	return lines
}

package app

import (
	"context"
	"errors"
	"html"
	"strings"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/plan"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/store"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/telegram"
)

// service — послуга розробника, яку бот пропонує людям.
type service struct {
	key  string // у заявці
	name string
	work string // що зробить розробник
	// word — як власник називає послугу в /price, state — де бот зберігає її ціну.
	word, state string
}

var (
	fullAudit = service{key: store.LeadAudit, name: "Повний аудит", word: "аудит", state: "price_audit",
		work: "Розробник бота перевірить усі сторінки сайту й сам перегляне результат.\n\nВи отримаєте:\n" +
			"• звіт PDF: що виправити першим і чому\n• файл з усіма адресами для того, хто вноситиме правки"}
	fixHelp = service{key: store.LeadFixes, name: "Допомога з правками", word: "правки", state: "price_fixes",
		work: "Розробник бота внесе потрібні правки й ще раз перевірить сайт. Для цього йому знадобиться доступ до сайту."}
	services = []service{fullAudit, fixHelp}
)

// price — ціна й термін так, як їх написав власник. Порожні, якщо він їх не вказав.
type price struct{ sum, term string }

func (p price) String() string {
	if p.term == "" {
		return p.sum
	}
	return p.sum + ", " + p.term
}

func parsePrice(text string) price {
	sum, term, _ := strings.Cut(strings.Join(strings.Fields(text), " "), ", ")
	return price{sum: sum, term: term}
}

func (a *App) price(ctx context.Context, offered service) (price, error) {
	text, err := a.store.State(ctx, offered.state)
	return parsePrice(text), err
}

// terms — ціна й термін під описом послуги.
func (p price) terms() string {
	switch {
	case p.sum == "":
		return "Ціну й термін він назве до початку роботи."
	case p.term == "":
		return "Ціна: " + bold(p.sum) + "\n\nОстаточну ціну й термін він підтвердить до початку роботи."
	}
	return "Ціна: " + bold(p.sum) + "\nТермін: " + bold(p.term) + "\n\nОстаточну ціну й термін він підтвердить до початку роботи."
}

// orderButton — повний аудит із ціною. Telegram вміщує в кнопку 64 байти: якщо адреса довша,
// кнопка веде просто до розробника.
func (a *App) orderButton(ctx context.Context, site string) (telegram.Button, error) {
	cost, err := a.price(ctx, fullAudit)
	if err != nil {
		return telegram.Button{}, err
	}
	text := fullAudit.name
	if cost.sum != "" {
		text += ", " + cost.sum
	}
	if data := "order:" + site; len(data) <= 64 {
		return action(text, data).Primary(), nil
	}
	if a.cfg.ContactURL == "" {
		return telegram.Button{}, nil
	}
	return link(text, a.cfg.ContactURL).Primary(), nil
}

// beyond — кнопки там, де безкоштовна перевірка закінчується: спершу повний аудит, потім
// програма. Власникові його ж послугу не пропонуємо.
func (a *App) beyond(ctx context.Context, site string, owner bool) (telegram.Keyboard, error) {
	keyboard := telegram.Keyboard{{a.programButton()}}
	if owner {
		return keyboard, nil
	}
	order, err := a.orderButton(ctx, site)
	if err == nil && order.Text != "" {
		keyboard = append(telegram.Keyboard{{order}}, keyboard...)
	}
	return keyboard, err
}

// request — про що людина просить розробника.
type request struct {
	service service
	site    store.Site
	// audit — останній результат, який бачила людина; 0, якщо сайт перевірити не вдалося.
	audit int64
}

// order збирає прохання про повний аудит. Він можливий і без результату: перевірки на сьогодні
// закінчилися або сайт не пустив бота.
func (a *App) order(ctx context.Context, chat int64, name string) (request, error) {
	site, err := a.store.SiteByHost(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return request{}, errOld
	}
	if err != nil {
		return request{}, err
	}
	seen, err := a.store.Seen(ctx, chat, site.ID)
	return request{service: fullAudit, site: site, audit: seen.Audit}, err
}

// servicesText — послуги в довідці для людей.
func (a *App) servicesText(ctx context.Context) (string, error) {
	lines := []string{"<b>Послуги розробника.</b> Якщо безкоштовної перевірки мало:"}
	known := false
	for _, offered := range services {
		cost, err := a.price(ctx, offered)
		if err != nil {
			return "", err
		}
		line := "• " + lowerFirst(offered.name)
		if cost.sum != "" {
			line += ": " + html.EscapeString(cost.String())
			known = true
		}
		lines = append(lines, line)
	}
	if !known {
		lines = append(lines, "Ціну розробник назве до початку роботи.")
	}
	return strings.Join(lines, "\n"), nil
}

const priceLimit = 60

// pricesScreen показує власникові ціни, які бачать люди, і як їх змінити.
func (a *App) pricesScreen(ctx context.Context) (telegram.Outgoing, error) {
	lines := []string{bold("Ціни, які бачать люди")}
	for _, offered := range services {
		cost, err := a.price(ctx, offered)
		if err != nil {
			return telegram.Outgoing{}, err
		}
		value := "не вказано"
		if cost.sum != "" {
			value = html.EscapeString(cost.String())
		}
		lines = append(lines, offered.name+": "+value)
	}
	lines = append(lines, "", "Щоб змінити ціну, надішліть її повідомленням. Після коми допишіть термін:",
		"<code>/price аудит від 27 000 грн, 7 робочих днів</code>",
		"<code>/price правки 1 600 грн за годину</code>",
		"", "Щоб прибрати ціну: <code>/price аудит -</code>. Тоді бот скаже, що ви назвете її самі.")
	return telegram.Outgoing{Text: strings.Join(lines, "\n")}, nil
}

// setPrice змінює ціну з повідомлення «аудит від 27 000 грн, 7 робочих днів».
func (a *App) setPrice(ctx context.Context, text string) (telegram.Outgoing, error) {
	word, rest, _ := strings.Cut(strings.Join(strings.Fields(text), " "), " ")
	for _, offered := range services {
		if !strings.EqualFold(word, offered.word) || rest == "" {
			continue
		}
		if rest == "-" {
			rest = ""
		}
		if len([]rune(rest)) > priceLimit {
			return telegram.Outgoing{Text: "Ціна з терміном має вміститися в " + plan.Count(priceLimit, "знак", "знаки", "знаків") + "."}, nil
		}
		if err := a.store.SetState(ctx, offered.state, rest); err != nil {
			return telegram.Outgoing{}, err
		}
	}
	return a.pricesScreen(ctx)
}

const textLinks = "Для кожної спільноти, сайту чи допису робіть окреме посилання: у /stats буде видно, звідки приходять люди й заявки.\n\n" +
	"Надішліть мітку латиницею, можна кілька одразу:\n<code>/link seo_chat ppc_chat</code>"

// linksText — посилання на бота з мітками, які назвав власник.
func (a *App) linksText(text string) string {
	names := strings.FieldsFunc(text, func(r rune) bool { return r == ' ' || r == ',' })
	if len(names) == 0 {
		return textLinks
	}
	lines := []string{}
	for _, name := range names[:min(len(names), 20)] {
		// Посилання owner- та in- відкривають доступ, тому міткою бути не можуть.
		if label(name) == "" || access(name) {
			return "Мітка " + bold(clip(name, 40)) + " не підходить: лише латинські літери, цифри, _ і -, до 32 знаків, і не починається з owner- чи in-."
		}
		lines = append(lines, "https://t.me/"+a.name+"?start="+name)
	}
	return strings.Join(lines, "\n") + "\n\nЛюдей і заявки за мітками показує /stats."
}

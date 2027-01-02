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
	// about — послуга в заголовку заявки; порожня для правок, бо заявка спершу була лише на них.
	about string
	// size — що стоїть після ціни: термін разової роботи чи обсяг щомісячної.
	size string
	// word — як власник називає послугу в /price, state — де бот зберігає її ціну.
	word, state string
}

var (
	fullAudit = service{key: store.LeadAudit, name: "Повний аудит", about: "на повний аудит ", size: "термін", word: "аудит", state: "price_audit",
		work: "Розробник бота перевірить усі сторінки сайту й сам перегляне результат.\n\nВи отримаєте:\n" +
			"• звіт PDF: що виправити першим і чому\n• файл з усіма адресами для того, хто вноситиме правки"}
	fixHelp = service{key: store.LeadFixes, name: "Допомога з правками", size: "термін", word: "правки", state: "price_fixes",
		work: "Розробник бота внесе потрібні правки й ще раз перевірить сайт. Для цього йому знадобиться доступ до сайту."}
	support = service{key: store.LeadSupport, name: "Щомісячна підтримка", about: "на підтримку ", size: "обсяг", word: "підтримка", state: "price_support",
		work: "Розробник бота щомісяця дбатиме про сайт: стежитиме, щоб він працював і був відкритий для Google, і вноситиме правки з плану.\n\nВи отримаєте:\n" +
			"• контроль сайту протягом місяця\n• правки, які ви погодили\n• звіт 1-го числа: що зроблено й що змінилося\n\nДля правок знадобиться доступ до сайту."}
	services = []service{fullAudit, fixHelp, support}
)

// serviceOf знаходить послугу за ключем. Без ключа це правки: так працюють кнопки й заявки,
// надіслані до появи інших послуг.
func serviceOf(key string) service {
	for _, offered := range services {
		if offered.key == key {
			return offered
		}
	}
	return fixHelp
}

// price — ціна й термін або обсяг так, як їх написав власник. Порожні, якщо він їх не вказав.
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
func (p price) terms(size string) string {
	if p.sum == "" {
		return "Ціну й " + size + " він назве до початку роботи."
	}
	text := "Ціна: " + bold(p.sum)
	if p.term != "" {
		text += "\n" + upperFirst(size) + ": " + bold(p.term)
	}
	return text + "\n\nОстаточну ціну й " + size + " він підтвердить до початку роботи."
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
	return a.siteButton(text, "order:"+site).Primary(), nil
}

// siteButton — кнопка послуги для сайту без результату перевірки; без тексту, якщо вести нікуди.
func (a *App) siteButton(text, data string) telegram.Button {
	switch {
	case len(data) <= 64:
		return action(text, data)
	case a.cfg.ContactURL != "":
		return link(text, a.cfg.ContactURL)
	}
	return telegram.Button{}
}

// repairButton — правки для сайту, який не вдалося навіть відкрити чи обійти.
func (a *App) repairButton(site string) telegram.Button {
	return a.siteButton(textHelpWanted, "order:"+site+":"+fixHelp.key)
}

// supportButton — підтримка для того, хто вже має план правок. Власникові й сайту без правок
// вона ні до чого.
func (a *App) supportButton(ctx context.Context, v *view) (telegram.Button, bool, error) {
	if v.audit.ID == 0 || v.owner || v.result.Starters == 0 {
		return telegram.Button{}, false, nil
	}
	cost, err := a.price(ctx, support)
	text := support.name
	if cost.sum != "" {
		// Коротка назва, щоб ціна вмістилася на екрані телефона.
		text = "Підтримка, " + cost.sum
	}
	return action(text, "help", id(v.audit.ID), support.key), err == nil, err
}

// rescue додає до невдалої перевірки послугу розробника. Людина з таким сайтом не має лишитися
// із самою порадою: полагодити його комусь доведеться.
func (a *App) rescue(ctx context.Context, chat int64, audit *store.Audit) (telegram.Outgoing, error) {
	screen := telegram.Outgoing{Text: failureText(audit)}
	owner, err := a.owner(ctx)
	if err != nil {
		return screen, err
	}
	if owner == 0 || owner == chat {
		if audit.Reason == reasonThrottled {
			screen.Keyboard = telegram.Keyboard{{a.programButton()}}
		}
		return screen, nil
	}
	order, err := a.orderButton(ctx, audit.Site.Host)
	if err != nil {
		return screen, err
	}
	next := a.programButton()
	switch audit.Reason {
	case reasonThrottled:
		screen.Text += "\n\nАбо замовте повний аудит: сайт перевірить розробник."
	case reasonClosed:
		screen.Text += "\n\nРозробник може відкрити сайт для Google, а повний аудит покаже, що ще йому заважає."
		next = a.repairButton(audit.Site.Host)
	default:
		screen.Text += "\n\nАбо замовте повний аудит: розробник з'ясує, що заважає перевірці, і перевірить сайт сам."
	}
	for _, button := range []telegram.Button{order, next} {
		if button.Text != "" {
			screen.Keyboard = append(screen.Keyboard, []telegram.Button{button})
		}
	}
	return screen, nil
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

// order збирає прохання щодо сайту за його адресою. Результату може й не бути: перевірки на
// сьогодні закінчилися або сайт не вдалося перевірити.
func (a *App) order(ctx context.Context, chat int64, name string, wanted service) (request, error) {
	site, err := a.store.SiteByHost(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		return request{}, errOld
	}
	if err != nil {
		return request{}, err
	}
	seen, err := a.store.Seen(ctx, chat, site.ID)
	return request{service: wanted, site: site, audit: seen.Audit}, err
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
	lines = append(lines, "", "Щоб змінити ціну, надішліть її повідомленням. Після коми допишіть термін або обсяг:",
		"<code>/price аудит від 12 000 грн, 7 робочих днів</code>",
		"<code>/price правки 1 200 грн за годину</code>",
		"<code>/price підтримка від 12 000 грн на місяць, 10 годин роботи</code>",
		"", "Щоб прибрати ціну: <code>/price аудит -</code>. Тоді бот скаже, що ви назвете її самі.")
	return telegram.Outgoing{Text: strings.Join(lines, "\n")}, nil
}

// setPrice змінює ціну з повідомлення «аудит від 12 000 грн, 7 робочих днів».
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

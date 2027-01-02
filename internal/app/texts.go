package app

import (
	"html"
	"strings"
	"time"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/auditor"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/plan"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/pulse"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/store"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/telegram"
)

func profile() telegram.Profile {
	return telegram.Profile{
		Commands: []telegram.Command{
			{Command: "sites", Description: "Мої сайти"},
			{Command: "settings", Description: "Налаштування"},
			{Command: "help", Description: "Що вміє бот"},
		},
		About: "Надішліть адресу сайту: покажу, що заважає йому в Google, і стежитиму за ним цілодобово. Розробник: @zatochniy",
		Description: "Надішліть адресу сайту. За кілька хвилин покажу оцінку зі 100, карту сторінок і правки по черзі: що зробити першим і скільки це дасть.\n\n" +
			"Потім можу стежити за сайтом цілодобово й написати, якщо він перестане відкриватися або закриється від Google.\n\n" +
			"Безкоштовно. Доступ до сайту не потрібен.",
	}
}

func bold(text string) string { return "<b>" + html.EscapeString(text) + "</b>" }

func host(name string) string { return pulse.ReadableHost(name) }

const (
	textStart = "Надішліть адресу сайту, наприклад <code>example.com</code>.\n\n" +
		"За кілька хвилин покажу оцінку, карту сторінок і правки по черзі. Потім можу стежити за сайтом і написати, якщо він зламається."
	textHelp = "<b>Перевірка.</b> Надішліть адресу сайту. Обійду його сторінки, як Google, і покажу оцінку, карту та правки: від найважливішої до дрібниць. " +
		"До кожної є доказ, пояснення і готове завдання для виконавця.\n\n" +
		"<b>Сторож.</b> Кожні 10 хвилин дивлюся, чи сайт відкривається, чи немає на головній noindex, чи не закрив його robots.txt і чи дійсний сертифікат. " +
		"Щопонеділка перевіряю весь сайт. Пишу, лише коли щось змінилося.\n\n" +
		"/sites показує ваші сайти, /settings вимикає звук уночі й видаляє ваші дані. У групі надішліть <code>/check example.com</code>."
	textNoAddress   = "Не бачу тут адреси сайту. Надішліть її так: <code>example.com</code>"
	textUsage       = "Надішліть адресу разом із командою: <code>/check example.com</code>"
	textClosed      = "Бот поки що працює лише для запрошених. Перевірити сайт можна програмою для Windows: вона безкоштовна й робить те саме."
	textClosedAsk   = "Бот поки що працює лише для запрошених. Напишіть розробнику, щоб отримати доступ або замовити аудит сайту.\n\nПеревірити сайт самому можна програмою для Windows: вона безкоштовна й робить те саме."
	textNoSites     = "Тут будуть сайти, за якими я стежу. Надішліть адресу, а після перевірки натисніть «Стежити за сайтом»."
	textQueueFull   = "Зараз у черзі забагато сайтів. Спробуйте за годину."
	textOld         = "Цей результат уже видалено. Надішліть адресу сайту ще раз."
	textFileGone    = "Файл цієї перевірки вже видалено. Перевірте сайт ще раз, і він з'явиться."
	textFileFailed  = "Не вдалося підготувати файл. Спробуйте за хвилину."
	textError       = "Щось пішло не так. Спробуйте ще раз за хвилину."
	textForget      = "Видалити з бота ваші сайти, результати й налаштування? Стежити за сайтами я теж перестану. Повернути це не можна."
	textForgotten   = "Готово, ваших даних тут більше немає. Щоб почати знову, надішліть адресу сайту."
	textOwner       = "Ви власник бота. Він закритий для інших, доки ви не відкриєте його у /stats.\n\n"
	textOwnerTaken  = "У бота вже є власник."
	textInvited     = "Вам відкрито доступ.\n\n"
	textEngineLost  = "SEO Auditor на сервері не відповідає вже 5 хвилин, тому перевірки чекають у черзі. Сторож працює. Подивіться журнал на сервері: <code>./bot.sh logs</code>"
	textEngineFound = "SEO Auditor знову працює, перевірки продовжуються."
)

// limitText пояснює, чому перевірку не зроблено, і коли можна буде.
func limitText(checks int) string {
	return "На добу можна зробити " + plan.Count(checks, "перевірку", "перевірки", "перевірок") + ", і їх уже використано. Завтра можна буде ще.\n\nНе хочете чекати? Розробник може зробити повний аудит, а програма для Windows перевіряє без обмежень."
}

func sitesLimitText(sites int) string {
	return "Можна стежити за " + plan.Count(sites, "сайтом", "сайтами", "сайтами") + ". Щоб додати цей, приберіть інший у /sites."
}

// unavailable пояснює, чому сайт не вдалося відкрити. Перше речення потрапляє і в сповіщення.
func unavailable(name, reason string, code int) string {
	site := bold(host(name))
	switch reason {
	case pulse.ReasonNoDomain:
		return "Сайту " + site + " не знайдено. Перевірте, чи правильно написано адресу."
	case pulse.ReasonTimeout:
		return site + " не відповідає: я чекав 25 секунд. Спробуйте пізніше."
	case pulse.ReasonCertificate:
		return "У " + site + " недійсний сертифікат. Браузер теж покаже відвідувачам попередження, тому почніть із цього. Коли сертифікат запрацює, надішліть адресу ще раз."
	case pulse.ReasonLoop:
		return site + " перенаправляє по колу, тому жодна сторінка не відкривається. Почніть із редиректів у налаштуваннях сервера."
	case pulse.ReasonPrivate:
		return "Цю адресу перевірити не можна: вона веде у внутрішню мережу."
	case pulse.ReasonHTTP:
		return "Головна сторінка " + site + " відповідає помилкою " + digits(code) + ". Поверніть її, а потім надішліть адресу ще раз."
	}
	return site + " не відкривається: сервер не приймає з'єднання. Спробуйте пізніше."
}

// Причини, з яких повна перевірка не дала результату.
const (
	reasonOffline   = "offline"
	reasonThrottled = "throttled"
	reasonExternal  = "external"
	reasonClosed    = "closed"
	reasonRejected  = "rejected"
	reasonEmpty     = "empty"
)

// reasonText — та сама причина кількома словами, для власника.
func reasonText(reason string) string {
	switch reason {
	case reasonOffline:
		return "сайт не відповідав"
	case reasonThrottled:
		return "захист від ботів"
	case reasonExternal:
		return "веде на інший сайт"
	case reasonClosed:
		return "закритий у robots.txt"
	case reasonRejected:
		return "адресу не прийнято"
	}
	return "жодна сторінка не відкрилася"
}

func failureText(audit *store.Audit) string {
	site := bold(host(audit.Site.Host))
	switch audit.Reason {
	case reasonOffline:
		return site + " не відповідає на запити перевірки. Спробуйте пізніше."
	case reasonThrottled:
		return site + " не пустив перевірку: його захист від ботів не довіряє серверу, з якого я перевіряю. Програма для Windows перевіряє з вашого інтернету, її він може пустити.\n\nЯкщо це ваш сайт, адресу мого сервера можна додати до винятків захисту, наприклад у Cloudflare."
	case reasonClosed:
		return "robots.txt на " + site + " забороняє обхід, тому перевіряти нема чого. Якщо сайт має бути в Google, почніть із цього файлу."
	}
	return "Не вдалося перевірити " + site + ". Спробуйте ще раз пізніше."
}

// progressText — повідомлення, яке змінюється, доки триває перевірка. left — скільки часу
// лишилося до межі, після якої бот показує оцінку за вже перевіреними сторінками.
func progressText(name string, progress auditor.Progress, limit int, left time.Duration) string {
	site := "Перевіряю " + bold(host(name)) + "\n\n"
	done := progress.Pages()
	switch {
	case progress.Offline != "":
		return site + "Сайт перестав відповідати. Чекаю, доки він повернеться."
	case progress.Resources != nil && progress.Resources.Total > 0:
		return site + "Сторінки готові. Перевіряю картинки й посилання: " + plan.Number(progress.Resources.Checked) + " із " + plan.Number(progress.Resources.Total)
	case done == 0 && progress.Throttled != "":
		return site + "Сайт просить зачекати між запитами. Роблю паузи й пробую знову. Якщо він не пустить і за 10 хвилин, скажу про це."
	case done == 0:
		return site + "Читаю головну сторінку і sitemap"
	}
	text := site + pagesText(progress, limit)
	remaining := time.Duration(progress.RemainingSeconds) * time.Second
	if remaining > left && left > 0 {
		return text + "\n\nСайт віддає сторінки повільно. За " + lasted(left) + " покажу оцінку за тими, які встигну відкрити."
	}
	if remaining >= 45*time.Second {
		text += "\nЛишилося близько " + lastedGenitive(remaining)
	}
	if progress.Throttled != "" {
		text += "\n\nСайт просить не поспішати, тому йду повільніше."
	}
	return text
}

func pagesText(progress auditor.Progress, limit int) string {
	done := progress.Pages()
	return "Сторінок: " + plan.Number(done) + " із " + plan.Number(max(done, min(done+progress.Remaining, limit)))
}

// pausedText — довга перевірка поступилася місцем.
func pausedText(name string, progress auditor.Progress, limit int) string {
	text := "Перевіряю " + bold(host(name)) + "\n\n"
	if progress.Pages() > 0 {
		text += pagesText(progress, limit) + "\n\n"
	}
	return text + "Перевірка довга, тому пропускаю вперед тих, хто чекає. Коли знову дійде черга, продовжу з цього самого місця."
}

func lastedGenitive(d time.Duration) string {
	return plan.Count(max(1, int(d.Round(time.Minute)/time.Minute)), "хвилини", "хвилин", "хвилин")
}

// queueText каже, скільки чекати: turn — найдовша черга одного сайту.
func queueText(name string, ahead int, turn time.Duration) string {
	text := bold(host(name)) + " у черзі. "
	if ahead == 0 {
		return text + "Зараз почну."
	}
	wait := time.Duration(ahead) * (turn + time.Minute)
	return text + "Перед ним ще " + plan.Count(ahead, "сайт", "сайти", "сайтів") + ", зазвичай це до " + lastedGenitive(wait) + "."
}

// resultText — підпис під оцінкою: висновок, перші правки й застереження.
func (a *App) resultText(v *view) string {
	name, result, previous := host(v.audit.Site.Host), v.result, v.previous
	var text strings.Builder
	if result.Score == nil {
		text.WriteString(bold(name+": оцінити нічого") + "\nЖодна сторінка не відкрита для Google.")
	} else {
		now := plan.Whole(*result.Score)
		text.WriteString(bold(name + ": " + digits(now) + " зі 100"))
		if previous != nil && previous.Score != nil {
			if was := plan.Whole(*previous.Score); was != now {
				text.WriteString("\nМинулого разу було " + digits(was) + ".")
			}
		}
		text.WriteString("\n" + promise(result, now))
	}
	if top := topFixes(result); top != "" {
		text.WriteString("\n\n" + top)
	}
	if note := caveat(result, v.owner); note != "" {
		text.WriteString("\n\n" + note)
	}
	return text.String()
}

// topFixes — перші правки зі списку й скільки балів додасть кожна.
func topFixes(result *plan.Result) string {
	top := result.Fixes[:min(result.Starters, 3)]
	var lines []string
	for i, fix := range top {
		line := digits(i+1) + ". " + html.EscapeString(fix.Act)
		if gain := plan.Gain(fix.Points); gain != "" {
			line += ", " + html.EscapeString(gain)
		}
		lines = append(lines, line)
	}
	if rest := result.Starters - len(top); rest > 0 {
		lines = append(lines, "І ще "+plan.Fixes(rest))
	}
	return strings.Join(lines, "\n")
}

func promise(result *plan.Result, now int) string {
	switch after := plan.Whole(*result.After); {
	case len(result.Fixes) == 0:
		return "Проблем не знайдено."
	case result.Starters == 0:
		return "Лишилися самі дрібниці."
	case result.Healthy():
		return "Сайт у порядку. Лишилися покращення:"
	case after > now:
		return plan.Count(result.Starters, "правка підніме", "правки піднімуть", "правок піднімуть") + " оцінку до " + digits(after) + "."
	default:
		return plan.Count(result.Starters, "правка додасть", "правки додадуть", "правок додадуть") + " менше бала."
	}
}

// caveat каже, яку частину сайту перевірено, якщо не весь, і хто перевірить решту.
func caveat(result *plan.Result, owner bool) string {
	note := coverage(result)
	switch {
	case !result.Cut && !result.Limited():
	case owner:
		note += " Увесь сайт перевіряє програма для Windows."
	default:
		note += " Решту перевірить розробник у повному аудиті або ви самі у програмі для Windows."
	}
	return note
}

func coverage(result *plan.Result) string {
	switch {
	case result.Cut:
		return "Сайт віддає сторінки повільно, тому за відведений час відкрито " + plan.Count(result.Pages, "сторінку", "сторінки", "сторінок") + "."
	case result.Limited():
		return "Перевірено перші " + plan.Count(result.PageLimit, "сторінку", "сторінки", "сторінок") + "."
	case result.Partial:
		return "Перевірено не весь сайт: частину сторінок прочитати не вдалося."
	case result.NotOpened > 0:
		return "Не вдалося перевірити " + plan.Count(result.NotOpened, "сторінку", "сторінки", "сторінок") + "."
	}
	return ""
}

// summary — висновок для звіту: без попередніх рядків чату він має бути зрозумілим сам.
func summary(result *plan.Result) string {
	if result.Score == nil {
		return "Оцінити нічого: жодна сторінка не відкрита для Google."
	}
	if result.Healthy() && result.Starters > 0 {
		return "Сайт у порядку. Лишилися покращення."
	}
	return promise(result, plan.Whole(*result.Score))
}

// fixText — підпис під карткою правки: чому це важливо й що зробити.
func fixText(fix *plan.Fix) string {
	const label = "Що зробити. "
	room := telegram.CaptionLimit - len([]rune(fix.Act+fix.Why+label)) - 4 // чотири переноси рядка
	return bold(fix.Act) + "\n\n" + html.EscapeString(fix.Why) + "\n\n<b>" + strings.TrimSpace(label) + "</b> " + html.EscapeString(clip(fix.Fix, room))
}

// clip скорочує текст до limit знаків по межі слова. Telegram рахує знаки без розмітки,
// тому скорочуємо ще до неї.
func clip(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	short := string(runes[:max(0, limit-1)])
	if at := strings.LastIndex(short, " "); at > 0 {
		short = short[:at]
	}
	return short + "…"
}

const textSupport = "\n\nХочете, щоб хтось і лагодив знайдене? Розробник бере сайти на щомісячну підтримку."

func watchText(name string) string {
	return "Стежу за " + bold(host(name)) + ".\n\n" +
		"Кожні 10 хвилин дивлюся, чи він відкривається, чи не з'явився noindex, чи не закрив його robots.txt і чи дійсний сертифікат. Щопонеділка перевіряю весь сайт.\n\n" +
		"Напишу, лише якщо щось зміниться."
}

// incidentTitle і incidentText — картка сторожа. Підпис під нею повторює головне для сповіщення.
func incidentTitle(incident store.Incident) string {
	if incident.Closed != nil {
		switch incident.Kind {
		case store.KindNoIndex, store.KindRobots:
			return "Знову відкритий для Google"
		case store.KindCertificate:
			return "Сертифікат оновлено"
		case store.KindMoved:
			return "Редирект прибрали"
		}
		return "Знову працює"
	}
	switch incident.Kind {
	case store.KindNoIndex, store.KindRobots:
		return "Сайт закрили від Google"
	case store.KindCertificate:
		return "Сертифікат закінчується"
	case store.KindMoved:
		return "Веде на інший сайт"
	}
	return "Не відкривається"
}

func incidentText(incident store.Incident, now time.Time) string {
	if incident.Closed != nil {
		duration := lasted(incident.Closed.Sub(incident.Opened))
		switch incident.Kind {
		case store.KindNoIndex:
			return "noindex на головній прибрали. Він простояв " + duration + "."
		case store.KindRobots:
			return "robots.txt більше не забороняє обхід. Заборона діяла " + duration + "."
		case store.KindCertificate:
			return "Новий сертифікат діє, попереджень у браузері не буде."
		case store.KindMoved:
			return "Сайт знову відкривається за своєю адресою. Редирект діяв " + duration + "."
		}
		return "Не відкривався " + duration + "."
	}
	switch incident.Kind {
	case store.KindNoIndex:
		return "На головній з'явився noindex. Якщо це помилка, приберіть його, поки сторінка не випала з пошуку."
	case store.KindRobots:
		return "robots.txt тепер забороняє Google головну сторінку. Якщо це помилка, приберіть заборону."
	case store.KindCertificate:
		return "Сертифікат діє до " + incident.Reason + ". Після цього браузери показуватимуть попередження замість сайту."
	}
	if incident.Kind == store.KindMoved {
		return "Головна тепер переадресовує на " + host(incident.Reason) + ". Якщо ви цього не робили, перевірте, чи оплачено домен і чи сайт не зламали."
	}
	since := "із " + moment(incident.Opened, now)
	switch incident.Reason {
	case pulse.ReasonHTTP:
		return "Сервер відповідає " + digits(incident.Code) + " " + since + ". Перевірив двічі."
	case pulse.ReasonTimeout:
		return "Сервер не відповідає " + since + ": я чекав 25 секунд. Перевірив двічі."
	case pulse.ReasonNoDomain:
		return "Домен не знаходиться " + since + ". Перевірте, чи його продовжено і чи не змінилися налаштування DNS."
	case pulse.ReasonCertificate:
		return "Сертифікат недійсний " + since + ": браузери показують попередження замість сайту."
	case pulse.ReasonLoop:
		return "Сайт перенаправляє по колу " + since + ". Перевірте редиректи."
	}
	return "Сервер не приймає з'єднання " + since + ". Перевірив двічі."
}

// siteNames перелічує сайти через кому; довгий перелік скорочує.
func siteNames(hosts []string) string {
	const limit = 10
	names := make([]string, 0, limit)
	for _, name := range hosts[:min(len(hosts), limit)] {
		names = append(names, html.EscapeString(host(name)))
	}
	text := strings.Join(names, ", ")
	if rest := len(hosts) - len(names); rest > 0 {
		text += " і ще " + plan.Number(rest)
	}
	return text
}

func statsText(stats store.Stats, open bool) string {
	access := "Бот відкритий лише для вас і запрошених."
	if open {
		access = "Бот відкритий для всіх."
	}
	lines := []string{bold("Статистика"), access, "",
		"Людей: " + plan.Number(stats.People) + ", нових за тиждень " + plan.Number(stats.NewPeople),
		"Стежать за сайтами: " + plan.Number(stats.Active) + ", сайтів " + plan.Number(stats.Watched),
		"Перевірок за добу: " + plan.Number(stats.Today) + ", за тиждень " + plan.Number(stats.Week) + ", невдалих " + plan.Number(stats.Failed),
		"У черзі: " + plan.Number(stats.Queue),
		"Заявок за тиждень: " + plan.Number(stats.NewLeads) + ", усього " + plan.Number(stats.Leads)}
	if stats.Leads > 0 {
		var parts []string
		for _, offered := range services {
			for _, asked := range stats.Services {
				if asked.Key == offered.key {
					parts = append(parts, offered.word+" "+plan.Number(asked.Leads))
				}
			}
		}
		lines[len(lines)-1] += ": " + strings.Join(parts, ", ")
	}
	if stats.Seconds > 0 {
		lines = append(lines, "Звичайна перевірка триває "+lasted(time.Duration(stats.Seconds)*time.Second))
	}
	if stats.Waiting > 5 {
		lines = append(lines, "Повідомлень чекають відправлення: "+plan.Number(stats.Waiting))
	}
	if len(stats.Down) > 0 {
		lines = append(lines, "", "Зараз не відкриваються: "+siteNames(stats.Down))
	}
	if len(stats.Failures) > 0 {
		lines = append(lines, "", "Чому не вдалися перевірки за тиждень:")
		for _, failure := range stats.Failures {
			lines = append(lines, reasonText(failure.Reason)+": "+plan.Number(failure.Count)+" ("+siteNames(failure.Sites)+")")
		}
	}
	if len(stats.Sources) > 0 {
		lines = append(lines, "", "Звідки приходять (відкрили / стежать / заявки):")
		for _, source := range stats.Sources {
			lines = append(lines, html.EscapeString(source.Name)+": "+plan.Number(source.People)+" / "+plan.Number(source.Active)+" / "+plan.Number(source.Leads))
		}
	}
	return strings.Join(lines, "\n")
}

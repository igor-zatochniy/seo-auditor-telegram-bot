package app

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/cards"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/config"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/plan"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/pulse"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/store"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/telegram"
)

const (
	// Повторна перевірка в межах години показала б те саме й лише навантажила б чужий сайт.
	freshResult = time.Hour
	maxQueue    = 60
	lanes       = 8
	updateTime  = 90 * time.Second

	// Планова перевірка поступається тим, хто чекає на відповідь. На повній швидкості
	// перевіряються лише сайти, які надіслав власник бота.
	priorityPlanned = 0
	priorityGuest   = 1
	priorityOwner   = 2

	stateOwner  = "owner"
	stateOpen   = "open"
	stateInvite = "invite"
	stateAvatar = "avatar"
)

// receive читає повідомлення Telegram. Один чат завжди потрапляє в ту саму чергу, тому
// його повідомлення обробляються по порядку, а повільний чат не затримує інші.
func (a *App) receive(ctx context.Context) {
	var group sync.WaitGroup
	queues := make([]chan telegram.Update, lanes)
	for i := range queues {
		queues[i] = make(chan telegram.Update, 32)
		group.Go(func() {
			for update := range queues[i] {
				a.handle(ctx, update)
			}
		})
	}
	defer func() {
		for _, lane := range queues {
			close(lane)
		}
		group.Wait()
	}()
	var offset int64
	for wait := time.Second; ctx.Err() == nil; {
		updates, err := a.bot.Updates(ctx, offset, a.pace.Poll)
		if err != nil {
			failed(ctx, "telegram updates were not received", err)
			if !sleep(ctx, max(wait, telegram.RetryAfter(err))) {
				return
			}
			wait = min(2*wait, 30*time.Second)
			continue
		}
		wait = time.Second
		a.mu.Lock()
		a.polledAt = a.now()
		a.mu.Unlock()
		for _, update := range updates {
			offset = max(offset, update.ID+1)
			if chat := update.ChatID(); chat != 0 {
				select {
				case queues[uint64(chat)%lanes] <- update:
				case <-ctx.Done():
					return
				}
			}
		}
	}
}

func (a *App) handle(ctx context.Context, update telegram.Update) {
	// Розпочату відповідь доводимо до кінця навіть під час зупинки бота.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), updateTime)
	defer cancel()
	defer func() {
		if cause := recover(); cause != nil {
			slog.Error("update handler panicked", "cause", cause)
		}
	}()
	chat := update.ChatID()
	var err error
	switch {
	case update.Membership != nil:
		if status := update.Membership.Member.Status; status == "kicked" || status == "left" {
			err = a.store.Leave(ctx, chat)
		}
	case update.Callback != nil:
		err = a.press(ctx, update.Callback)
	case update.Message.MigrateToChatID != 0:
		err = a.store.Move(ctx, chat, update.Message.MigrateToChatID)
	case update.Message.Text != "":
		err = a.read(ctx, update.Message)
	}
	if err == nil {
		return
	}
	if telegram.Gone(err) {
		err = a.store.Leave(ctx, chat)
	} else if update.Membership == nil {
		a.say(ctx, chat, textError)
	}
	failed(ctx, "update was not handled", err)
}

// send надсилає повідомлення. Якщо в групі заборонено фото, лишається текст.
func (a *App) send(ctx context.Context, chat int64, message telegram.Outgoing) (int64, error) {
	sent, err := a.bot.Send(ctx, chat, message)
	if wait := telegram.RetryAfter(err); wait > 0 && wait <= 20*time.Second && sleep(ctx, wait) {
		sent, err = a.bot.Send(ctx, chat, message)
	}
	if err != nil && message.Photo != nil && telegram.Rejected(err) && !telegram.Gone(err) {
		slog.Warn("photo was rejected, sending text", "error", err)
		message.Photo = nil
		return a.bot.Send(ctx, chat, message)
	}
	return sent, err
}

func (a *App) say(ctx context.Context, chat int64, text string, rows ...[]telegram.Button) {
	_, err := a.send(ctx, chat, telegram.Outgoing{Text: text, Keyboard: rows})
	if err != nil && !telegram.Gone(err) {
		failed(ctx, "message was not sent", err)
	}
}

// person — хто пише й що йому можна.
type person struct {
	chat    store.Chat
	private bool
	owner   bool
	limits  config.Limits
}

// admit вирішує, чи пускати чат. У групі достатньо, щоб доступ мала людина, яка пише.
func (a *App) admit(ctx context.Context, chat telegram.Chat, user int64, source string) (person, bool, error) {
	visitor := person{private: chat.Private(), limits: a.cfg.Guest}
	var err error
	if visitor.chat, err = a.store.Visit(ctx, chat.ID, source); err != nil {
		return visitor, false, err
	}
	owner, err := a.store.State(ctx, stateOwner)
	if err != nil {
		return visitor, false, err
	}
	if owner != "" && (owner == id(chat.ID) || owner == id(user)) {
		visitor.owner, visitor.limits = true, a.cfg.Owner
	}
	open, err := a.store.State(ctx, stateOpen)
	if err != nil {
		return visitor, false, err
	}
	allowed := visitor.owner || visitor.chat.Allowed || open == "yes"
	if !allowed && !visitor.private && user != 0 {
		if allowed, err = a.store.Allowed(ctx, user); err != nil {
			return visitor, false, err
		}
	}
	if allowed && !visitor.private && !visitor.chat.Allowed {
		err = a.store.Allow(ctx, chat.ID)
	}
	return visitor, allowed, err
}

// command розбирає «/check@bot example.com». Команду для іншого бота пропускає.
func (a *App) command(text string) (name, rest string, mine bool) {
	if !strings.HasPrefix(text, "/") {
		return "", text, true
	}
	first, rest, _ := strings.Cut(strings.ReplaceAll(text, "\n", " "), " ")
	name, bot, addressed := strings.Cut(strings.TrimPrefix(first, "/"), "@")
	return strings.ToLower(name), strings.TrimSpace(rest), !addressed || strings.EqualFold(bot, a.name)
}

func (a *App) read(ctx context.Context, message *telegram.Message) error {
	name, rest, mine := a.command(strings.TrimSpace(message.Text))
	if !mine || name == "" && !message.Chat.Private() {
		return nil
	}
	chat, source := message.Chat.ID, ""
	if name == "start" && !access(rest) {
		source = label(rest)
	}
	var user int64
	if message.From != nil {
		user = message.From.ID
	}
	visitor, allowed, err := a.admit(ctx, message.Chat, user, source)
	if err != nil {
		return err
	}
	greeting := ""
	if name == "start" && visitor.private {
		if code, found := strings.CutPrefix(rest, "owner-"); found {
			if greeting, err = a.claim(ctx, chat, code); err != nil {
				return err
			}
			allowed = allowed || greeting == textOwner
			if greeting == textOwnerTaken && !visitor.owner {
				a.say(ctx, chat, textOwnerTaken)
				return nil
			}
			if visitor.owner {
				greeting = ""
			}
		} else if code, found := strings.CutPrefix(rest, "in-"); found && !allowed {
			if allowed, err = a.accept(ctx, chat, code); err != nil {
				return err
			}
			if allowed {
				greeting = textInvited
			}
		}
	}
	if !allowed {
		if a.cfg.ContactURL == "" {
			a.say(ctx, chat, textClosed, []telegram.Button{a.programButton()})
			return nil
		}
		a.say(ctx, chat, textClosedAsk, []telegram.Button{link("Написати розробнику", a.cfg.ContactURL).Primary()}, []telegram.Button{a.programButton()})
		return nil
	}
	switch name {
	case "":
		return a.ask(ctx, visitor, message.Text)
	case "check":
		if rest == "" {
			a.say(ctx, chat, textUsage)
			return nil
		}
		return a.ask(ctx, visitor, rest)
	case "start":
		screen, err := a.startScreen(greeting)
		if err != nil {
			return err
		}
		_, err = a.send(ctx, chat, screen)
		return err
	case "sites":
		screen, err := a.sitesScreen(ctx, chat)
		if err != nil {
			return err
		}
		_, err = a.send(ctx, chat, screen)
		return err
	case "settings":
		_, err := a.send(ctx, chat, settingsScreen(visitor.chat))
		return err
	case "stats":
		if !visitor.owner {
			break
		}
		screen, err := a.statsScreen(ctx)
		if err != nil {
			return err
		}
		_, err = a.send(ctx, chat, screen)
		return err
	case "price":
		if !visitor.owner {
			break
		}
		screen, err := a.setPrice(ctx, rest)
		if err != nil {
			return err
		}
		_, err = a.send(ctx, chat, screen)
		return err
	case "link":
		if !visitor.owner {
			break
		}
		a.say(ctx, chat, a.linksText(rest))
		return nil
	}
	return a.help(ctx, visitor)
}

// help — що вміє бот, а для людей ще й послуги розробника.
func (a *App) help(ctx context.Context, visitor person) error {
	text, row := textHelp, []telegram.Button{a.programButton()}
	if !visitor.owner {
		offered, err := a.servicesText(ctx)
		if err != nil {
			return err
		}
		text += "\n\n" + offered
	}
	if a.cfg.ContactURL != "" {
		row = []telegram.Button{link("Розробник", a.cfg.ContactURL), a.programButton()}
	}
	a.say(ctx, visitor.chat.ID, text, row)
	return nil
}

var labelPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)

// label лишає мітку посилання t.me/bot?start=site, якщо в ній немає нічого зайвого.
func label(raw string) string {
	if !labelPattern.MatchString(raw) {
		return ""
	}
	return raw
}

// access — посилання, яке відкриває доступ до бота, а не мітка.
func access(text string) bool {
	return strings.HasPrefix(text, "owner-") || strings.HasPrefix(text, "in-")
}

// claim робить власником того, хто першим відкрив посилання з кодом, надрукованим на сервері.
func (a *App) claim(ctx context.Context, chat int64, code string) (string, error) {
	if subtle.ConstantTimeCompare([]byte(code), []byte(a.cfg.OwnerCode)) != 1 {
		return textOwnerTaken, nil
	}
	first, err := a.store.SetStateOnce(ctx, stateOwner, id(chat))
	if err != nil {
		return "", err
	}
	if !first {
		return textOwnerTaken, nil
	}
	return textOwner, a.store.Allow(ctx, chat)
}

func (a *App) accept(ctx context.Context, chat int64, code string) (bool, error) {
	expected, err := a.store.State(ctx, stateInvite)
	if err != nil || expected == "" || subtle.ConstantTimeCompare([]byte(code), []byte(expected)) != 1 {
		return false, err
	}
	return true, a.store.Allow(ctx, chat)
}

func (a *App) statsScreen(ctx context.Context) (telegram.Outgoing, error) {
	stats, err := a.store.Stats(ctx)
	if err != nil {
		return telegram.Outgoing{}, err
	}
	open, err := a.store.State(ctx, stateOpen)
	if err != nil {
		return telegram.Outgoing{}, err
	}
	access := action("Відкрити бот для всіх", "open", "yes")
	if open == "yes" {
		access = action("Закрити бот", "open", "no")
	}
	cost, err := a.price(ctx, fullAudit)
	if err != nil {
		return telegram.Outgoing{}, err
	}
	text := statsText(stats, open == "yes")
	if cost.sum == "" {
		text += "\n\nЦіну повного аудиту не вказано, тому люди її не бачать. Вказати: /price"
	}
	return telegram.Outgoing{Text: text, Keyboard: telegram.Keyboard{{access}, {action("Запросити людину", "invite"), action("Оновити", "stats")},
		{action("Ціни", "prices"), action("Посилання з міткою", "links")}}}, nil
}

// ask починає перевірку сайту, названого в тексті.
func (a *App) ask(ctx context.Context, visitor person, text string) error {
	site, found := pulse.ParseSite(text)
	if !found {
		a.say(ctx, visitor.chat.ID, textNoAddress)
		return nil
	}
	return a.check(ctx, visitor, site)
}

// check спершу відкриває головну: про помилку в адресі людина дізнається за секунди, а не
// після черги.
func (a *App) check(ctx context.Context, visitor person, site pulse.Site) error {
	chat := visitor.chat.ID
	_ = a.bot.Typing(ctx, chat, "typing")
	address := site.URL
	look := a.watcher.Check(ctx, address)
	if look.State == pulse.Down && !site.Explicit && look.Reason != pulse.ReasonHTTP && look.Reason != pulse.ReasonNoDomain && look.Reason != pulse.ReasonPrivate {
		// Старий сайт може працювати лише без https.
		plainAddress := "http://" + strings.TrimPrefix(address, "https://")
		if again := a.watcher.Check(ctx, plainAddress); again.State != pulse.Down {
			look, address = again, plainAddress
		}
	}
	if look.State == pulse.Down {
		return a.explain(ctx, visitor, site.Host, address, look)
	}
	if final, err := url.Parse(look.Final); err == nil && final.Host != "" {
		if target := look.Host(); target != site.Host {
			var rows [][]telegram.Button
			if data := "ask:" + target; len(data) <= 64 {
				rows = append(rows, []telegram.Button{action("Перевірити "+host(target), data).Primary()})
			}
			a.say(ctx, chat, bold(host(site.Host))+" переадресовує на "+bold(host(target))+". Перевірити його?", rows...)
			return nil
		}
		address = final.Scheme + "://" + strings.ToLower(final.Host) + "/"
	}
	saved, err := a.store.Site(ctx, site.Host, address)
	if err != nil {
		return err
	}
	recent, err := a.store.RecentAudit(ctx, saved.ID, visitor.limits.Pages, freshResult)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if err == nil {
		return a.deliver(ctx, chat, recent)
	}
	if visitor.limits.Checks > 0 {
		asked, err := a.store.CountAsked(ctx, chat)
		if err != nil {
			return err
		}
		if asked >= visitor.limits.Checks {
			next, err := a.beyond(ctx, saved.Host, visitor.owner)
			if err != nil {
				return err
			}
			a.say(ctx, chat, limitText(visitor.limits.Checks), next...)
			return nil
		}
	}
	size, err := a.store.QueueSize(ctx)
	if err != nil {
		return err
	}
	if size >= maxQueue && !visitor.owner {
		a.say(ctx, chat, textQueueFull)
		return nil
	}
	priority := priorityGuest
	if visitor.owner {
		priority = priorityOwner
	}
	audit, err := a.store.Request(ctx, chat, saved, visitor.limits.Pages, priority)
	if err != nil {
		return err
	}
	ahead, err := a.store.Ahead(ctx, audit)
	if err != nil {
		return err
	}
	message, err := a.send(ctx, chat, telegram.Outgoing{Text: queueText(site.Host, ahead, a.pace.Turn), Keyboard: stopKeyboard(audit), Silent: true})
	if err == nil {
		var previous int64
		if previous, err = a.store.SetWaiterMessage(ctx, audit, chat, message); previous != 0 {
			_ = a.bot.Delete(ctx, chat, previous)
		}
	}
	wake(a.audits)
	return err
}

// explain каже, чому сайт не відкрився. Якщо адреса правильна, а зламався сам сайт, людина може
// одразу попросити про допомогу.
func (a *App) explain(ctx context.Context, visitor person, name, address string, look pulse.Result) error {
	text := unavailable(name, look.Reason, look.Code)
	owner, err := a.owner(ctx)
	if err != nil {
		return err
	}
	if owner == 0 || visitor.owner || look.Reason == pulse.ReasonNoDomain || look.Reason == pulse.ReasonPrivate {
		a.say(ctx, visitor.chat.ID, text)
		return nil
	}
	// Відомий сайт лишаємо як є: його адресу, можливо, вже уточнила вдала перевірка.
	_, err = a.store.SiteByHost(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		_, err = a.store.Site(ctx, name, address)
	}
	if err != nil {
		return err
	}
	help := a.repairButton(name)
	if help.Text == "" {
		a.say(ctx, visitor.chat.ID, text)
		return nil
	}
	a.say(ctx, visitor.chat.ID, text+"\n\nЯкщо це ваш сайт, розробник може знайти причину й полагодити його.", []telegram.Button{help.Primary()})
	return nil
}

func stopKeyboard(audit int64) telegram.Keyboard {
	return telegram.Keyboard{{action("Зупинити", "stop", id(audit))}}
}

// deliver показує результат і запам'ятовує, що чат його бачив.
func (a *App) deliver(ctx context.Context, chat int64, audit *store.Audit) error {
	if err := a.store.Show(ctx, chat, audit); err != nil {
		return err
	}
	shown, err := a.open(ctx, chat, audit.ID)
	if err != nil {
		return err
	}
	screen, err := a.scoreScreen(shown)
	if err != nil {
		return err
	}
	_, err = a.send(ctx, chat, screen)
	return err
}

// press обробляє кнопку під повідомленням.
func (a *App) press(ctx context.Context, callback *telegram.Callback) error {
	if callback.Message == nil {
		return a.bot.Answer(ctx, callback.ID, "")
	}
	name, rest, _ := strings.Cut(callback.Data, ":")
	answer := ""
	visitor, allowed, err := a.admit(ctx, callback.Message.Chat, callback.From.ID, "")
	if err == nil && allowed {
		answer, err = a.act(ctx, visitor, callback, name, strings.Split(rest, ":"))
	}
	if errors.Is(err, errOld) {
		answer, err = textOld, nil
	}
	if err != nil && !telegram.Gone(err) {
		answer = textError
	}
	// Кнопка не крутиться далі, навіть якщо Telegram уже забув про натискання.
	if e := a.bot.Answer(ctx, callback.ID, answer); e != nil && !telegram.Rejected(e) {
		failed(ctx, "button press was not answered", e)
	}
	if telegram.Gone(err) {
		return err
	}
	failed(ctx, "button press failed", err, "button", name)
	return nil
}

// show міняє екран у тому самому повідомленні або надсилає новий, якщо змінити не можна.
func (a *App) show(ctx context.Context, message *telegram.Message, next telegram.Outgoing) error {
	if (next.Photo != nil) == (len(message.Photo) > 0) {
		err := a.bot.Edit(ctx, message.Chat.ID, message.ID, next)
		if err == nil || telegram.Unchanged(err) {
			return nil
		}
		if !telegram.Rejected(err) || telegram.Gone(err) {
			return err
		}
	}
	_, err := a.send(ctx, message.Chat.ID, next)
	return err
}

// act виконує дію кнопки; текст, який вона повертає, з'являється вгорі чату.
func (a *App) act(ctx context.Context, visitor person, callback *telegram.Callback, name string, args []string) (string, error) {
	chat, message := visitor.chat.ID, callback.Message
	// word — необов'язкова частина кнопки; старі кнопки її не мають.
	word := func(at int) string {
		if at >= len(args) {
			return ""
		}
		return args[at]
	}
	number := func(at int) int64 {
		if at >= len(args) {
			return -1
		}
		value, err := strconv.ParseInt(args[at], 10, 64)
		if err != nil {
			return -1
		}
		return value
	}
	switch name {
	case "score", "fix", "task":
		shown, err := a.open(ctx, chat, number(0))
		if err != nil {
			return "", err
		}
		if name == "score" {
			screen, err := a.scoreScreen(shown)
			if err != nil {
				return "", err
			}
			return "", a.show(ctx, message, screen)
		}
		at := int(number(1))
		if name == "fix" {
			screen, err := a.fixScreen(shown, at)
			if err != nil {
				return "", err
			}
			return "", a.show(ctx, message, screen)
		}
		if at < 0 || at >= len(shown.result.Fixes) {
			return "", errOld
		}
		_, err = a.send(ctx, chat, telegram.Outgoing{Text: taskText(&shown.result.Fixes[at], host(shown.audit.Site.Host))})
		return "Перешліть це повідомлення виконавцю", err
	case "file":
		return "", a.report(ctx, chat, number(0))
	case "addresses":
		return a.addresses(ctx, chat, number(0))
	case "help", "lead":
		shown, err := a.open(ctx, chat, number(0))
		if err != nil {
			return "", err
		}
		wanted := request{service: serviceOf(word(1)), site: shown.audit.Site, audit: shown.audit.ID}
		return "", a.hire(ctx, wanted, callback, name == "lead", action("Надіслати заявку", "lead", id(shown.audit.ID), wanted.service.key))
	case "order", "send":
		asked := fullAudit
		if key := word(1); key != "" {
			asked = serviceOf(key)
		}
		wanted, err := a.order(ctx, chat, args[0], asked)
		if err != nil {
			return "", err
		}
		return "", a.hire(ctx, wanted, callback, name == "send", action("Надіслати заявку", append([]string{"send"}, args...)...))
	case "close":
		return "", a.bot.Delete(ctx, chat, message.ID)
	case "site":
		seen, err := a.store.Seen(ctx, chat, number(0))
		if err != nil {
			return "", err
		}
		if seen.Audit == 0 {
			return "Сайт ще чекає першої перевірки", nil
		}
		shown, err := a.open(ctx, chat, seen.Audit)
		if err != nil {
			return "", err
		}
		screen, err := a.scoreScreen(shown)
		if err != nil {
			return "", err
		}
		return "", a.show(ctx, message, screen)
	case "sites":
		screen, err := a.sitesScreen(ctx, chat)
		if err != nil {
			return "", err
		}
		return "", a.show(ctx, message, screen)
	case "watch":
		return a.startWatching(ctx, visitor, message, number(0))
	case "unwatch":
		site, err := a.store.SiteByID(ctx, number(0))
		if errors.Is(err, store.ErrNotFound) {
			return "", errOld
		}
		if err != nil {
			return "", err
		}
		if err := a.store.Unwatch(ctx, chat, site.ID); err != nil {
			return "", err
		}
		return "Більше не стежу за " + host(site.Host), a.refresh(ctx, chat, message, site.ID)
	case "again":
		site, err := a.store.SiteByID(ctx, number(0))
		if errors.Is(err, store.ErrNotFound) {
			return "", errOld
		}
		if err != nil {
			return "", err
		}
		return "", a.check(ctx, visitor, pulse.Site{Host: site.Host, URL: site.URL, Explicit: true})
	case "ask":
		return "", a.ask(ctx, visitor, args[0])
	case "stop":
		return "Зупинено", a.stop(ctx, chat, message, number(0))
	case "quiet":
		quiet := args[0] == "on"
		if err := a.store.SetQuietNights(ctx, chat, quiet); err != nil {
			return "", err
		}
		visitor.chat.QuietNights = quiet
		return "", a.show(ctx, message, settingsScreen(visitor.chat))
	case "forget":
		if args[0] != "yes" {
			return "", a.show(ctx, message, telegram.Outgoing{Text: textForget, Keyboard: telegram.Keyboard{{action("Видалити", "forget", "yes")}, {action("Не видаляти", "settings")}}})
		}
		if err := a.store.Forget(ctx, chat); err != nil {
			return "", err
		}
		return "", a.show(ctx, message, telegram.Outgoing{Text: textForgotten})
	case "settings":
		return "", a.show(ctx, message, settingsScreen(visitor.chat))
	}
	if !visitor.owner {
		return "", nil
	}
	switch name {
	case "open":
		if err := a.store.SetState(ctx, stateOpen, args[0]); err != nil {
			return "", err
		}
	case "invite":
		code, err := a.inviteCode(ctx)
		if err != nil {
			return "", err
		}
		a.say(ctx, chat, "Посилання відкриває доступ до бота. Надішліть його тому, кого запрошуєте:\n\nhttps://t.me/"+a.name+"?start=in-"+code)
		return "", nil
	case "prices":
		screen, err := a.pricesScreen(ctx)
		if err != nil {
			return "", err
		}
		_, err = a.send(ctx, chat, screen)
		return "", err
	case "links":
		a.say(ctx, chat, textLinks)
		return "", nil
	case "stats":
	default:
		return "", nil
	}
	screen, err := a.statsScreen(ctx)
	if err != nil {
		return "", err
	}
	return "", a.show(ctx, message, screen)
}

// hire описує послугу окремим повідомленням, а після згоди надсилає заявку й каже про це в ньому ж.
func (a *App) hire(ctx context.Context, wanted request, callback *telegram.Callback, agreed bool, send telegram.Button) error {
	chat := callback.Message.Chat.ID
	if !agreed {
		screen, err := a.offer(ctx, wanted, callback.From, send)
		if err == nil {
			_, err = a.send(ctx, chat, screen)
		}
		return err
	}
	screen, err := a.sendLead(ctx, wanted, chat, callback.From)
	if err != nil {
		return err
	}
	return a.show(ctx, callback.Message, screen)
}

func (a *App) inviteCode(ctx context.Context) (string, error) {
	raw := make([]byte, 12)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	if _, err := a.store.SetStateOnce(ctx, stateInvite, hex.EncodeToString(raw)); err != nil {
		return "", err
	}
	return a.store.State(ctx, stateInvite)
}

func (a *App) startWatching(ctx context.Context, visitor person, message *telegram.Message, siteID int64) (string, error) {
	chat := visitor.chat.ID
	site, err := a.store.SiteByID(ctx, siteID)
	if errors.Is(err, store.ErrNotFound) {
		return "", errOld
	}
	if err != nil {
		return "", err
	}
	seen, err := a.store.Seen(ctx, chat, siteID)
	if err != nil {
		return "", err
	}
	if seen.Watched {
		return "Уже стежу за " + host(site.Host), nil
	}
	if seen.Audit == 0 {
		return "", errOld
	}
	watched, err := a.store.CountWatched(ctx, chat)
	if err != nil {
		return "", err
	}
	if watched >= visitor.limits.Sites {
		a.say(ctx, chat, sitesLimitText(visitor.limits.Sites), []telegram.Button{action("Мої сайти", "sites")})
		return "", nil
	}
	if err := a.store.Watch(ctx, chat, siteID, nextMonday(a.now(), siteID)); err != nil {
		return "", err
	}
	text, rows := watchText(site.Host), [][]telegram.Button{{action("Мої сайти", "sites")}}
	// Старий результат могли вже видалити, але стежити за сайтом це не заважає.
	if shown, err := a.open(ctx, chat, seen.Audit); err == nil {
		offered, wanted, err := a.supportButton(ctx, shown)
		if err != nil {
			return "", err
		}
		if wanted {
			text, rows = text+textSupport, append(rows, []telegram.Button{offered})
		}
	} else if !errors.Is(err, errOld) {
		return "", err
	}
	a.say(ctx, chat, text, rows...)
	return "", a.refresh(ctx, chat, message, siteID)
}

// refresh оновлює кнопки під оцінкою, коли сайт узяли під нагляд або зняли з нього.
func (a *App) refresh(ctx context.Context, chat int64, message *telegram.Message, site int64) error {
	seen, err := a.store.Seen(ctx, chat, site)
	if err != nil || seen.Audit == 0 {
		return err
	}
	shown, err := a.open(ctx, chat, seen.Audit)
	if errors.Is(err, errOld) {
		return nil
	}
	if err != nil {
		return err
	}
	screen, err := a.scoreScreen(shown)
	if err != nil {
		return err
	}
	if err = a.bot.EditKeyboard(ctx, chat, message.ID, screen.Keyboard); err != nil && telegram.Rejected(err) && !telegram.Gone(err) {
		return nil
	}
	return err
}

func (a *App) stop(ctx context.Context, chat int64, message *telegram.Message, auditID int64) error {
	audit, err := a.store.Audit(ctx, auditID)
	if errors.Is(err, store.ErrNotFound) {
		return errOld
	}
	if err != nil {
		return err
	}
	if _, err = a.store.GiveUp(ctx, auditID, chat); err != nil {
		return err
	}
	wake(a.audits)
	return a.show(ctx, message, telegram.Outgoing{Text: "Перевірку " + bold(host(audit.Site.Host)) + " зупинено."})
}

// fileName — назва файлу звіту: сайт і день перевірки.
func fileName(audit *store.Audit, date time.Time, extension string) string {
	return audit.Site.Host + " SEO " + date.In(kyiv).Format("2006-01-02") + extension
}

func (a *App) checked(audit *store.Audit) time.Time {
	if audit.Finished != nil {
		return *audit.Finished
	}
	return a.now()
}

// report надсилає звіт у PDF: його зручно читати з телефона й переслати керівнику.
func (a *App) report(ctx context.Context, chat, auditID int64) error {
	shown, err := a.open(ctx, chat, auditID)
	if err != nil {
		return err
	}
	_ = a.bot.Typing(ctx, chat, "upload_document")
	date := a.checked(shown.audit)
	document := cards.Report{Site: host(shown.audit.Site.Host), Date: day(date) + " " + date.In(kyiv).Format("2006"), Bot: "https://t.me/" + a.name, Contact: a.cfg.ContactURL,
		Summary: summary(shown.result), Note: coverage(shown.result), Result: shown.result}
	content, err := document.PDF()
	if err != nil {
		return err
	}
	var keyboard telegram.Keyboard
	if shown.audit.Run != "" {
		keyboard = telegram.Keyboard{{action("Усі адреси для розробника", "addresses", id(auditID))}}
	}
	offered, wanted, err := a.supportButton(ctx, shown)
	if err != nil {
		return err
	}
	if wanted {
		keyboard = append(keyboard, []telegram.Button{offered})
	}
	return a.bot.SendFile(ctx, chat, fileName(shown.audit, date, ".pdf"), content, "Звіт у PDF: оцінка, карта сайту й план правок. Його можна переслати керівнику чи клієнту.", keyboard)
}

const maxReportFile = 45 << 20 // Telegram приймає від бота файли до 50 МБ

// addresses надсилає повний звіт SEO Auditor: у PDF лише приклади адрес, а розробнику потрібні всі.
func (a *App) addresses(ctx context.Context, chat, auditID int64) (string, error) {
	shown, err := a.open(ctx, chat, auditID)
	if err != nil {
		return "", err
	}
	if shown.audit.Run == "" {
		return textFileGone, nil
	}
	_ = a.bot.Typing(ctx, chat, "upload_document")
	content, err := a.engine.Export(ctx, shown.audit.Run, "issues-html", maxReportFile)
	if errors.Is(err, errEngineGone) {
		return textFileGone, nil
	}
	if err != nil {
		failed(ctx, "report file was not prepared", err, "audit", auditID)
		return textFileFailed, nil
	}
	return "", a.bot.SendFile(ctx, chat, fileName(shown.audit, a.checked(shown.audit), ".html"), content, "Повний звіт для розробника: усі правки, пояснення й адреси. Відкривається в браузері на комп'ютері.", nil)
}

// taskText — завдання для виконавця. Довге скорочуємо до межі повідомлення Telegram.
func taskText(fix *plan.Fix, site string) string { return escape(clip(fix.Task(site), 4096)) }

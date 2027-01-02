//go:build integration

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/auditor"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/pulse"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/store"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/telegram"
)

const (
	owner = int64(501)
	guest = int64(502)
)

// fakeEngine — SEO Auditor, який за кілька кроків віддає заданий результат. Як і справжній,
// веде один обхід за раз, а зупинений може продовжити.
type fakeEngine struct {
	mu       sync.Mutex
	started  []string
	pages    []int
	active   string
	canceled map[string]bool
	deleted  []string
	// broken — стан аудиту, який обірвав перезапуск SEO Auditor; resumed рахує продовження.
	broken  string
	resumed int
	steps   map[string]int
	// hold не дає завершитися жодному аудиту, long — лише аудитам цих сайтів.
	hold    bool
	long    map[string]bool
	err     error
	reports []auditor.Report
}

func (e *fakeEngine) Start(_ context.Context, address string, pages int, _ bool) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err != nil {
		return "", e.err
	}
	if e.active != "" {
		return "", auditor.ErrBusy
	}
	e.started, e.pages = append(e.started, address), append(e.pages, pages)
	e.active = fmt.Sprintf("00000000-0000-4000-8000-%012d", len(e.started))
	return e.active, nil
}

func number(id string) int {
	var value int
	_, _ = fmt.Sscanf(id[len(id)-12:], "%d", &value)
	return value
}

func (e *fakeEngine) Progress(_ context.Context, id string) (auditor.Progress, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.steps == nil {
		e.steps = map[string]int{}
	}
	// Як і справжній SEO Auditor, під час обходу рахує сторінки в Counts, а не в Run.
	run := auditor.Run{ID: id, Status: auditor.StatusRunning, Total: 40}
	switch {
	case e.broken != "":
		run.Status, run.Resumable, e.active = e.broken, true, ""
	case e.canceled[id]:
		run.Status, run.Resumable, e.active = "canceled", true, ""
	default:
		e.steps[id]++
	}
	held := e.hold || e.long[e.started[number(id)-1]]
	done := min(40, e.steps[id]*7)
	if held {
		done = min(done, 33)
	} else if run.Status == auditor.StatusRunning && e.steps[id] > 6 {
		run.Status, e.active = "completed", ""
	}
	progress := auditor.Progress{Run: run, Counts: map[string]int{"completed": done}}
	if run.Status == auditor.StatusRunning {
		progress.Remaining = 40 - done
	}
	return progress, nil
}

func (e *fakeEngine) Resume(_ context.Context, id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.active != "" {
		return auditor.ErrBusy
	}
	delete(e.canceled, id)
	e.broken, e.active = "", id
	e.resumed++
	return nil
}

func (e *fakeEngine) Report(_ context.Context, id string) (*auditor.Report, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	report := e.reports[min(number(id), len(e.reports))-1]
	report.Run = auditor.Run{ID: id, Status: "completed"}
	return &report, nil
}

func (e *fakeEngine) Cancel(_ context.Context, id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.canceled == nil {
		e.canceled = map[string]bool{}
	}
	e.canceled[id] = true
	if e.active == id {
		e.active = ""
	}
	return nil
}

func (e *fakeEngine) Delete(_ context.Context, id string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.deleted = append(e.deleted, id)
	return nil
}

func (e *fakeEngine) Export(context.Context, string, string, int64) ([]byte, error) {
	return []byte("<html>report</html>"), nil
}

func (e *fakeEngine) set(change func()) {
	e.mu.Lock()
	defer e.mu.Unlock()
	change()
}

func (e *fakeEngine) count() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.started)
}

func report(score float64, issues ...auditor.Issue) auditor.Report {
	pages := make([]string, 0, 40)
	for i := range 40 {
		pages = append(pages, fmt.Sprintf(`[%d,"/page-%d",200,1]`, i+1, i+1))
	}
	var section auditor.Section
	if err := json.Unmarshal([]byte(`{"name":"/","pages":[`+strings.Join(pages, ",")+`]}`), &section); err != nil {
		panic(err)
	}
	return auditor.Report{Overview: &auditor.Overview{Label: "shop.example.com", Origin: "https://shop.example.com", Score: &score, Base: 40, Checked: 40, Issues: issues, Sections: []auditor.Section{section}}}
}

func issue(key, priority, act string, points float64) auditor.Issue {
	return auditor.Issue{ID: key, Key: key, Priority: priority, Title: act, Act: act, Why: "Чому це важливо.", Fix: "Що зробити.", Want: "200", Count: 12, Pages: 12, Share: 0.3, Points: points,
		Rows: []auditor.Row{{Page: 1, URL: "https://shop.example.com/page-1", HTTP: "404"}, {Page: 2, URL: "https://shop.example.com/page-2", HTTP: "404"}}, Targets: []int64{1, 2}}
}

func (b *bench) claim(t *testing.T) {
	t.Helper()
	b.telegram.write(owner, "/start owner-"+ownerCode)
	b.telegram.wait(t, owner, "Ви власник бота")
}

func TestOwnerChecksSiteAndReadsFixes(t *testing.T) {
	engine := &fakeEngine{reports: []auditor.Report{report(78, issue("broken_links", "high", "Прибрати биті посилання", 12), issue("title_wide", "medium", "Скоротити title", 6), issue("h1_missing", "low", "Додати H1", 0.05))}}
	b := start(t, engine, nil)
	b.claim(t)

	b.telegram.write(owner, "глянь www.shop.example.com/catalog, будь ласка")
	result := b.telegram.wait(t, owner, "shop.example.com: 78 зі 100")
	if result.Photo == nil || !strings.Contains(result.Text, "2 правки піднімуть оцінку до 99") || !strings.Contains(result.Text, "1. Прибрати биті посилання, +12") {
		t.Fatalf("result = %q", result.Text)
	}
	if engine.started[0] != "https://www.shop.example.com/" || engine.pages[0] != 500 {
		t.Fatalf("started %v with %v pages", engine.started, engine.pages)
	}
	// Бот прибирає повідомлення про хід перевірки одразу після того, як надіслав результат.
	progress := func() string {
		b.telegram.mu.Lock()
		defer b.telegram.mu.Unlock()
		for _, message := range b.telegram.messages {
			if !message.Deleted && (strings.Contains(message.Text, "у черзі") || strings.Contains(message.Text, "Перевіряю")) {
				return message.Text
			}
		}
		return ""
	}
	for deadline := time.Now().Add(5 * time.Second); progress() != ""; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("progress message is still there: %q", progress())
		}
	}

	b.telegram.press(result, result.button("Що виправити першим"))
	fix := b.telegram.wait(t, owner, "Чому це важливо.")
	if fix.ID != result.ID || fix.button("‹ Попередня") != "" {
		t.Fatalf("fix opened as message %d instead of %d", fix.ID, result.ID)
	}
	b.telegram.press(fix, fix.button("Наступна ›"))
	last := b.telegram.wait(t, owner, "Скоротити title</b>")
	if last.button("Наступна ›") != "" || last.button("‹ Попередня") == "" {
		t.Fatalf("last fix keyboard = %v", last.Keyboard)
	}
	b.telegram.press(last, last.button("Завдання для виконавця"))
	if task := b.telegram.wait(t, owner, "Що зробити: Що зробити."); !strings.Contains(task.Text, "https://shop.example.com/page-1") {
		t.Fatalf("task = %q", task.Text)
	}
	b.telegram.press(last, last.button("До оцінки"))
	again := b.telegram.wait(t, owner, "78 зі 100")
	b.telegram.press(again, again.button("Звіт PDF"))
	document := b.telegram.wait(t, owner, "Звіт у PDF")
	if !strings.HasPrefix(document.File, "shop.example.com SEO ") || !strings.HasSuffix(document.File, ".pdf") || !bytes.HasPrefix(document.Content, []byte("%PDF-")) {
		t.Fatalf("report = %s, %d bytes", document.File, len(document.Content))
	}
	b.telegram.press(document, document.button("Усі адреси для розробника"))
	if file := b.telegram.wait(t, owner, "Повний звіт"); !strings.HasSuffix(file.File, ".html") || string(file.Content) != "<html>report</html>" {
		t.Fatalf("file %q with %q", file.File, file.Content)
	}

	// Той самий сайт у межах години не навантажуємо вдруге.
	b.telegram.write(owner, "shop.example.com")
	for deadline := time.Now().Add(5 * time.Second); b.telegram.count(owner) < 6 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if engine.count() != 1 {
		t.Fatalf("the site was audited %d times", engine.count())
	}
}

func TestAvatarIsSetOnce(t *testing.T) {
	b := start(t, &fakeEngine{}, nil)
	b.claim(t)
	b.stop()
	b.telegram.mu.Lock()
	if len(b.telegram.avatars) != 1 {
		t.Fatalf("avatar was set %d times", len(b.telegram.avatars))
	}
	if picture, kind, err := image.DecodeConfig(bytes.NewReader(b.telegram.avatars[0])); err != nil || kind != "jpeg" || picture.Width != picture.Height {
		t.Fatalf("avatar is %s %dx%d: %v", kind, picture.Width, picture.Height, err)
	}
	// Власник прибрав аватар: після перезапуску бот не повертає його.
	b.telegram.avatars = nil
	b.telegram.mu.Unlock()
	if err := b.app.setAvatar(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if len(b.telegram.avatars) != 0 {
		t.Fatal("the bot put the avatar back")
	}
	// Інший бот на тому самому сервері вже має власний аватар.
	b.telegram.avatars = [][]byte{nil}
	if err := b.app.setAvatar(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	if len(b.telegram.avatars) != 1 {
		t.Fatal("the bot replaced the avatar chosen by the owner")
	}
}

func TestClosedBotAndInvitation(t *testing.T) {
	engine := &fakeEngine{reports: []auditor.Report{report(90)}}
	b := start(t, engine, nil)
	b.claim(t)
	b.telegram.write(guest, "/start")
	closed := b.telegram.wait(t, guest, "лише для запрошених")
	if closed.Keyboard[0][0].URL != "https://t.me/example" || closed.Keyboard[1][0].Text != "Програма для Windows" {
		t.Fatalf("closed bot keyboard = %+v", closed.Keyboard)
	}
	b.telegram.write(guest, "/start owner-"+ownerCode)
	b.telegram.wait(t, guest, textOwnerTaken)
	b.telegram.write(guest, "/stats")
	b.telegram.write(guest, "shop.example.com")
	b.telegram.write(guest, "/start in-000000")
	time.Sleep(200 * time.Millisecond)
	if engine.count() != 0 {
		t.Fatal("a stranger started an audit")
	}

	b.telegram.write(owner, "/stats")
	stats := b.telegram.wait(t, owner, "Статистика")
	b.telegram.press(stats, stats.button("Запросити людину"))
	invite := b.telegram.wait(t, owner, "?start=in-")
	b.telegram.write(guest, "/start "+invite.Text[strings.Index(invite.Text, "in-"):])
	b.telegram.wait(t, guest, "Вам відкрито доступ")
	b.telegram.write(guest, "shop.example.com")
	b.telegram.wait(t, guest, "shop.example.com: 90 зі 100")
	if engine.pages[0] != 200 {
		t.Fatalf("guest got %d pages", engine.pages[0])
	}

	stranger := int64(777)
	b.telegram.press(stats, stats.button("Відкрити бот для всіх"))
	b.telegram.wait(t, owner, "Бот відкритий для всіх.")
	b.telegram.write(stranger, "/start site_footer")
	b.telegram.wait(t, stranger, "Надішліть адресу сайту")
	b.telegram.press(stats, "stats")
	b.telegram.wait(t, owner, "site_footer: 1 / 0 / 0")
}

func TestGuestLimits(t *testing.T) {
	engine := &fakeEngine{reports: []auditor.Report{report(90)}}
	b := start(t, engine, nil)
	b.claim(t)
	if err := b.store.SetState(t.Context(), stateOpen, "yes"); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		b.telegram.write(guest, fmt.Sprintf("shop%d.example.com", i))
		result := b.telegram.wait(t, guest, fmt.Sprintf("shop%d.example.com: 90 зі 100", i))
		b.telegram.press(result, result.button("Стежити за сайтом"))
		if i < 2 {
			b.telegram.wait(t, guest, fmt.Sprintf("Стежу за <b>shop%d.example.com", i))
		} else {
			b.telegram.wait(t, guest, "Можна стежити за 2 сайтами")
		}
	}
	b.telegram.write(guest, "shop9.example.com")
	limit := b.telegram.wait(t, guest, "На добу можна зробити 3 перевірки")
	if order := limit.Keyboard[0][0]; order.Text != "Повний аудит" || order.Style != "primary" || limit.Keyboard[1][0].Text != "Програма для Windows" {
		t.Fatalf("keyboard at the limit = %+v", limit.Keyboard)
	}
	// Повний аудит можна замовити й для сайту, на який перевірок уже не вистачило.
	b.telegram.press(limit, limit.Keyboard[0][0].Data)
	offer := b.telegram.wait(t, guest, "Повний аудит: shop9.example.com")
	if !strings.Contains(offer.Text, "Ціну й термін він назве до початку роботи") || !strings.Contains(offer.Text, "заявку: ваше ім'я в Telegram і сайт.") {
		t.Fatalf("offer = %q", offer.Text)
	}
	b.telegram.press(offer, offer.button("Надіслати заявку"))
	b.telegram.wait(t, guest, "Заявку на повний аудит <b>shop9.example.com</b> надіслано")
	lead := b.telegram.wait(t, owner, "Заявка на повний аудит: shop9.example.com")
	if !strings.Contains(lead.Text, "не перевірив") || strings.Contains(lead.Text, "Ціна") || lead.button("Відкрити результат") != "" {
		t.Fatalf("lead = %q %+v", lead.Text, lead.Keyboard)
	}
}

// limited — результат сайту, якому не вистачило сторінок безкоштовної перевірки.
func limited(score float64, issues ...auditor.Issue) auditor.Report {
	cut := report(score, issues...)
	cut.Overview.PageLimit = 40
	return cut
}

func TestLargeSiteIsOfferedFullAudit(t *testing.T) {
	engine := &fakeEngine{reports: []auditor.Report{limited(62, issue("broken_links", "high", "Прибрати биті посилання", 12))}}
	b := start(t, engine, func(b *bench) { b.telegram.username = "olena" })
	b.claim(t)
	b.telegram.write(owner, "/stats")
	b.telegram.wait(t, owner, "Ціну повного аудиту не вказано")
	b.telegram.write(owner, "/price аудит від  27 000 грн, 7 робочих днів")
	b.telegram.wait(t, owner, "Повний аудит: від 27 000 грн, 7 робочих днів\nДопомога з правками: не вказано")
	b.telegram.write(owner, "/price правки 1 600 <грн> за годину")
	b.telegram.wait(t, owner, "Допомога з правками: 1 600 &lt;грн&gt; за годину")
	if err := b.store.SetState(t.Context(), stateOpen, "yes"); err != nil {
		t.Fatal(err)
	}
	b.telegram.write(guest, "/price аудит 1 грн")
	help := b.telegram.wait(t, guest, "Послуги розробника")
	if !strings.Contains(help.Text, "• повний аудит: від 27 000 грн, 7 робочих днів\n• допомога з правками: 1 600 &lt;грн&gt; за годину") || help.Keyboard[0][0].Text != "Розробник" {
		t.Fatalf("help = %q %+v", help.Text, help.Keyboard)
	}

	b.telegram.write(guest, "/start seo_chat")
	b.telegram.wait(t, guest, "Надішліть адресу сайту")
	b.telegram.write(guest, "shop.example.com")
	result := b.telegram.wait(t, guest, "shop.example.com: 62 зі 100")
	first, last := result.Keyboard[0][0], result.Keyboard[len(result.Keyboard)-1][0]
	if first.Text != "Повний аудит, від 27 000 грн" || first.Style != "primary" || last.Text != "Програма для Windows" || !strings.Contains(result.Text, "Решту перевірить розробник") {
		t.Fatalf("result = %q %+v", result.Text, result.Keyboard)
	}
	for _, row := range result.Keyboard[1:] {
		for _, button := range row {
			if button.Style == "primary" {
				t.Errorf("one more main button: %q", button.Text)
			}
		}
	}
	// Друга мітка не перебиває першої: людину привела перша спільнота.
	b.telegram.write(guest, "/start other_chat")
	b.telegram.press(result, first.Data)
	offer := b.telegram.wait(t, guest, "<b>Повний аудит: shop.example.com</b>")
	for _, part := range []string{"Ціна: <b>від 27 000 грн</b>\nТермін: <b>7 робочих днів</b>", "звіт PDF", "оцінку й перелік правок"} {
		if !strings.Contains(offer.Text, part) {
			t.Errorf("offer has no %q: %s", part, offer.Text)
		}
	}
	b.telegram.press(offer, offer.button("Надіслати заявку"))
	lead := b.telegram.wait(t, owner, "Заявка на повний аудит: shop.example.com")
	for _, part := range []string{"@olena\nЦіна в боті: від 27 000 грн, 7 робочих днів", "Оцінка 62 зі 100", "Перевірено перші 40", "Мітка посилання: seo_chat"} {
		if !strings.Contains(strings.ReplaceAll(lead.Text, "\u00a0", " "), part) {
			t.Errorf("lead has no %q: %s", part, lead.Text)
		}
	}
	// Заявка на правки для того самого сайту — інше прохання, тому доходить теж.
	b.telegram.press(result, result.button(textHelpWanted))
	fixes := b.telegram.wait(t, guest, "Допомога з правками: shop.example.com")
	if !strings.Contains(fixes.Text, "Ціна: <b>1 600 &lt;грн&gt; за годину</b>\n\nОстаточну ціну й термін") {
		t.Errorf("offer = %q", fixes.Text)
	}
	b.telegram.press(fixes, fixes.button("Надіслати заявку"))
	b.telegram.wait(t, owner, "Заявка: shop.example.com")
	b.telegram.write(owner, "/stats")
	b.telegram.wait(t, owner, "усього 2: аудит 1, правки 1")
	b.telegram.wait(t, owner, "seo_chat: 1 / 0 / 2")

	// Власникові власний аудит не пропонуємо.
	b.telegram.press(lead, lead.button("Відкрити результат"))
	own := b.telegram.wait(t, owner, "shop.example.com: 62 зі 100")
	if own.Keyboard[0][0].Text != "Що виправити першим" || !strings.Contains(own.Text, "Увесь сайт перевіряє програма для Windows") {
		t.Errorf("owner sees %q %+v", own.Text, own.Keyboard)
	}
	b.telegram.write(owner, "/price аудит -")
	b.telegram.wait(t, owner, "Повний аудит: не вказано")
}

func TestManyLeadsAreNotLostSilently(t *testing.T) {
	b := start(t, &fakeEngine{reports: []auditor.Report{report(90)}}, nil)
	b.claim(t)
	if _, err := b.store.Visit(t.Context(), guest, ""); err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		site, err := b.store.Site(t.Context(), fmt.Sprintf("shop%d.example.com", i), "https://example.com/")
		if err != nil {
			t.Fatal(err)
		}
		screen, err := b.app.sendLead(t.Context(), request{service: fullAudit, site: site}, guest, telegram.User{ID: guest})
		if err != nil {
			t.Fatal(err)
		}
		if refused := strings.Contains(screen.Text, "не надіслано"); refused != (i == 5) {
			t.Errorf("request %d: %q", i+1, screen.Text)
		}
	}
}

// Telegram відхиляє кнопку, довшу за 64 байти, а з нею й усе повідомлення.
func TestLongAddressStillHasOffer(t *testing.T) {
	b := start(t, &fakeEngine{}, nil)
	for length, want := range map[int]telegram.Button{
		58: {Text: "Повний аудит", Data: "order:" + strings.Repeat("a", 58), Style: "primary"},
		59: {Text: "Повний аудит", URL: "https://t.me/example", Style: "primary"},
	} {
		if got, err := b.app.orderButton(t.Context(), strings.Repeat("a", length)); err != nil || got != want {
			t.Errorf("%d characters: %+v, %v", length, got, err)
		}
	}
}

func TestLinksWithLabels(t *testing.T) {
	b := start(t, &fakeEngine{}, nil)
	b.claim(t)
	b.telegram.write(owner, "/link seo_chat ppc-chat")
	b.telegram.wait(t, owner, "https://t.me/seo_auditor_bot?start=seo_chat\nhttps://t.me/seo_auditor_bot?start=ppc-chat\n")
	b.telegram.write(owner, "/link спільнота")
	b.telegram.wait(t, owner, "Мітка <b>спільнота</b> не підходить")
	b.telegram.write(owner, "/link in-chat")
	b.telegram.wait(t, owner, "Мітка <b>in-chat</b> не підходить")
	b.telegram.write(owner, "/link")
	b.telegram.wait(t, owner, "робіть окреме посилання")
}

func TestAddressProblemsAreExplainedAtOnce(t *testing.T) {
	engine := &fakeEngine{reports: []auditor.Report{report(90)}}
	b := start(t, engine, func(b *bench) {
		b.sites.set("https://typo.example.com/", pulse.Result{State: pulse.Down, Reason: pulse.ReasonNoDomain})
		b.sites.set("https://dead.example.com/", pulse.Result{State: pulse.Down, Reason: pulse.ReasonHTTP, Code: 503})
		b.sites.set("https://old.example.com/", pulse.Result{State: pulse.Down, Reason: pulse.ReasonRefused})
		b.sites.set("https://moved.example.com/", pulse.Result{State: pulse.Up, Code: 200, Final: "https://www.new.example.com/ua/"})
	})
	b.claim(t)
	b.telegram.write(owner, "typo.example.com")
	b.telegram.wait(t, owner, "не знайдено")
	b.telegram.write(owner, "dead.example.com")
	b.telegram.wait(t, owner, "відповідає помилкою 503")
	b.telegram.write(owner, "привіт")
	b.telegram.wait(t, owner, "Не бачу тут адреси")
	b.telegram.write(owner, "old.example.com")
	b.telegram.wait(t, owner, "old.example.com: 90 зі 100")
	if engine.started[0] != "http://old.example.com/" {
		t.Fatalf("started %v", engine.started)
	}
	b.telegram.write(owner, "moved.example.com")
	moved := b.telegram.wait(t, owner, "переадресовує на <b>new.example.com</b>")
	b.telegram.press(moved, moved.Keyboard[0][0].Data)
	b.telegram.wait(t, owner, "new.example.com: 90 зі 100")
}

func TestWatchTellsOnlyAboutChanges(t *testing.T) {
	engine := &fakeEngine{reports: []auditor.Report{report(90, issue("broken_links", "high", "Прибрати биті посилання", 6))}}
	b := start(t, engine, nil)
	b.claim(t)
	const site = "https://shop.example.com/"
	b.telegram.write(owner, "shop.example.com")
	result := b.telegram.wait(t, owner, "90 зі 100")
	b.telegram.press(result, result.button("Стежити за сайтом"))
	b.telegram.wait(t, owner, "Стежу за")
	time.Sleep(300 * time.Millisecond)
	before := b.telegram.count(owner)

	// Одна невдача — ще не аварія.
	b.sites.set(site, pulse.Result{State: pulse.Down, Reason: pulse.ReasonHTTP, Code: 503})
	down := b.telegram.wait(t, owner, "shop.example.com: не відкривається")
	if !strings.Contains(down.Text, "503") || down.Photo == nil {
		t.Fatalf("down = %q", down.Text)
	}
	time.Sleep(200 * time.Millisecond)
	b.sites.set(site, pulse.Result{State: pulse.Up, Code: 200, NoIndex: true})
	b.telegram.wait(t, owner, "shop.example.com: знову працює")
	b.telegram.wait(t, owner, "shop.example.com: сайт закрили від Google")
	b.sites.set(site, pulse.Result{State: pulse.Up, Code: 200})
	b.telegram.wait(t, owner, "знову відкритий для Google")
	b.sites.set(site, pulse.Result{State: pulse.Up, Code: 200, Final: "https://parking.example.net/", NoIndex: true})
	b.telegram.wait(t, owner, "переадресовує на parking.example.net")
	b.sites.set(site, pulse.Result{State: pulse.Up, Code: 200, CertificateEnds: time.Now().Add(5 * 24 * time.Hour), CertificateLife: 6 * 24 * time.Hour})
	b.telegram.wait(t, owner, "редирект прибрали")
	b.sites.set(site, pulse.Result{State: pulse.Up, Code: 200, CertificateEnds: time.Now().Add(5 * 24 * time.Hour), CertificateLife: 90 * 24 * time.Hour})
	b.telegram.wait(t, owner, "сертифікат закінчується")
	b.sites.set(site, pulse.Result{State: pulse.Up, Code: 200, CertificateEnds: time.Now().Add(90 * 24 * time.Hour), CertificateLife: 90 * 24 * time.Hour})
	b.telegram.wait(t, owner, "сертифікат оновлено")
	time.Sleep(200 * time.Millisecond)
	if sent := b.telegram.count(owner) - before; sent != 8 {
		t.Fatalf("%d messages instead of 8", sent)
	}

	// Без власного зв'язку бот не звинувачує сайт.
	b.online = false
	b.sites.set(site, pulse.Result{State: pulse.Down, Reason: pulse.ReasonTimeout})
	time.Sleep(300 * time.Millisecond)
	if sent := b.telegram.count(owner) - before; sent != 8 {
		t.Fatal("the bot blamed the site for its own outage")
	}
	b.sites.set(site, pulse.Result{State: pulse.Up, Code: 200})
	b.telegram.write(owner, "/sites")
	if list := b.telegram.wait(t, owner, "Стежу за 1"); list.Photo == nil || list.button("shop.example.com") == "" {
		t.Fatalf("sites = %+v", list.Keyboard)
	}
}

func TestWeeklyAuditWritesOnlyWhenSomethingChanged(t *testing.T) {
	links := issue("broken_links", "high", "Прибрати биті посилання", 6)
	engine := &fakeEngine{reports: []auditor.Report{
		report(90, links),
		report(90, links),
		report(80, links, issue("http_5xx", "critical", "Прибрати помилки сервера", 10)),
		report(100),
	}}
	b := start(t, engine, nil)
	b.claim(t)
	b.telegram.write(owner, "shop.example.com")
	result := b.telegram.wait(t, owner, "90 зі 100")
	b.telegram.press(result, result.button("Стежити за сайтом"))
	b.telegram.wait(t, owner, "Стежу за")
	before := b.telegram.count(owner)
	weekly := func(number int) {
		t.Helper()
		if err := b.store.ScheduleAudit(t.Context(), 1, time.Now()); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if seen, err := b.store.Seen(t.Context(), owner, 1); err != nil {
				t.Fatal(err)
			} else if seen.Audit == int64(number) {
				return
			}
		}
		t.Fatalf("audit %d was not shown", number)
	}
	weekly(2)
	if b.telegram.count(owner) != before {
		t.Fatal("the bot wrote although nothing changed")
	}
	weekly(3)
	bad := b.telegram.wait(t, owner, "нове: прибрати помилки сервера")
	if !strings.Contains(bad.Text, "Оцінка 90 → 80") {
		t.Fatalf("change = %q", bad.Text)
	}
	weekly(4)
	b.telegram.wait(t, owner, "закрито 2 правки")
	b.app.clean(t.Context())
	if len(engine.deleted) != 0 {
		t.Fatalf("fresh audits were deleted: %v", engine.deleted)
	}
}

// Після оновлення SEO Auditor рахує ту саму сторінку за новими правилами. На сайті нічого не
// змінилося, тому бот мовчить, а попередня оцінка вже порахована так само, як нова.
func TestNewRulesAreNotAChangeOnTheSite(t *testing.T) {
	canonical := issue("canonical_wrong", "high", "Виправити canonical", 4)
	engine := &fakeEngine{reports: []auditor.Report{report(84, issue("sitemap_errors", "high", "Почистити sitemap", 9))}}
	b := start(t, engine, nil)
	b.claim(t)
	b.telegram.write(owner, "shop.example.com")
	result := b.telegram.wait(t, owner, "84 зі 100")
	b.telegram.press(result, result.button("Стежити за сайтом"))
	b.telegram.wait(t, owner, "Стежу за")
	before := b.telegram.count(owner)
	engine.set(func() {
		next := report(95, canonical)
		next.Since = &auditor.Since{ID: "00000000-0000-4000-8000-000000000001"}
		engine.reports = []auditor.Report{report(95, canonical), next}
	})
	if err := b.store.ScheduleAudit(t.Context(), 1, time.Now()); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if seen, err := b.store.Seen(t.Context(), owner, 1); err != nil {
			t.Fatal(err)
		} else if seen.Audit == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the second audit was not shown")
		}
	}
	if b.telegram.count(owner) != before {
		t.Fatal("the bot took new rules for a change on the site")
	}
	if old, err := b.store.Audit(t.Context(), 1); err != nil || *old.Result.Score != 95 || old.Result.Fixes[0].Key != "canonical_wrong" {
		t.Fatalf("previous result = %+v, %v", old.Result, err)
	}
}

func TestStopAndQueue(t *testing.T) {
	engine := &fakeEngine{hold: true, reports: []auditor.Report{report(90)}}
	b := start(t, engine, nil)
	b.claim(t)
	b.telegram.write(owner, "first.example.com")
	first := b.telegram.wait(t, owner, "Сторінок: ")
	b.telegram.write(owner, "second.example.com")
	b.telegram.wait(t, owner, "Перед ним ще 1 сайт")
	before := b.telegram.count(owner)
	b.telegram.write(owner, "second.example.com")
	for b.telegram.count(owner) == before {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	b.telegram.mu.Lock()
	waiting := 0
	for _, message := range b.telegram.messages {
		if strings.Contains(message.Text, "Перед ним") && !message.Deleted {
			waiting++
		}
	}
	b.telegram.mu.Unlock()
	if waiting != 1 {
		t.Fatalf("%d queue messages for one site", waiting)
	}
	b.telegram.press(first, first.button("Зупинити"))
	b.telegram.wait(t, owner, "first.example.com</b> зупинено")
	b.telegram.wait(t, owner, "Перевіряю <b>second.example.com")
	engine.set(func() { engine.hold = false })
	b.telegram.wait(t, owner, "second.example.com: 90 зі 100")
}

func TestLeadReachesOwner(t *testing.T) {
	engine := &fakeEngine{reports: []auditor.Report{report(62, issue("broken_links", "high", "Прибрати биті посилання", 12), issue("title_wide", "medium", "Скоротити title", 6))}}
	b := start(t, engine, func(b *bench) { b.telegram.username = "olena" })
	b.claim(t)
	if err := b.store.SetState(t.Context(), stateOpen, "yes"); err != nil {
		t.Fatal(err)
	}
	b.telegram.write(guest, "/start seo_chat")
	b.telegram.wait(t, guest, "Надішліть адресу сайту")
	b.telegram.write(guest, "shop.example.com")
	result := b.telegram.wait(t, guest, "shop.example.com: 62 зі 100")
	b.telegram.press(result, result.button(textHelpWanted))
	offer := b.telegram.wait(t, guest, "Надішлю розробнику бота заявку")
	if strings.Contains(offer.Text, "немає нікнейма") {
		t.Fatalf("offer = %q", offer.Text)
	}
	b.telegram.press(offer, offer.button("Надіслати заявку"))
	b.telegram.press(offer, offer.button("Надіслати заявку"))
	b.telegram.wait(t, guest, "уже надіслано")
	lead := b.telegram.wait(t, owner, "Заявка: shop.example.com")
	for _, part := range []string{`tg://user?id=502`, "Олена &lt;Коваль&gt;</a>, @olena", "Оцінка 62 зі 100. 2 правки піднімуть", "1. Прибрати биті посилання, +12", "Мітка посилання: seo_chat"} {
		if !strings.Contains(lead.Text, part) {
			t.Errorf("lead has no %q: %s", part, lead.Text)
		}
	}
	if lead.Keyboard[0][0].URL != "https://t.me/olena" {
		t.Errorf("lead keyboard = %+v", lead.Keyboard)
	}
	// Власник відкриває чужий результат із заявки, і заявку самому собі йому не пропонують.
	b.telegram.press(lead, lead.button("Відкрити результат"))
	own := b.telegram.wait(t, owner, "shop.example.com: 62 зі 100")
	for _, row := range own.Keyboard {
		for _, button := range row {
			if button.Text == textHelpWanted {
				t.Error("the owner is offered his own help")
			}
		}
	}
	time.Sleep(200 * time.Millisecond)
	b.telegram.mu.Lock()
	sent := 0
	for _, message := range b.telegram.messages {
		if strings.Contains(message.Text, "Заявка: ") {
			sent++
		}
	}
	b.telegram.mu.Unlock()
	if sent != 1 {
		t.Errorf("%d leads for one request", sent)
	}
	b.telegram.write(owner, "/stats")
	b.telegram.wait(t, owner, "Заявок за тиждень: 1, усього 1: правки 1")
	b.telegram.wait(t, owner, "seo_chat: 1 / 0 / 1")
}

// Сторож розбудив людину: заявка поруч. Без нікнейма бот радить написати розробнику самому.
func TestLeadFromIncident(t *testing.T) {
	engine := &fakeEngine{reports: []auditor.Report{report(100)}}
	b := start(t, engine, nil)
	b.claim(t)
	if err := b.store.SetState(t.Context(), stateOpen, "yes"); err != nil {
		t.Fatal(err)
	}
	b.telegram.write(guest, "shop.example.com")
	result := b.telegram.wait(t, guest, "shop.example.com: 100 зі 100")
	b.telegram.press(result, result.button("Стежити за сайтом"))
	b.telegram.wait(t, guest, "Стежу за")
	time.Sleep(200 * time.Millisecond)
	b.sites.set("https://shop.example.com/", pulse.Result{State: pulse.Up, Code: 200, NoIndex: true})
	alarm := b.telegram.wait(t, guest, "сайт закрили від Google")
	b.telegram.press(alarm, alarm.button("Потрібна допомога"))
	offer := b.telegram.wait(t, guest, "Надішлю розробнику бота заявку")
	if !strings.Contains(offer.Text, "немає нікнейма") || offer.Keyboard[1][0].URL != "https://t.me/example" {
		t.Fatalf("offer = %q %+v", offer.Text, offer.Keyboard)
	}
	b.telegram.press(offer, offer.button("Надіслати заявку"))
	lead := b.telegram.wait(t, owner, "Заявка: shop.example.com")
	if !strings.Contains(lead.Text, "Зараз: сайт закрили від Google.") || lead.button("Відкрити результат") == "" {
		t.Fatalf("lead = %q %+v", lead.Text, lead.Keyboard)
	}
}

// Довгий сайт власника не затримує людей: вони проходять між частинами його обходу.
func TestLongAuditLetsOthersPass(t *testing.T) {
	const long = "https://long.example.com/"
	engine := &fakeEngine{long: map[string]bool{long: true}, reports: []auditor.Report{report(90)}}
	b := start(t, engine, func(b *bench) { b.app.pace.Turn = 150 * time.Millisecond })
	b.claim(t)
	if err := b.store.SetState(t.Context(), stateOpen, "yes"); err != nil {
		t.Fatal(err)
	}
	b.telegram.write(owner, "long.example.com")
	b.telegram.wait(t, owner, "Сторінок: ")
	b.telegram.write(guest, "first.example.com")
	b.telegram.write(777, "second.example.com")
	b.telegram.wait(t, guest, "first.example.com: 90 зі 100")
	b.telegram.wait(t, 777, "second.example.com: 90 зі 100")
	engine.set(func() {
		if len(engine.started) != 3 || engine.started[0] != long {
			t.Errorf("started %v", engine.started)
		}
	})
	b.telegram.wait(t, owner, "Сторінок: ")
	waitUntil(t, "the long audit goes on", func() bool {
		engine.mu.Lock()
		defer engine.mu.Unlock()
		return engine.resumed > 0 && engine.active != ""
	})
	engine.set(func() { engine.long = nil })
	b.telegram.wait(t, owner, "long.example.com: 90 зі 100")
	if engine.count() != 3 {
		t.Fatalf("audits started %d times", engine.count())
	}
}

// Час на паузі не входить у межу повільного сайту, а зупинити можна й призупинену перевірку.
func TestPausedAudit(t *testing.T) {
	engine := &fakeEngine{hold: true, reports: []auditor.Report{report(90)}}
	b := start(t, engine, func(b *bench) { b.app.pace.Turn = 100 * time.Millisecond })
	b.claim(t)
	b.telegram.write(owner, "first.example.com")
	b.telegram.wait(t, owner, "Сторінок: ")
	b.telegram.write(owner, "second.example.com")
	paused := b.telegram.wait(t, owner, "пропускаю вперед")
	if !strings.Contains(paused.Text, "first.example.com") || !strings.Contains(paused.Text, " із 40") {
		t.Fatalf("paused = %q", paused.Text)
	}
	audit, err := b.store.Audit(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if audit.Status != store.Queued || audit.Run == "" || audit.Spent <= 0 || audit.Spent > 10*time.Second {
		t.Fatalf("paused audit = %+v", audit)
	}
	if left := b.app.timeLeft(audit); left != 250*time.Second-audit.Spent {
		t.Fatalf("%s left", left)
	}
	b.telegram.press(paused, paused.button("Зупинити"))
	b.telegram.wait(t, owner, "first.example.com</b> зупинено")
	engine.set(func() { engine.hold = false })
	b.telegram.wait(t, owner, "second.example.com: 90 зі 100")
	time.Sleep(200 * time.Millisecond)
	engine.set(func() {
		if len(engine.started) != 2 || engine.active != "" {
			t.Errorf("started %v, active %q", engine.started, engine.active)
		}
	})
}

// Захист від ботів — не те саме, що сайт, який не відповідає: людина має знати, що робити.
func TestProtectedSiteIsExplained(t *testing.T) {
	protected := report(0)
	protected.Overview.Score = nil
	protected.Overview.NotChecked = &auditor.Issue{Count: 1, Rows: []auditor.Row{{URL: "https://shop.example.com/", Found: "Захист сайту показав аудитору перевірку на робота замість сторінки"}}}
	var section auditor.Section
	if err := json.Unmarshal([]byte(`{"name":"/","pages":[[1,"/",0,1]]}`), &section); err != nil {
		t.Fatal(err)
	}
	protected.Overview.Sections = []auditor.Section{section}
	b := start(t, &fakeEngine{reports: []auditor.Report{protected}}, nil)
	b.claim(t)
	b.telegram.write(owner, "shop.example.com")
	failure := b.telegram.wait(t, owner, "захист від ботів")
	if !strings.Contains(failure.Text, "Cloudflare") || len(failure.Keyboard) != 1 || failure.Keyboard[0][0].Text != "Програма для Windows" {
		t.Fatalf("failure = %q %+v", failure.Text, failure.Keyboard)
	}
	if err := b.store.SetState(t.Context(), stateOpen, "yes"); err != nil {
		t.Fatal(err)
	}
	b.telegram.write(guest, "shop.example.com")
	failure = b.telegram.wait(t, guest, "захист від ботів")
	if len(failure.Keyboard) != 2 || failure.Keyboard[0][0].Data != "order:shop.example.com" || !strings.Contains(failure.Text, "Або замовте повний аудит") {
		t.Fatalf("guest sees %q %+v", failure.Text, failure.Keyboard)
	}
	b.telegram.write(owner, "/stats")
	b.telegram.wait(t, owner, "Чому не вдалися перевірки за тиждень:\nзахист від ботів: 2 (shop.example.com)")
	b.telegram.press(failure, failure.Keyboard[0][0].Data)
	offer := b.telegram.wait(t, guest, "Повний аудит: shop.example.com")
	b.telegram.press(offer, offer.button("Надіслати заявку"))
	b.telegram.wait(t, owner, "Перевірка не вдалася: захист від ботів.")
}

// Сайт, закритий від Google, — найочевидніший клієнт: йому потрібні й правка, і перевірка.
func TestClosedSiteIsOfferedHelp(t *testing.T) {
	closed := report(0, issue("robots_blocked", "high", "Відкрити сайт у robots.txt", 50))
	closed.Overview.Score, closed.Overview.Sections = nil, nil
	b := start(t, &fakeEngine{reports: []auditor.Report{closed}}, nil)
	b.claim(t)
	b.telegram.write(owner, "shop.example.com")
	if own := b.telegram.wait(t, owner, "robots.txt на <b>shop.example.com</b> забороняє обхід"); len(own.Keyboard) != 0 {
		t.Fatalf("owner is offered %+v", own.Keyboard)
	}
	if err := b.store.SetState(t.Context(), stateOpen, "yes"); err != nil {
		t.Fatal(err)
	}
	b.telegram.write(guest, "shop.example.com")
	failure := b.telegram.wait(t, guest, "Розробник може відкрити сайт для Google")
	if len(failure.Keyboard) != 2 || failure.Keyboard[0][0].Text != "Повний аудит" || failure.Keyboard[0][0].Style != "primary" {
		t.Fatalf("guest sees %+v", failure.Keyboard)
	}
	b.telegram.press(failure, failure.button(textHelpWanted))
	offer := b.telegram.wait(t, guest, "Допомога з правками: shop.example.com")
	if !strings.Contains(offer.Text, "ваше ім'я в Telegram і сайт.") {
		t.Errorf("offer = %q", offer.Text)
	}
	b.telegram.press(offer, offer.button("Надіслати заявку"))
	b.telegram.wait(t, guest, "Заявку щодо <b>shop.example.com</b> надіслано")
	lead := b.telegram.wait(t, owner, "<b>Заявка: shop.example.com</b>")
	if !strings.Contains(lead.Text, "Перевірка не вдалася: закритий у robots.txt.") {
		t.Errorf("lead = %q", lead.Text)
	}
}

func TestBrokenSiteIsOfferedHelp(t *testing.T) {
	b := start(t, &fakeEngine{}, func(b *bench) {
		b.sites.set("https://typo.example.com/", pulse.Result{State: pulse.Down, Reason: pulse.ReasonNoDomain})
		b.sites.set("https://dead.example.com/", pulse.Result{State: pulse.Down, Reason: pulse.ReasonHTTP, Code: 500})
	})
	b.claim(t)
	if err := b.store.SetState(t.Context(), stateOpen, "yes"); err != nil {
		t.Fatal(err)
	}
	b.telegram.write(guest, "typo.example.com")
	if typo := b.telegram.wait(t, guest, "не знайдено"); len(typo.Keyboard) != 0 {
		t.Errorf("a typo is offered %+v", typo.Keyboard)
	}
	b.telegram.write(guest, "dead.example.com")
	dead := b.telegram.wait(t, guest, "відповідає помилкою 500")
	b.telegram.press(dead, dead.button(textHelpWanted))
	offer := b.telegram.wait(t, guest, "Допомога з правками: dead.example.com")
	b.telegram.press(offer, offer.button("Надіслати заявку"))
	b.telegram.wait(t, owner, "<b>Заявка: dead.example.com</b>")
	b.telegram.write(owner, "dead.example.com")
	if own := b.telegram.wait(t, owner, "відповідає помилкою 500"); len(own.Keyboard) != 0 {
		t.Errorf("owner is offered %+v", own.Keyboard)
	}
}

func TestSupportIsOfferedWithPlan(t *testing.T) {
	engine := &fakeEngine{reports: []auditor.Report{report(62, issue("broken_links", "high", "Прибрати биті посилання", 12))}}
	b := start(t, engine, func(b *bench) { b.telegram.username = "olena" })
	b.claim(t)
	b.telegram.write(owner, "/price підтримка від 12 000 грн на місяць, 10 годин роботи")
	b.telegram.wait(t, owner, "Щомісячна підтримка: від 12 000 грн на місяць, 10 годин роботи")
	if err := b.store.SetState(t.Context(), stateOpen, "yes"); err != nil {
		t.Fatal(err)
	}
	b.telegram.write(guest, "/help")
	b.telegram.wait(t, guest, "• щомісячна підтримка: від 12 000 грн на місяць, 10 годин роботи")
	b.telegram.write(guest, "shop.example.com")
	result := b.telegram.wait(t, guest, "shop.example.com: 62 зі 100")
	const button = "Підтримка, від 12 000 грн на місяць"
	b.telegram.press(result, result.button("Звіт PDF"))
	if file := b.telegram.wait(t, guest, "Звіт у PDF"); file.button(button) == "" {
		t.Errorf("report keyboard = %+v", file.Keyboard)
	}
	b.telegram.press(result, result.button("Стежити за сайтом"))
	watch := b.telegram.wait(t, guest, "бере сайти на щомісячну підтримку")
	b.telegram.press(watch, watch.button(button))
	offer := b.telegram.wait(t, guest, "<b>Щомісячна підтримка: shop.example.com</b>")
	for _, part := range []string{"Ціна: <b>від 12 000 грн на місяць</b>\nОбсяг: <b>10 годин роботи</b>\n\nОстаточну ціну й обсяг він підтвердить", "звіт 1-го числа"} {
		if !strings.Contains(offer.Text, part) {
			t.Errorf("offer has no %q: %s", part, offer.Text)
		}
	}
	b.telegram.press(offer, offer.button("Надіслати заявку"))
	b.telegram.wait(t, guest, "Заявку на підтримку <b>shop.example.com</b> надіслано")
	lead := b.telegram.wait(t, owner, "<b>Заявка на підтримку: shop.example.com</b>")
	if !strings.Contains(lead.Text, "Ціна в боті: від 12 000 грн на місяць, 10 годин роботи") {
		t.Errorf("lead = %q", lead.Text)
	}
	b.telegram.write(owner, "/stats")
	b.telegram.wait(t, owner, "усього 1: підтримка 1")

	// Власникові його ж підтримку не пропонуємо.
	b.telegram.press(lead, lead.button("Відкрити результат"))
	own := b.telegram.wait(t, owner, "shop.example.com: 62 зі 100")
	b.telegram.press(own, own.button("Звіт PDF"))
	if file := b.telegram.wait(t, owner, "Звіт у PDF"); file.button(button) != "" {
		t.Error("the owner is offered his own support")
	}
}

func TestQueueOrder(t *testing.T) {
	database := testDatabase(t)
	ctx := t.Context()
	request := func(chat int64, host string, priority int) int64 {
		t.Helper()
		if chat != 0 {
			if _, err := database.Visit(ctx, chat, ""); err != nil {
				t.Fatal(err)
			}
		}
		site, err := database.Site(ctx, host, "https://"+host+"/")
		if err != nil {
			t.Fatal(err)
		}
		audit, err := database.Request(ctx, chat, site, 200, priority)
		if err != nil {
			t.Fatal(err)
		}
		return audit
	}
	planned := request(0, "planned.example.com", priorityPlanned)
	first := request(guest, "first.example.com", priorityGuest)
	second := request(guest, "second.example.com", priorityGuest)
	own := request(owner, "own.example.com", priorityOwner)
	run := 0
	begin := func(want int64) {
		t.Helper()
		next, err := database.NextAudit(ctx)
		if err != nil || next.ID != want || next.Status != store.Queued {
			t.Fatalf("next = %+v, %v; want audit %d", next, err, want)
		}
		if next.Run != "" {
			_, err = database.ContinueAudit(ctx, want)
		} else {
			run++
			_, err = database.StartAudit(ctx, want, fmt.Sprintf("00000000-0000-4000-8000-%012d", run))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if ahead, err := database.Ahead(ctx, second); err != nil || ahead != 2 {
		t.Fatalf("ahead = %d, %v", ahead, err)
	}
	begin(own)
	if line, err := database.Line(ctx, own); err != nil || !line.Asked || !line.New || !line.Any {
		t.Fatalf("line = %+v, %v", line, err)
	}
	if _, err := database.PauseAudit(ctx, own, 90*time.Second); err != nil {
		t.Fatal(err)
	}
	// Новий сайт власника йде першим лише раз: після паузи він чекає нарівні з усіма.
	begin(first)
	if _, err := database.PauseAudit(ctx, first, time.Minute); err != nil {
		t.Fatal(err)
	}
	begin(second)
	if line, err := database.Line(ctx, second); err != nil || line.New || !line.Any {
		t.Fatalf("line = %+v, %v", line, err)
	}
	if _, err := database.FinishAudit(ctx, second, store.Outcome{Status: store.Failed}, nil); err != nil {
		t.Fatal(err)
	}
	begin(own)
	if resumed, err := database.Audit(ctx, own); err != nil || resumed.Spent != 90*time.Second || resumed.Turn == nil {
		t.Fatalf("resumed = %+v, %v", resumed, err)
	}
	if _, err := database.FinishAudit(ctx, own, store.Outcome{Status: store.Failed}, nil); err != nil {
		t.Fatal(err)
	}
	begin(first)
	if _, err := database.FinishAudit(ctx, first, store.Outcome{Status: store.Failed}, nil); err != nil {
		t.Fatal(err)
	}
	begin(planned)
}

func waitUntil(t *testing.T, what string, ready func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ready(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("timed out: " + what)
		}
	}
}

func TestAuditSurvivesRestart(t *testing.T) {
	engine := &fakeEngine{hold: true, reports: []auditor.Report{report(90)}}
	b := start(t, engine, nil)
	b.claim(t)
	b.telegram.write(owner, "shop.example.com")
	b.telegram.wait(t, owner, "Сторінок: ")
	b.stop()
	engine.set(func() { engine.hold = false })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	again := New(testConfig(), b.app.pace, b.store, b.app.bot, engine, b.sites, func(context.Context) bool { return true })
	go func() { defer close(done); _ = again.Run(ctx) }()
	defer func() { cancel(); <-done }()
	b.telegram.wait(t, owner, "shop.example.com: 90 зі 100")
	if engine.count() != 1 {
		t.Fatalf("the audit started %d times", engine.count())
	}
}

// Після збою SEO Auditor лишає аудит у стані «триває», після перезапуску — «скасовано».
func TestAuditSurvivesEngineRestart(t *testing.T) {
	for _, state := range []string{auditor.StatusRunning, "canceled", "abandoned"} {
		engine := &fakeEngine{hold: true, reports: []auditor.Report{report(90)}}
		b := start(t, engine, nil)
		b.claim(t)
		b.telegram.write(owner, "shop.example.com")
		b.telegram.wait(t, owner, "Сторінок: ")
		engine.set(func() { engine.broken, engine.hold = state, false })
		b.telegram.wait(t, owner, "shop.example.com: 90 зі 100")
		engine.set(func() {
			if engine.resumed != 1 || len(engine.started) != 1 {
				t.Fatalf("%s: resumed %d times, started %d times", state, engine.resumed, len(engine.started))
			}
		})
		b.stop()
	}
}

// Повільний сайт: коли час вийшов, бот показує оцінку за вже відкритими сторінками й каже скільки їх.
func TestSlowSiteIsCut(t *testing.T) {
	partial := report(94)
	partial.Overview.PageLimit, partial.Overview.Partial = 2000, "Перевірено не весь сайт."
	engine := &fakeEngine{hold: true, reports: []auditor.Report{partial}}
	var late atomic.Bool
	b := start(t, engine, func(b *bench) {
		b.app.now = func() time.Time {
			if late.Load() {
				return time.Now().Add(2 * time.Hour)
			}
			return time.Now()
		}
	})
	b.claim(t)
	b.telegram.write(owner, "shop.example.com")
	b.telegram.wait(t, owner, "Сторінок: ")
	late.Store(true)
	result := b.telegram.wait(t, owner, "shop.example.com: 94 зі 100")
	if text := strings.ReplaceAll(result.Text, "\u00a0", " "); !strings.Contains(text, "відкрито 40 сторінок") || strings.Contains(text, "2 000") {
		t.Fatalf("the result does not say how much was checked: %s", text)
	}
}

func TestBlockedChatIsForgotten(t *testing.T) {
	engine := &fakeEngine{hold: true, reports: []auditor.Report{report(90)}}
	b := start(t, engine, nil)
	b.claim(t)
	b.telegram.write(owner, "shop.example.com")
	b.telegram.wait(t, owner, "Сторінок: ")
	b.telegram.mu.Lock()
	b.telegram.refuse = func(method string, chat int64) (int, string) {
		if chat == owner {
			return 403, "Forbidden: bot was blocked by the user"
		}
		return 0, ""
	}
	b.telegram.mu.Unlock()
	engine.set(func() { engine.hold = false })
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		stats, err := b.store.Stats(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if stats.People == 0 && stats.Waiting == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("stats = %+v", stats)
		}
	}
}

func TestUnavailableAuditorDoesNotLoseRequests(t *testing.T) {
	engine := &fakeEngine{err: errors.New("connection refused"), reports: []auditor.Report{report(90)}}
	b := start(t, engine, nil)
	b.claim(t)
	b.telegram.write(owner, "shop.example.com")
	b.telegram.wait(t, owner, "у черзі")
	time.Sleep(150 * time.Millisecond)
	engine.set(func() { engine.err = nil })
	b.telegram.wait(t, owner, "shop.example.com: 90 зі 100")
}

func TestForgetRemovesEverything(t *testing.T) {
	engine := &fakeEngine{reports: []auditor.Report{report(90)}}
	b := start(t, engine, nil)
	b.claim(t)
	b.telegram.write(owner, "shop.example.com")
	result := b.telegram.wait(t, owner, "90 зі 100")
	b.telegram.press(result, result.button("Стежити за сайтом"))
	b.telegram.wait(t, owner, "Стежу за")
	b.telegram.write(owner, "/settings")
	settings := b.telegram.wait(t, owner, "Налаштування")
	b.telegram.press(settings, settings.button("Уночі: без звуку"))
	settings = b.telegram.wait(t, owner, "у будь-який час")
	b.telegram.press(settings, settings.button("Видалити мої дані"))
	question := b.telegram.wait(t, owner, "Повернути це не можна")
	b.telegram.press(question, question.button("Видалити"))
	b.telegram.wait(t, owner, "ваших даних тут більше немає")
	stats, err := b.store.Stats(t.Context())
	if err != nil || stats.Watched != 0 || stats.Active != 0 {
		t.Fatalf("stats = %+v, error = %v", stats, err)
	}
}

func TestGroupHearsOnlyCommands(t *testing.T) {
	engine := &fakeEngine{reports: []auditor.Report{report(90)}}
	b := start(t, engine, nil)
	b.claim(t)
	group := -owner // fakeTelegram пише в групу від людини з тим самим номером
	b.telegram.write(group, "shop.example.com подобається")
	b.telegram.write(group, "/check@other_bot shop.example.com")
	b.telegram.write(group, "/check@seo_auditor_bot shop.example.com")
	b.telegram.wait(t, group, "shop.example.com: 90 зі 100")
	if engine.count() != 1 {
		t.Fatalf("the group started %d audits", engine.count())
	}
	b.telegram.write(-guest, "/check shop.example.com")
	b.telegram.wait(t, -guest, "лише для запрошених")
}

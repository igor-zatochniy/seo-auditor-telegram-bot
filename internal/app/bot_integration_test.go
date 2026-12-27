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
)

const (
	owner = int64(501)
	guest = int64(502)
)

// fakeEngine — SEO Auditor, який за кілька кроків віддає заданий результат.
type fakeEngine struct {
	mu       sync.Mutex
	started  []string
	pages    []int
	canceled map[string]bool
	deleted  []string
	// broken — стан аудиту, який обірвав перезапуск SEO Auditor; resumed рахує продовження.
	broken  string
	resumed int
	steps   map[string]int
	// hold не дає аудиту завершитися, доки тест не дозволить.
	hold    bool
	err     error
	reports []auditor.Report
}

func (e *fakeEngine) Start(_ context.Context, address string, pages int, _ bool) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err != nil {
		return "", e.err
	}
	e.started, e.pages = append(e.started, address), append(e.pages, pages)
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", len(e.started)), nil
}

func (e *fakeEngine) Progress(_ context.Context, id string) (auditor.Progress, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.steps == nil {
		e.steps = map[string]int{}
	}
	e.steps[id]++
	// Як і справжній SEO Auditor, під час обходу рахує сторінки в Counts, а не в Run.
	run := auditor.Run{ID: id, Status: auditor.StatusRunning, Total: 40}
	done := min(40, e.steps[id]*7)
	if e.canceled[id] {
		run.Status = "canceled"
	} else if !e.hold && e.steps[id] > 6 {
		run.Status = "completed"
	}
	if e.broken != "" {
		run.Status, run.Resumable = e.broken, true
	}
	return auditor.Progress{Run: run, Counts: map[string]int{"completed": done}, Remaining: 40 - done}, nil
}

func (e *fakeEngine) Resume(context.Context, string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.broken = ""
	e.resumed++
	return nil
}

func (e *fakeEngine) Report(_ context.Context, id string) (*auditor.Report, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var number int
	_, _ = fmt.Sscanf(id[len(id)-12:], "%d", &number)
	report := e.reports[min(number, len(e.reports))-1]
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
	b.telegram.press(again, again.button("Звіт файлом"))
	if file := b.telegram.wait(t, owner, "Повний звіт"); !strings.HasPrefix(file.File, "shop.example.com ") || string(file.Content) != "<html>report</html>" {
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
	b.telegram.wait(t, guest, "лише для запрошених")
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
	b.telegram.wait(t, owner, "site_footer: 1 / 0")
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
	b.telegram.wait(t, guest, "На добу можна зробити 3 перевірки")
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
	if text := strings.ReplaceAll(result.Text, "\u00a0", " "); !strings.Contains(text, "встиг відкрити 40 сторінок") || strings.Contains(text, "2 000") {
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

package app

import (
	"encoding/json"
	"html"
	"strings"
	"testing"
	"time"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/auditor"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/cards"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/plan"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/store"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/telegram"
)

func at(text string) time.Time {
	parsed, err := time.ParseInLocation("2006-01-02 15:04", text, kyiv)
	if err != nil {
		panic(err)
	}
	return parsed
}

func TestNextMonday(t *testing.T) {
	for now, want := range map[string]string{
		"2026-12-27 12:00": "2026-12-28 07:05", // неділя
		"2026-12-28 06:00": "2026-12-28 07:05",
		"2026-12-28 07:05": "2027-01-04 07:05",
		"2026-12-30 23:59": "2027-01-04 07:05",
		"2027-03-27 10:00": "2027-03-29 07:05", // між ними перехід на літній час
	} {
		if got := nextMonday(at(now), 65); !got.Equal(at(want)) {
			t.Errorf("nextMonday(%s) = %s, want %s", now, got.In(kyiv), want)
		}
	}
}

func TestTimeWords(t *testing.T) {
	for duration, want := range map[time.Duration]string{0: "1 хвилину", 26 * time.Minute: "26 хвилин", 2 * time.Hour: "2 години", 50 * time.Hour: "2 дні"} {
		if got := strings.ReplaceAll(lasted(duration), "\u00a0", " "); got != want {
			t.Errorf("lasted(%s) = %q", duration, got)
		}
	}
	if !night(at("2026-12-27 23:10")) || !night(at("2026-12-27 06:59")) || night(at("2026-12-27 07:00")) {
		t.Error("night hours are wrong")
	}
	if got := moment(at("2026-12-26 23:50"), at("2026-12-27 00:10")); got != "26 грудня, 23:50" {
		t.Errorf("moment = %q", got)
	}
}

// Повільний сайт не має виглядати як завислий бот: сторінки рахуються під час обходу.
func TestProgressText(t *testing.T) {
	var progress auditor.Progress
	raw := `{"run":{"status":"running","total":610,"successful":0,"failed":0},"counts":{"completed":478,"failed":2,"pending":120,"running":10},
		"remaining":1520,"remaining_seconds":3800,"throttled_host":"site.ua"}`
	if err := json.Unmarshal([]byte(raw), &progress); err != nil {
		t.Fatal(err)
	}
	show := func(left time.Duration) string {
		return strings.ReplaceAll(progressText("site.ua", progress, 2000, left), "\u00a0", " ")
	}
	if text := show(20 * time.Minute); !strings.Contains(text, "480 із 2 000") || !strings.Contains(text, "За 20 хвилин покажу оцінку") {
		t.Errorf("a slow site: %s", text)
	}
	if text := show(2 * time.Hour); !strings.Contains(text, "близько 63 хвилин") || !strings.Contains(text, "йду повільніше") {
		t.Errorf("a site with a limit: %s", text)
	}
	progress.Counts = nil
	if text := show(time.Hour); !strings.Contains(text, "просить зачекати") {
		t.Errorf("the first pause: %s", text)
	}
}

func TestLongTextsFitTelegram(t *testing.T) {
	fix := plan.Fix{Act: strings.Repeat("дія ", 20), Why: strings.Repeat("чому <це> ", 90), Fix: strings.Repeat("як ", 400), Want: "добре"}
	visible := func(text string) int {
		return len([]rune(html.UnescapeString(strings.NewReplacer("<b>", "", "</b>", "").Replace(text))))
	}
	if text := fixText(&fix); visible(text) > telegram.CaptionLimit || strings.Count(text, "<b>") != 2 || strings.Count(text, "</b>") != 2 {
		t.Errorf("caption has %d characters: %s", visible(text), text)
	}
	for i := range 40 {
		fix.Rows = append(fix.Rows, auditor.Row{URL: "https://example.com/" + strings.Repeat("a", 300) + string(rune('a'+i%26))})
	}
	if text := taskText(&fix, "example.com"); visible(text) > 4096 {
		t.Errorf("task has %d characters", visible(text))
	}
}

func TestDemoScreens(t *testing.T) {
	a := &App{now: time.Now, name: "example_bot"}
	shown := demoView()
	score, err := a.scoreScreen(shown)
	if err != nil || len(score.Keyboard) != 1 {
		t.Fatalf("score keyboard = %+v, error = %v", score.Keyboard, err)
	}
	for i := range shown.result.Starters {
		screen, err := a.fixScreen(shown, i)
		if err != nil || screen.Photo == nil {
			t.Fatalf("fix %d: %v", i, err)
		}
		if len([]rune(screen.Text)) > telegram.CaptionLimit {
			t.Errorf("fix %d caption is too long", i)
		}
	}
	if _, err := a.fixScreen(shown, 99); err == nil {
		t.Error("a missing fix was shown")
	}
	if got := shown.result.Legend; got.High+got.Medium+got.Low+got.Good != shown.result.Pages {
		t.Errorf("legend %+v does not match %d pages", got, shown.result.Pages)
	}
}

func TestBuckets(t *testing.T) {
	now := at("2026-12-27 12:00")
	got := buckets([]store.Mark{{At: now.Add(-25 * time.Hour), State: "down"}, {At: now.Add(-23 * time.Hour), State: "up"}, {At: now.Add(-time.Hour), State: "down"}, {At: now.Add(-50 * time.Minute), State: "up"}, {At: now, State: "blocked"}}, now, 4)
	if want := []int{cards.BeatUp, cards.BeatNone, cards.BeatNone, cards.BeatDown}; got[0] != want[0] || got[1] != want[1] || got[2] != want[2] || got[3] != want[3] {
		t.Errorf("buckets = %v, want %v", got, want)
	}
}

func TestCompare(t *testing.T) {
	score := func(value float64) *float64 { return &value }
	old := &plan.Result{Score: score(80), Pages: 100, Fixes: []plan.Fix{{ID: "a", Priority: "high"}, {ID: "b", Priority: "medium"}, {ID: "c", Priority: "low", Group: plan.Small}}}
	same := *old
	if compare(old, &same, false) != nil {
		t.Error("the same result was announced")
	}
	better := &plan.Result{Score: score(90), Pages: 100, Fixes: []plan.Fix{{ID: "b", Priority: "medium"}}}
	if got := compare(old, better, false); got == nil || len(got.closed) != 1 || got.title() != "Закрито 1 правку" {
		t.Errorf("better = %+v", got)
	}
	smaller := &plan.Result{Score: score(90), Pages: 20}
	if compare(old, smaller, false) != nil {
		t.Error("fixes were closed although most pages were not checked")
	}
	minor := &plan.Result{Score: score(79), Pages: 100, Fixes: append([]plan.Fix{{ID: "d", Priority: "medium"}}, old.Fixes...)}
	if compare(old, minor, false) != nil {
		t.Error("a minor problem was announced")
	}
	worse := &plan.Result{Score: score(70), Pages: 100, Fixes: append([]plan.Fix{{ID: "gone", Key: "gone", Group: plan.Fresh, Priority: "high", Count: 2}}, old.Fixes...)}
	if got := compare(old, worse, true); got == nil || got.title() != "2 сторінки перестали відкриватися" {
		t.Errorf("worse = %+v", got)
	}
}

func TestLabel(t *testing.T) {
	for raw, want := range map[string]string{"site_footer": "site_footer", "": "", "a b": "", "<b>": "", strings.Repeat("a", 33): ""} {
		if got := label(raw); got != want {
			t.Errorf("label(%q) = %q", raw, got)
		}
	}
}

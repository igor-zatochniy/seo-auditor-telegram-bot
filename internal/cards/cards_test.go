package cards

import (
	"bytes"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/auditor"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/plan"
)

// check перевіряє розмір картки. З CARDS_OUT картки ще й зберігаються, щоб подивитися на них очима.
func check(t *testing.T, name string, raw []byte, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	picture, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	// Telegram відмовляється від фото, у яких сторони відрізняються більш ніж у 20 разів або разом довші за 10 000.
	if picture.Width != int(cardWidth*scale) || picture.Height < 500 || picture.Height > 3000 {
		t.Errorf("%s: %d×%d", name, picture.Width, picture.Height)
	}
	if out := os.Getenv("CARDS_OUT"); out != "" {
		if err := os.WriteFile(filepath.Join(out, name+".png"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func number(value int) *int { return &value }

func TestScoreCards(t *testing.T) {
	head := Head{Site: "example.com", Date: "27 грудня", Bot: "@example_bot"}
	many := make([]plan.Tile, 260)
	for i := range many {
		many[i] = plan.Tile{Tone: []string{plan.ToneGood, plan.ToneLow, plan.ToneMedium, plan.ToneHigh}[i%4], Share: float64(i%3) / 2}
	}
	for name, card := range map[string]Score{
		"score":         {Head: head, Now: number(71), After: 96, Note: "після 4 правок", Tiles: many[:102], Legend: plan.Legend{High: 9, Medium: 11, Low: 5, Good: 77}, Pages: "102 сторінки"},
		"score-was":     {Head: head, Now: number(100), Was: number(98), Note: "сайт у порядку", Tiles: many[:1], Legend: plan.Legend{Good: 1}, Pages: "1 сторінка"},
		"score-large":   {Head: Head{Site: "дуже-довга-назва-сайту-яка-не-вміщується.example.com.ua", Date: "27 грудня", Bot: "@example_bot"}, Now: number(8), After: 100, Note: "після 21 правки", Tiles: many, Legend: plan.Legend{High: 12345, Medium: 23456, Low: 3456, Good: 98765}, Pages: "138 022 сторінки"},
		"score-nothing": {Head: head, Note: "сторінки закриті від Google", Pages: "12 сторінок"},
	} {
		raw, err := card.PNG()
		check(t, name, raw, err)
	}
	raw, err := Start{Head: Head{Bot: "@example_bot"}, Tiles: many[:102]}.PNG()
	check(t, "start", raw, err)
}

func TestFixCards(t *testing.T) {
	const origin = "https://example.com"
	long := origin + "/" + strings.Repeat("duzhe-dovga-adresa-", 12)
	rows := []auditor.Row{{URL: long, HTTP: "404", Found: "Власних слів: 1234567890123"}, {URL: origin + "/b", Found: "Без числа"}}
	for name, fix := range map[string]plan.Fix{
		"route": {Key: "broken_links", Act: "Прибрати посилання на 3 неіснуючі сторінки", Points: 14, Pages: 96, Once: "template",
			Route: &auditor.Route{Now: []auditor.Step{{Text: "96 сторінок"}, {Text: long, Code: "301"}, {Text: "https://other.example.org/", Code: "404", Bad: true}}, Want: []auditor.Step{{Text: "робоча сторінка", Code: "200"}}, Note: strings.Repeat("Довге пояснення. ", 30)}},
		"title": {Key: "title_wide", Act: strings.Repeat("Скоротити дуже довгий заголовок ", 12), Points: 0.02, Pages: 1, Group: plan.Fresh, Fresh: 1,
			Snippet: &auditor.Snippet{Field: "title", URL: long, Shown: "⭐ Лампа ✔️ купити ", Cut: "в Києві", Description: strings.Repeat("опис ", 80), Width: 900, Limit: 580}},
		"description": {Key: "description_missing", Act: "Додати опис", Pages: 3, Snippet: &auditor.Snippet{Field: "description", URL: origin, Title: "Лампа"}},
		"no-title":    {Key: "title_missing", Act: "Додати title", Pages: 3, Snippet: &auditor.Snippet{Field: "title", URL: origin}},
		"other-letters": {Key: "title_wide", Act: "Скоротити title", Pages: 3, Want: "до 580 px", Rows: rows,
			Snippet: &auditor.Snippet{Field: "title", URL: origin, Shown: "東京タワーの営業時間", Cut: "とチケット"}},
		"numbers": {Key: "thin_content", Act: "Доповнити сторінки текстом", Pages: 9, Rows: rows},
		"pair":    {Key: "canonical_conflict", Act: "Виправити canonical", Pages: 9, Now: strings.Repeat("https://example.com/", 40), Want: "canonical на себе"},
		"empty":   {Key: "other", Act: "Перевірити", Count: 1},
	} {
		raw, err := Fix{Head: Head{Site: "example.com", Date: "27 грудня", Bot: "@example_bot"}, Fix: fix, Position: 1, Total: 12, Origin: origin}.PNG()
		check(t, "fix-"+name, raw, err)
	}
}

func TestWatchCards(t *testing.T) {
	head := Head{Site: "example.com", Date: "14:43", Bot: "@example_bot"}
	beats := make([]int, 72)
	for i := range beats {
		beats[i] = []int{BeatNone, BeatUp, BeatDown}[i%3]
	}
	raw, err := Pulse{Head: head, Title: "Не відкривається", Text: "Сервер відповідає 503 із 14:32. Перевірив двічі.", Beats: beats, Bad: true}.PNG()
	check(t, "pulse", raw, err)
	raw, err = Pulse{Head: head, Title: "Знову працює", Text: "Не відкривався 26 хвилин."}.PNG()
	check(t, "pulse-empty", raw, err)
	raw, err = Change{Head: head, Now: number(94), Was: number(95), Title: "14 сторінок перестали відкриватися", Bad: true, More: 10, Rows: []Row{{Text: "/product/lamp", Code: "404"}, {Text: "Нова проблема", Bad: true}}}.PNG()
	check(t, "change-bad", raw, err)
	raw, err = Change{Head: head, Now: number(96), Was: number(82), Title: "Закрито 2 правки", Rows: []Row{{Text: "Почистити sitemap", Done: true}, {Text: strings.Repeat("Довга правка ", 20), Done: true}}}.PNG()
	check(t, "change-good", raw, err)
	list := Sites{Head: head}
	for range 8 {
		list.Sites = append(list.Sites, Site{Name: "example.com", Text: "весь сайт перевірено 21 грудня", Score: number(100), Delta: -12, Beats: beats[:48], Bad: true})
	}
	raw, err = list.PNG()
	check(t, "sites", raw, err)
}

func TestTextFitsCard(t *testing.T) {
	fonts, err := loadTypefaces()
	if err != nil {
		t.Fatal(err)
	}
	style := textStyle{fonts.regular, 14}
	for _, text := range []string{"Звичайний текст із кількох слів, який переноситься", strings.Repeat("безпробілів", 20), "  зайві   пробіли  ", ""} {
		lines := style.wrap([]span{{text, ink}}, 120, 3)
		if len(lines) > 3 {
			t.Errorf("%q takes %d lines", text, len(lines))
		}
		for _, row := range lines {
			if width := style.width(row.text()); width > 121 {
				t.Errorf("line %q is %.0f wide", row.text(), width)
			}
		}
	}
	if text, ok := clean(fonts.regular, "⭐ Чай ✔️ пуер 🍵"); text != "Чай пуер" || !ok {
		t.Errorf("clean = %q, %v", text, ok)
	}
	if _, ok := clean(fonts.regular, "東京タワー"); ok {
		t.Error("unreadable text was accepted")
	}
}

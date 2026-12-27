package app

import (
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/auditor"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/plan"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/store"
)

// demoTiles — карта вигаданого сайту для першого екрана й прикладу.
func demoTiles() []plan.Tile {
	const pattern = "gggggggggggmggggg" +
		"ggmmggggggggggglg" +
		"ghhmggggglggggggg" +
		"ghhhmggggggggmmgg" +
		"gghmmggggggggmhgg" +
		"gggglggggggggggmg"
	tones := map[rune]string{'g': plan.ToneGood, 'l': plan.ToneLow, 'm': plan.ToneMedium, 'h': plan.ToneHigh}
	tiles := make([]plan.Tile, 0, len(pattern))
	for _, char := range pattern {
		tiles = append(tiles, plan.Tile{Tone: tones[char]})
	}
	return tiles
}

// demoView — готовий результат вигаданого магазину: людина бачить, що отримає, ще до своєї перевірки.
func demoView() *view {
	const origin = "https://example.com"
	score, after := 71.0, 96.0
	result := &plan.Result{Label: "example.com", Origin: origin, Score: &score, After: &after, Pages: 102, Starters: 4, Tiles: demoTiles()}
	for _, tile := range result.Tiles {
		switch tile.Tone {
		case plan.ToneHigh:
			result.Legend.High++
		case plan.ToneMedium:
			result.Legend.Medium++
		case plan.ToneLow:
			result.Legend.Low++
		default:
			result.Legend.Good++
		}
	}
	sale := origin + "/sale/winter"
	result.Fixes = []plan.Fix{
		{ID: "broken_links", Key: "broken_links", Group: plan.Hot, Priority: "high", Title: "Биті посилання", Act: "Прибрати посилання на 3 неіснуючі сторінки",
			Why:  "Відвідувач натискає посилання й бачить помилку, а бот марно витрачає обхід.",
			Fix:  "Замініть посилання на робочі адреси або приберіть їх. Якщо сторінка переїхала, поставте зі старої адреси редирект 301.",
			Want: "посилання на робочу адресу → 200", Count: 3, Pages: 96, Points: 14, Once: "template",
			Rows:  []auditor.Row{{URL: sale, HTTP: "404"}, {URL: origin + "/delivery-2024", HTTP: "404"}, {URL: origin + "/brand/lumo", HTTP: "404"}},
			Route: &auditor.Route{Now: []auditor.Step{{Text: "96 сторінок"}, {Text: sale, Code: "404", Bad: true}}, Want: []auditor.Step{{Text: "96 сторінок"}, {Text: "робоча сторінка", Code: "200"}}}},
		{ID: "noindex", Key: "noindex", Group: plan.Hot, Priority: "high", Title: "Сторінки закриті від Google", Act: "Відкрити для Google 6 сторінок",
			Why: "Заборона noindex повністю прибирає сторінку з пошуку.", Fix: "Приберіть noindex із цих сторінок у налаштуваннях сайту або в шаблоні.",
			Now: `<meta name="robots" content="noindex">`, Want: "без noindex", Count: 6, Pages: 6, Points: 5.5,
			Rows: []auditor.Row{{URL: origin + "/catalog/lamps", HTTP: "200"}, {URL: origin + "/catalog/tables", HTTP: "200"}}},
		{ID: "title_wide", Key: "title_wide", Group: plan.Best, Priority: "medium", Title: "Title не вміщується", Act: "Скоротити кінець title у шаблоні",
			Why: "Кінець заголовка, ймовірно, не поміститься у видачі.", Fix: "Шаблон дописує однаковий кінець на багатьох сторінках. Скоротіть його або приберіть: тоді ці сторінки не доведеться правити вручну.",
			Want: "до 580 px, головне на початку", Count: 58, Pages: 58, Points: 3.4, Once: "template",
			Rows: []auditor.Row{{URL: origin + "/catalog/lamps/nord-30", HTTP: "200"}},
			Snippet: &auditor.Snippet{Field: "title", URL: origin + "/catalog/lamps/nord-30", Shown: "Настільна лампа Nord 30 біла купити в Києві, ціна, фото, від", Cut: "гуки | Інтернет-магазин Example",
				Description: "Лампа Nord 30 з теплим світлом і регулюванням яскравості. Доставка по Україні за 1–2 дні.", Width: 846, Limit: 580, Template: true}},
		{ID: "thin_content", Key: "thin_content", Group: plan.Best, Priority: "medium", Title: "Мало тексту", Act: "Доповнити сторінки текстом",
			Why: "На сторінці замало власного тексту, щоб відповісти на запит.", Fix: "Допишіть те, що шукає людина: для чого річ, чим відрізняється, як вибрати, скільки коштує доставка.",
			Want: "від 100 власних слів", Count: 9, Pages: 9, Points: 2.1,
			Rows: []auditor.Row{{URL: origin + "/catalog/lamps", Found: "Власних слів: 12"}, {URL: origin + "/catalog/shelves", Found: "Власних слів: 27"}, {URL: origin + "/about", Found: "Власних слів: 41"}, {URL: origin + "/catalog/chairs", Found: "Власних слів: 58"}}},
	}
	return &view{audit: &store.Audit{Site: store.Site{Host: "example.com", URL: origin + "/"}, Status: store.Done}, result: result}
}

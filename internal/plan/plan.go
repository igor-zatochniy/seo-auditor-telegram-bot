package plan

import (
	"cmp"
	"math"
	"slices"
	"strings"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/auditor"
)

// Групи правок у тому порядку, в якому їх варто робити.
const (
	Fresh  = "fresh"  // з'явилося після попереднього аудиту
	Hot    = "hot"    // серйозне: сторінку не бачить Google або відвідувач чи втрачено багато балів
	Spot   = "spot"   // важливі помилки на окремих сторінках
	Best   = "best"   // покращення, які разом дають 90% решти балів
	Small  = "small"  // дрібниці
	Review = "review" // може бути свідомим рішенням
)

var rank = map[string]int{"critical": 0, "high": 1, "medium": 2, "low": 3}

// Fix — одна правка: усі знахідки однієї перевірки разом.
type Fix struct {
	ID       string           `json:"id"`
	Key      string           `json:"key"`
	Group    string           `json:"group"`
	Priority string           `json:"priority"`
	Title    string           `json:"title"`
	Act      string           `json:"act"`
	Why      string           `json:"why"`
	Fix      string           `json:"fix"`
	Now      string           `json:"now,omitempty"`
	Want     string           `json:"want"`
	Count    int              `json:"count"`
	Pages    int              `json:"pages"`
	Points   float64          `json:"points"`
	Once     string           `json:"once,omitempty"`
	Fresh    int              `json:"fresh,omitempty"`
	Kinds    map[string]int   `json:"kinds,omitempty"`
	Rows     []auditor.Row    `json:"rows,omitempty"`
	Route    *auditor.Route   `json:"route,omitempty"`
	Snippet  *auditor.Snippet `json:"snippet,omitempty"`
	// Light — стоїть серед серйозного, але сама не робить увесь сайт проблемним: одна бита адреса.
	Light bool `json:"light,omitempty"`

	ids     []string
	targets []int64
	share   float64
	site    bool
	hidden  bool
}

// Result — усе, що бот пам'ятає про аудит: оцінка, порядок правок і карта сторінок.
type Result struct {
	Label  string `json:"label"`
	Origin string `json:"origin"`
	// Score — оцінка зараз, After — після правок, з яких варто почати; nil, якщо оцінити нічого.
	Score *float64 `json:"score"`
	After *float64 `json:"after,omitempty"`
	Pages int      `json:"pages"`
	// Fixes — правки в порядку виконання; перші Starters із них дають майже всі бали.
	Fixes    []Fix  `json:"fixes"`
	Starters int    `json:"starters"`
	Reviews  []Fix  `json:"reviews,omitempty"`
	Tiles    []Tile `json:"tiles,omitempty"`
	Legend   Legend `json:"legend"`
	// PageLimit — перевірка зупинилася на ліміті сторінок, далі сайт не дивилися.
	PageLimit int  `json:"page_limit,omitempty"`
	Partial   bool `json:"partial,omitempty"`
	// Cut — бот зупинив обхід, бо сайт віддавав сторінки надто повільно.
	Cut       bool            `json:"cut,omitempty"`
	Notice    *auditor.Notice `json:"notice,omitempty"`
	NotOpened int             `json:"not_opened,omitempty"`
}

func total(fixes []Fix) float64 {
	sum := 0.0
	for _, fix := range fixes {
		sum += fix.Points
	}
	return sum
}

func serious(fix Fix) bool { return fix.Priority == "critical" || fix.Priority == "high" }

// keyPages — скільки серед сторінок правки ключових: головна, категорії, послуги.
func keyPages(fix Fix) int {
	pages := 0
	for _, count := range fix.Kinds {
		pages += count
	}
	return pages
}

// urgent — Google не покаже категорію, послугу або головну: з цього починають.
func urgent(fix Fix) bool { return fix.hidden && keyPages(fix) > 0 }

// deadEnds — відвідувач або Google потрапляє на помилку замість сторінки.
var deadEnds = []string{"broken_links", "http_4xx", "traffic_loss"}

// blocks — сторінку не бачить Google або відвідувач, хай навіть вона одна.
func blocks(fix Fix) bool {
	return serious(fix) && (fix.hidden || slices.Contains(deadEnds, fix.Key) || fix.Key == "redirect_chain" && fix.Priority == "critical")
}

// heavy — серйозна правка масова, дорога, на ключовій сторінці або ховає сторінки від Google.
func heavy(fix Fix) bool {
	return serious(fix) && (fix.Count >= 10 || fix.Pages >= 10 || fix.Points >= 2 || keyPages(fix) > 0 || fix.hidden && fix.Pages >= 3)
}

func hot(fix Fix) bool { return blocks(fix) || heavy(fix) || fix.Points >= 2 }

// minor — на Google і покупця не впливає, тому завжди стоїть серед дрібниць.
func minor(fix Fix) bool { return fix.Key == "security_headers" }

// merge зводить рівні однієї перевірки в одну правку: виконавцеві байдуже, що звіт рахує їх окремо.
func merge(issues []auditor.Issue) []Fix {
	at := map[string]int{}
	var fixes []Fix
	for _, issue := range issues {
		id := issue.Key
		if issue.Review {
			id += "-review"
		}
		next := Fix{ID: id, Key: issue.Key, Priority: issue.Priority, Title: issue.Title, Act: issue.Act, Why: issue.Why, Fix: issue.Fix, Now: issue.Now, Want: issue.Want,
			Count: issue.Count, Pages: issue.Pages, Points: issue.Points, Once: issue.Once, Rows: issue.Rows, Route: issue.Route, Snippet: issue.Snippet, Kinds: issue.Kinds,
			ids: []string{issue.ID}, targets: issue.Targets, share: issue.Share, site: issue.Site, hidden: issue.Hidden}
		if issue.Review {
			next.Group = Review
		}
		i, seen := at[id]
		if !seen {
			at[id] = len(fixes)
			fixes = append(fixes, next)
			continue
		}
		same := fixes[i]
		first, second := same, next
		if rank[next.Priority] < rank[same.Priority] {
			first, second = next, same
		}
		joined := first
		joined.ids = append(slices.Clone(same.ids), issue.ID)
		joined.Count, joined.Points, joined.share = first.Count+second.Count, first.Points+second.Points, min(1, first.share+second.share)
		joined.targets = slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(first.targets), second.targets...))))
		if len(joined.targets) > 0 {
			joined.Pages = max(len(joined.targets), first.Pages, second.Pages)
		} else {
			joined.Pages = first.Pages + second.Pages
		}
		joined.Rows = append(slices.Clone(first.Rows), second.Rows...)
		joined.Rows = joined.Rows[:min(len(joined.Rows), 50)]
		joined.Once, joined.site, joined.hidden = cmp.Or(first.Once, second.Once), first.site || second.site, first.hidden || second.hidden
		joined.Kinds = nil
		for _, kinds := range []map[string]int{first.Kinds, second.Kinds} {
			for kind, count := range kinds {
				if joined.Kinds == nil {
					joined.Kinds = map[string]int{}
				}
				joined.Kinds[kind] += count
			}
		}
		fixes[i] = joined
	}
	slices.SortStableFunc(fixes, func(a, b Fix) int { return cmp.Compare(b.Points, a.Points) })
	return fixes
}

// goneFix — зниклі сторінки: їх видно в кількох перевірках, але причина одна, тому й правка одна.
func goneFix(gone *auditor.Gone, owners []Fix) Fix {
	n, one := gone.Count, gone.Count == 1
	pick := func(yes, no string) string {
		if one {
			return yes
		}
		return no
	}
	var codes []string
	for _, row := range gone.Rows {
		if row.HTTP != "" && !slices.Contains(codes, row.HTTP) {
			codes = append(codes, row.HTTP)
		}
	}
	from := "Google"
	switch {
	case gone.Linked > 0 && gone.Sitemap:
		from = "посилання і sitemap.xml"
	case gone.Linked > 0:
		from = "посилання на сайті"
	case gone.Sitemap:
		from = "sitemap.xml"
	}
	why := "Минулого разу " + pick("вона відкривалася, а тепер відповідає ", "вони відкривалися, а тепер відповідають ") + cmp.Or(strings.Join(codes, ", "), "помилкою") + "."
	switch {
	case gone.Sitemap && gone.Linked > 0:
		why += pick(" Вона є в sitemap, і на неї ведуть посилання.", " Вони є в sitemap, і на них ведуть посилання.")
	case gone.Sitemap:
		why += pick(" Вона є в sitemap.", " Вони є в sitemap.")
	case gone.Linked > 0:
		why += pick(" На неї ведуть посилання.", " На них ведуть посилання.")
	}
	fix := Fix{ID: "gone", Key: "gone", Group: Fresh, Priority: "high", Title: "Сторінки перестали відкриватися",
		Act: "Повернути " + Count(n, "сторінку", "сторінки", "сторінок") + " або поставити 301", Why: why,
		Fix:  "Якщо сторінка зникла випадково, поверніть її. Якщо назавжди, поставте редирект 301 на найближчу за змістом, а стару адресу приберіть із посилань і sitemap.",
		Want: "HTTP 200 або 301 на сторінку про те саме", Count: n, Pages: n, Points: total(owners), Fresh: n, Rows: gone.Rows}
	for _, owner := range owners {
		fix.ids = append(fix.ids, owner.ids...)
	}
	for _, row := range gone.Rows {
		if row.Page != 0 {
			fix.targets = append(fix.targets, row.Page)
		}
	}
	if len(gone.Rows) > 0 {
		first := gone.Rows[0]
		fix.Route = &auditor.Route{Now: []auditor.Step{{Text: from}, {Text: first.URL, Code: first.HTTP, Bad: true}}, Want: []auditor.Step{{Text: from}, {Text: first.URL, Code: "200"}}}
	}
	return fix
}

// storedRows — скільки прикладів адрес лишаємо на одну правку; решта є у файлі звіту.
const storedRows = 20

// Build складає план. since передаємо лише тоді, коли людина бачила попередній аудит.
func Build(overview *auditor.Overview, since *auditor.Since) Result {
	result := Result{Label: overview.Label, Origin: overview.Origin, Score: overview.Score, Pages: overview.Checked,
		PageLimit: overview.PageLimit, Partial: overview.Partial != "", Notice: overview.Notice}
	if overview.NotChecked != nil {
		result.NotOpened = overview.NotChecked.Count
	}
	items := merge(overview.Issues)
	groups := map[string][]Fix{}
	var soft, last, owners []Fix
	gained, all := 0.0, 0.0 // бали покращень: тих, що вже серед перших правок, і всіх
	for _, item := range items {
		lost := false
		if since != nil {
			for _, id := range item.ids {
				item.Fresh += since.Fresh[id]
				lost = lost || since.Gone != nil && slices.Contains(since.Gone.Issues, id)
			}
		}
		switch {
		case item.Group == Review:
			groups[Review] = append(groups[Review], item)
		case lost:
			owners = append(owners, item)
		case item.Fresh > 0:
			groups[Fresh] = append(groups[Fresh], item)
		case minor(item):
			last = append(last, item)
		case hot(item):
			item.Light = !heavy(item)
			groups[Hot] = append(groups[Hot], item)
			if !serious(item) {
				gained, all = gained+item.Points, all+item.Points
			}
		case serious(item):
			groups[Spot] = append(groups[Spot], item)
		default:
			soft, all = append(soft, item), all+item.Points
		}
	}
	if len(owners) > 0 {
		groups[Fresh] = append([]Fix{goneFix(since.Gone, owners)}, groups[Fresh]...)
	}
	slices.SortStableFunc(groups[Hot], func(a, b Fix) int {
		first := func(fix Fix) int {
			switch {
			case urgent(fix):
				return 0
			case blocks(fix):
				return 1
			}
			return 2
		}
		return cmp.Compare(first(a), first(b))
	})
	// Покращення разом дають 90% решти балів, далі починаються дрібниці.
	for _, item := range soft {
		if gained < all*0.9 && item.Points >= 0.1 {
			groups[Best] = append(groups[Best], item)
			gained += item.Points
		} else {
			groups[Small] = append(groups[Small], item)
		}
	}
	groups[Small] = append(groups[Small], last...)
	for _, name := range []string{Fresh, Hot, Spot, Best, Small} {
		for _, item := range groups[name] {
			item.Group = name
			result.Fixes = append(result.Fixes, item)
		}
	}
	result.Reviews = groups[Review]
	result.Starters = len(groups[Fresh]) + len(groups[Hot]) + len(groups[Spot]) + len(groups[Best])
	result.Tiles, result.Legend = tiles(overview.Sections, append(slices.Clone(result.Fixes), result.Reviews...))
	for _, list := range [][]Fix{result.Fixes, result.Reviews} {
		for i := range list {
			list[i].Rows = list[i].Rows[:min(len(list[i].Rows), storedRows)]
		}
	}
	if result.Score != nil {
		// Та сама формула, що й у програмі: 100 мінус втрати за тим, що лишилося.
		after := math.Max(0, 100-total(result.Fixes[result.Starters:]))
		result.After = &after
	}
	return result
}

// Limited — обхід справді дійшов до ліміту сторінок, а не зупинився раніше з іншої причини.
func (r *Result) Limited() bool {
	return r.PageLimit > 0 && r.Pages*10 >= r.PageLimit*9
}

// Healthy — сайт у порядку: серйозного немає, а решта майже не впливає на оцінку.
func (r *Result) Healthy() bool {
	if r.Score == nil || *r.Score < 90 || r.Partial {
		return false
	}
	for _, fix := range r.Fixes {
		if fix.Group == Hot && !fix.Light || fix.Group == Fresh || fix.Points >= 3 {
			return false
		}
	}
	return true
}

// Where — де саме правка: одне місце для всього сайту чи сторінки.
func (f *Fix) Where() string {
	switch {
	case f.Key != "gone" && f.Fresh > 0 && f.Fresh < f.Count:
		return "нових " + Number(f.Fresh) + " із " + Number(f.Count)
	case f.Once == "template":
		return Pages(f.Pages) + ", шаблон"
	case f.Once == "setting":
		return "одна правка"
	case f.Pages > 0:
		return Pages(f.Pages) + f.kindWords()
	}
	return Count(f.Count, "адреса", "адреси", "адрес")
}

// kindWords: «1 сторінка, категорія» пояснює, чому правка стоїть вище за масові дрібниці.
func (f *Fix) kindWords() string {
	one := f.Pages == 1
	var words []string
	for _, kind := range []struct{ key, one, few, many string }{{"home", "головна", "головні", "головних"}, {"category", "категорія", "категорії", "категорій"}, {"service", "послуга", "послуги", "послуг"}} {
		switch count := f.Kinds[kind.key]; {
		case count == 0:
		case one || count == 1 && kind.key == "home":
			words = append(words, kind.one)
		default:
			words = append(words, Count(count, kind.one, kind.few, kind.many))
		}
	}
	if len(words) == 0 {
		return ""
	}
	text := words[0]
	if last := len(words) - 1; last > 0 {
		text = strings.Join(words[:last], ", ") + " і " + words[last]
	}
	if one {
		return ", " + text
	}
	return ", з них " + text
}

var (
	// Для битих адрес найкоротший доказ — сама адреса та її відповідь.
	byAddress   = []string{"gone", "http_5xx", "http_4xx", "broken_links", "broken_resources", "broken_external", "traffic_loss"}
	withAddress = []string{"sitemap_errors", "redirect_chain"}
)

// Found — доказ одним рядком: що перевірка побачила зараз.
func (f *Fix) Found() string {
	if f.Now != "" {
		return f.Now
	}
	if f.Key == "security_headers" {
		var missing []string
		for _, row := range f.Rows {
			if name, _, found := strings.Cut(strings.TrimPrefix(row.Found, "Немає "), " —"); found {
				missing = append(missing, name)
			}
		}
		return "Немає " + strings.Join(missing, ", ")
	}
	if len(f.Rows) == 0 {
		return ""
	}
	if f.Key == "ai_search_blocked" {
		var bots []string
		for _, row := range f.Rows {
			name, _, _ := strings.Cut(row.Found, ":")
			bots = append(bots, name)
		}
		return "Закрито для " + strings.Join(bots, ", ")
	}
	row := f.Rows[0]
	first, rest, _ := strings.Cut(row.Found, "\n")
	line := strings.TrimSpace(first)
	switch {
	case slices.Contains(byAddress, f.Key) && row.URL != "":
		address := row.URL
		if f.Key != "broken_external" {
			address = Path(row.URL)
		}
		return address + " → " + cmp.Or(row.HTTP, "не відповідає")
	case f.Key == "host_variants" && row.URL != "":
		if row.HTTP != "" {
			return row.URL + " → " + row.HTTP
		}
		second, _, _ := strings.Cut(rest, "\n")
		return row.URL + ": " + cmp.Or(strings.TrimSpace(second), "не відповідає")
	case slices.Contains(withAddress, f.Key) && row.URL != "" && line != "":
		return Path(row.URL) + ": " + lower(line)
	case line != "":
		return line
	case row.HTTP != "":
		return "HTTP " + row.HTTP
	}
	return ""
}

// Addresses — різні адреси з прикладів правки.
func (f *Fix) Addresses() []string {
	var addresses []string
	for _, row := range f.Rows {
		if row.URL != "" && !slices.Contains(addresses, row.URL) {
			addresses = append(addresses, row.URL)
		}
	}
	return addresses
}

// Task — завдання для виконавця: зрозуміле без бота, з прикладами адрес.
func (f *Fix) Task(label string) string {
	lines := []string{f.Act + ", " + label, "", f.Why, "", "Що зробити: " + f.Fix}
	if found := f.Found(); found != "" {
		lines = append(lines, "", "Зараз: "+found)
	}
	lines = append(lines, "Має бути: "+f.Want)
	addresses := f.Addresses()
	if f.Once == "setting" && len(addresses) <= 1 {
		return strings.Join(lines, "\n")
	}
	limit := storedRows
	if f.Once == "template" {
		limit = 5
	}
	shown := addresses[:min(len(addresses), limit)]
	if len(shown) == 0 {
		return strings.Join(lines, "\n")
	}
	lines = append(lines, "", "Адреси:")
	lines = append(lines, shown...)
	if rest := f.Count - len(shown); rest > 0 {
		lines = append(lines, "Ще "+Number(rest)+": повний список у файлі звіту.")
	}
	return strings.Join(lines, "\n")
}

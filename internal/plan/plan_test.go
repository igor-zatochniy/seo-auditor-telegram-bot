package plan

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/auditor"
)

func overview(score float64, issues ...auditor.Issue) *auditor.Overview {
	return &auditor.Overview{Label: "example.com", Origin: "https://example.com", Score: &score, Checked: 4, Issues: issues,
		Sections: []auditor.Section{{Name: "/", Pages: []auditor.Page{{ID: 1, Path: "/", Code: 200, Main: true}, {ID: 2, Path: "/a", Code: 200, Main: true}, {ID: 3, Path: "/b", Code: 200, Main: true}, {ID: 4, Path: "/c", Code: 200, Main: true}}}}}
}

func TestWords(t *testing.T) {
	for n, want := range map[int]string{0: "0 сторінок", 1: "1 сторінка", 3: "3 сторінки", 11: "11 сторінок", 21: "21 сторінка", 112: "112 сторінок", 1484: "1\u00a0484 сторінки"} {
		if got := Pages(n); got != want {
			t.Errorf("Pages(%d) = %q, want %q", n, got, want)
		}
	}
	for score, want := range map[float64]int{0: 0, 71.4: 71, 99.7: 99, 100: 100} {
		if got := Whole(score); got != want {
			t.Errorf("Whole(%v) = %d", score, got)
		}
	}
	for points, want := range map[float64]string{0: "", 0.02: "<0,1", 0.14: "+0,1", 6: "+6", 6.12: "+6,1"} {
		if got := Gain(points); got != want {
			t.Errorf("Gain(%v) = %q", points, got)
		}
	}
	if got := Path("https://example.com/%D0%BA%D0%B0%D0%B2%D0%B0?p=2"); got != "/кава?p=2" {
		t.Errorf("Path = %q", got)
	}
}

func TestBuildOrdersFixes(t *testing.T) {
	result := Build(overview(70,
		auditor.Issue{ID: "title_wide", Key: "title_wide", Priority: "medium", Act: "title", Points: 6, Count: 3, Pages: 3, Targets: []int64{2, 3, 4}},
		auditor.Issue{ID: "http_5xx", Key: "http_5xx", Priority: "critical", Act: "5xx", Points: 14, Count: 1, Pages: 1, Targets: []int64{4}},
		auditor.Issue{ID: "h1_missing", Key: "h1_missing", Priority: "low", Act: "h1", Points: 0.04, Count: 1, Pages: 1, Targets: []int64{2}},
		auditor.Issue{ID: "noindex", Key: "noindex", Priority: "high", Act: "noindex", Points: 9, Count: 1, Pages: 1, Targets: []int64{3}},
		auditor.Issue{ID: "noindex-low", Key: "noindex", Priority: "low", Act: "перевірити", Review: true, Count: 2, Pages: 2, Targets: []int64{1, 2}},
	), nil)
	var order []string
	for _, fix := range result.Fixes {
		order = append(order, fix.ID+":"+fix.Group)
	}
	if got := strings.Join(order, " "); got != "http_5xx:hot noindex:hot title_wide:hot h1_missing:small" {
		t.Errorf("order = %s", got)
	}
	if result.Starters != 3 || Whole(*result.After) != 99 || len(result.Reviews) != 1 || result.Healthy() {
		t.Errorf("starters = %d, after = %v, reviews = %d", result.Starters, *result.After, len(result.Reviews))
	}
	if want := (Legend{High: 2, Medium: 1, Good: 1}); result.Legend != want {
		t.Errorf("legend = %+v", result.Legend)
	}
}

// Одна бита адреса стоїть першою в плані, але не робить хороший сайт проблемним, навіть після запису в базу.
func TestOneBrokenLinkLeavesTheSiteHealthy(t *testing.T) {
	links := auditor.Issue{ID: "broken_links", Key: "broken_links", Priority: "high", Points: 0.2, Count: 3, Pages: 3}
	alt := auditor.Issue{ID: "images_alt", Key: "images_alt", Priority: "medium", Points: 0.6, Count: 30, Pages: 30}
	stored := func(issues ...auditor.Issue) (result Result) {
		t.Helper()
		raw, err := json.Marshal(Build(overview(99, issues...), nil))
		if err == nil {
			err = json.Unmarshal(raw, &result)
		}
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if result := stored(alt, links); result.Fixes[0].Key != "broken_links" || result.Fixes[0].Group != Hot || !result.Healthy() {
		t.Errorf("one broken link: %+v", result.Fixes)
	}
	links.Count = 12
	if result := stored(alt, links); result.Healthy() {
		t.Error("twelve broken links are not a healthy site")
	}
	// Результат, записаний до цієї зміни, читається так само, як раніше.
	old := Result{Score: new(float64), Fixes: []Fix{{Key: "noindex", Group: Hot}}}
	*old.Score = 95
	if old.Healthy() {
		t.Error("an old result became healthy")
	}
}

// Приклади спільні з SEO Auditor: testdata/plan-order.json — копія його web/tests/plan-order.json,
// за якою там звірено екран і файли звіту. Порядок правок у боті має бути той самий.
func TestOrderIsTheSameAsInSEOAuditor(t *testing.T) {
	raw, err := os.ReadFile("testdata/plan-order.json")
	if err != nil {
		t.Fatal(err)
	}
	var samples []struct {
		Name     string            `json:"name"`
		Issues   []auditor.Issue   `json:"issues"`
		Ignored  []string          `json:"ignored"`
		Order    []string          `json:"order"`
		Starters int               `json:"starters"`
		Reviews  []string          `json:"reviews"`
		Where    map[string]string `json:"where"`
	}
	if err = json.Unmarshal(raw, &samples); err != nil || len(samples) < 5 {
		t.Fatalf("samples: %d, %v", len(samples), err)
	}
	ids := func(fixes []Fix) (list []string) {
		for _, fix := range fixes {
			list = append(list, fix.ID)
		}
		return list
	}
	for _, sample := range samples {
		// Відкласти правку можна лише у програмі.
		sample.Issues = slices.DeleteFunc(sample.Issues, func(issue auditor.Issue) bool { return slices.Contains(sample.Ignored, issue.ID) })
		result := Build(overview(70, sample.Issues...), nil)
		if !slices.Equal(ids(result.Fixes), sample.Order) || result.Starters != sample.Starters || !slices.Equal(ids(result.Reviews), sample.Reviews) {
			t.Errorf("%s: %v, %d starters, reviews %v", sample.Name, ids(result.Fixes), result.Starters, ids(result.Reviews))
		}
		for i := range result.Fixes {
			if want := sample.Where[result.Fixes[i].ID]; want != "" && result.Fixes[i].Where() != want {
				t.Errorf("%s: %s is at %q, want %q", sample.Name, result.Fixes[i].ID, result.Fixes[i].Where(), want)
			}
		}
	}
}

func TestBuildMergesLevelsOfOneCheck(t *testing.T) {
	result := Build(overview(80,
		auditor.Issue{ID: "http_4xx", Key: "http_4xx", Priority: "high", Act: "повернути", Points: 5, Count: 2, Pages: 2, Targets: []int64{1, 2}},
		auditor.Issue{ID: "http_4xx-medium", Key: "http_4xx", Priority: "medium", Act: "прибрати", Points: 1, Count: 2, Pages: 2, Targets: []int64{2, 3}},
	), nil)
	if len(result.Fixes) != 1 {
		t.Fatalf("fixes = %+v", result.Fixes)
	}
	if fix := result.Fixes[0]; fix.Act != "повернути" || fix.Points != 6 || fix.Count != 4 || fix.Pages != 3 {
		t.Errorf("fix = %+v", fix)
	}
}

func TestGonePagesAreOneFix(t *testing.T) {
	rows := []auditor.Row{{Page: 3, URL: "https://example.com/b", HTTP: "404"}, {Page: 4, URL: "https://example.com/c", HTTP: "404"}}
	since := &auditor.Since{ID: "previous", Fresh: map[string]int{"broken_links": 2, "title_missing": 1},
		Gone: &auditor.Gone{Count: 2, Rows: rows, Issues: []string{"broken_links", "sitemap_errors"}, Sitemap: true, Linked: 9}}
	report := overview(85,
		auditor.Issue{ID: "broken_links", Key: "broken_links", Priority: "high", Points: 8, Count: 2, Rows: rows},
		auditor.Issue{ID: "sitemap_errors", Key: "sitemap_errors", Priority: "high", Points: 4, Count: 2, Rows: rows},
		auditor.Issue{ID: "title_missing", Key: "title_missing", Priority: "high", Points: 3, Count: 5, Pages: 5},
	)
	result := Build(report, since)
	if len(result.Fixes) != 2 || result.Fixes[0].Key != "gone" || result.Fixes[0].Points != 12 || result.Fixes[1].Where() != "нових 1 із 5" {
		t.Fatalf("fixes = %+v", result.Fixes)
	}
	if fix := result.Fixes[0]; fix.Act != "Повернути 2 сторінки або поставити 301" || !strings.Contains(fix.Why, "відповідають 404. Вони є в sitemap, і на них ведуть посилання.") || fix.Route == nil {
		t.Errorf("gone fix = %+v", fix)
	}
	if plain := Build(report, nil); plain.Fixes[0].Key != "broken_links" || plain.Fixes[0].Fresh != 0 {
		t.Errorf("without comparison = %+v", plain.Fixes[0])
	}
}

func TestTask(t *testing.T) {
	fix := Fix{Key: "broken_links", Act: "Прибрати посилання", Why: "Чому.", Fix: "Як.", Want: "200", Count: 30, Once: "template"}
	for i := range 12 {
		fix.Rows = append(fix.Rows, auditor.Row{URL: "https://example.com/" + string(rune('a'+i)), HTTP: "404"})
	}
	task := fix.Task("example.com")
	for _, want := range []string{"Прибрати посилання, example.com", "Що зробити: Як.", "Зараз: /a → 404", "Має бути: 200", "https://example.com/e\nЩе 25: повний список у файлі звіту."} {
		if !strings.Contains(task, want) {
			t.Errorf("task has no %q:\n%s", want, task)
		}
	}
	setting := Fix{Key: "security_headers", Act: "Додати заголовки", Once: "setting", Rows: []auditor.Row{{URL: "https://example.com/", Found: "Немає HSTS — захист"}, {URL: "https://example.com/", Found: "Немає CSP — захист"}}}
	if task := setting.Task("example.com"); !strings.Contains(task, "Зараз: Немає HSTS, CSP") || strings.Contains(task, "Адреси:") {
		t.Errorf("setting task:\n%s", task)
	}
}

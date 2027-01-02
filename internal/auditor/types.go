// Package auditor говорить із SEO Auditor: запускає аудити й читає їхні результати.
package auditor

import (
	"encoding/json"
	"time"
)

// StatusRunning — аудит ще триває; будь-який інший стан означає, що він закінчився.
const StatusRunning = "running"

// Види пояснень, чому обхід пішов не так, як очікували.
const (
	NoticeExternal  = "redirect_external"
	NoticeThrottled = "rate_limited"
	NoticeOffline   = "unreachable"
)

type Run struct {
	ID         string     `json:"id"`
	Status     string     `json:"status"`
	Total      int        `json:"total"`
	Successful int        `json:"successful"`
	Failed     int        `json:"failed"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	Resumable  bool       `json:"resumable"`
}

// Interrupted каже, що обхід обірвав перезапуск або збій самого SEO Auditor і його можна
// продовжити. Після збою стан лишається «триває», хоча працювати вже нікому.
func (r Run) Interrupted() bool {
	return r.Resumable && (r.Status == StatusRunning || r.Status == "canceled" || r.Status == "abandoned")
}

// Done каже, чи завершився аудит: успішно, з помилками або зупиненим.
func (r Run) Done() bool { return r.Status != StatusRunning }

// Pages — скільки сторінок уже перевірено.
func (p Progress) Pages() int { return p.Counts["completed"] + p.Counts["failed"] }

// Ending — сторінки пройдено або от-от закінчаться: лишилися останні кроки на кілька хвилин.
func (p Progress) Ending() bool {
	return p.Pages() > 0 && (p.Remaining == 0 || p.RemainingSeconds > 0 && p.RemainingSeconds < 90)
}

type Notice struct {
	Kind string `json:"kind"`
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	HTTP int    `json:"http,omitempty"`
}

// Progress — хід аудиту. Successful і Failed у Run SEO Auditor заповнює лише наприкінці,
// тому перевірені сторінки під час обходу рахуємо за Counts.
type Progress struct {
	Run              Run            `json:"run"`
	Counts           map[string]int `json:"counts"`
	Offline          string         `json:"offline_host"`
	Throttled        string         `json:"throttled_host"`
	Remaining        int            `json:"remaining"`
	RemainingSeconds int            `json:"remaining_seconds"`
	Resources        *struct {
		Total   int `json:"total"`
		Checked int `json:"checked"`
	} `json:"resources"`
}

type Row struct {
	Page  int64  `json:"page,omitempty"`
	URL   string `json:"url"`
	HTTP  string `json:"http,omitempty"`
	Found string `json:"found,omitempty"`
}

type Step struct {
	Text string `json:"text"`
	Code string `json:"code,omitempty"`
	Bad  bool   `json:"bad,omitempty"`
}

// Route — доказ у вигляді шляху: куди адреса веде зараз і куди має вести.
type Route struct {
	Now  []Step `json:"now"`
	Want []Step `json:"want"`
	Note string `json:"note,omitempty"`
}

// Snippet — як сторінку видно в Google; Cut не вміщується.
type Snippet struct {
	Field       string `json:"field"`
	URL         string `json:"url"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	Shown       string `json:"shown,omitempty"`
	Cut         string `json:"cut,omitempty"`
	Width       int    `json:"width,omitempty"`
	Limit       int    `json:"limit"`
	Template    bool   `json:"template,omitempty"`
}

type Issue struct {
	ID       string   `json:"id"`
	Key      string   `json:"key"`
	Priority string   `json:"priority"`
	Title    string   `json:"title"`
	Act      string   `json:"act"`
	Why      string   `json:"why"`
	Fix      string   `json:"fix"`
	Now      string   `json:"now,omitempty"`
	Want     string   `json:"want"`
	Who      string   `json:"who"`
	Count    int      `json:"count"`
	Pages    int      `json:"pages"`
	Share    float64  `json:"share"`
	Points   float64  `json:"points"`
	Once     string   `json:"once,omitempty"`
	Review   bool     `json:"review,omitempty"`
	Site     bool     `json:"site,omitempty"`
	Rows     []Row    `json:"rows"`
	Targets  []int64  `json:"targets,omitempty"`
	Route    *Route   `json:"route,omitempty"`
	Snippet  *Snippet `json:"snippet,omitempty"`

	// Hidden — через цю проблему Google не покаже сторінку взагалі.
	Hidden bool `json:"hidden,omitempty"`
	// Kinds — скільки серед сторінок ключових: головна, категорії, послуги.
	Kinds map[string]int `json:"kinds,omitempty"`
}

// Page приходить стисненою: [номер, адреса, код, основна, вид сторінки]. Вид боту не потрібен.
type Page struct {
	ID   int64
	Path string
	Code int
	Main bool
}

func (p *Page) UnmarshalJSON(raw []byte) error {
	main := 0
	if err := json.Unmarshal(raw, &[]any{&p.ID, &p.Path, &p.Code, &main}); err != nil {
		return err
	}
	p.Main = main == 1
	return nil
}

type Section struct {
	Name  string `json:"name"`
	Pages []Page `json:"pages"`
}

type Overview struct {
	SiteKey      string    `json:"site_key"`
	Label        string    `json:"label"`
	Origin       string    `json:"origin,omitempty"`
	Score        *float64  `json:"score"`
	Base         int       `json:"base"`
	Checked      int       `json:"checked"`
	Issues       []Issue   `json:"issues"`
	Sections     []Section `json:"sections"`
	Partial      string    `json:"partial,omitempty"`
	PageLimit    int       `json:"page_limit,omitempty"`
	FilesPartial bool      `json:"files_partial,omitempty"`
	Notice       *Notice   `json:"notice,omitempty"`
	NotChecked   *Issue    `json:"not_checked,omitempty"`
}

type Gone struct {
	Count   int      `json:"count"`
	Rows    []Row    `json:"rows"`
	Issues  []string `json:"issues"`
	Sitemap bool     `json:"sitemap,omitempty"`
	Linked  int      `json:"linked,omitempty"`
}

// Since — що змінилося від попереднього аудиту того самого сайту.
type Since struct {
	ID     string         `json:"id"`
	At     time.Time      `json:"at"`
	Score  *float64       `json:"score"`
	Closed int            `json:"closed"`
	Fresh  map[string]int `json:"fresh"`
	Gone   *Gone          `json:"gone,omitempty"`
}

type Report struct {
	Run      Run       `json:"run"`
	Overview *Overview `json:"overview"`
	Since    *Since    `json:"since"`
}

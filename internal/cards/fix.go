package cards

import (
	"image/color"
	"net/url"
	"strconv"
	"strings"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/auditor"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/plan"
)

// Fix — одна правка з доказом: маршрутом адреси, виглядом у Google, числами або кодом.
type Fix struct {
	Head
	Fix plan.Fix
	// Position і Total — номер правки: 1 з 7.
	Position, Total int
	Origin          string
}

func (data Fix) PNG() ([]byte, error) {
	return render(func(s *sheet) {
		s.header(data.Head)
		s.y += 24
		s.text(s.regular(13), margin, s.y, "Правка "+digits(data.Position)+" з "+digits(data.Total), muted)
		gain := plan.Gain(data.Fix.Points)
		if data.Fix.Group == plan.Fresh {
			s.text(s.medium(13), margin+s.regular(13).width("Правка "+digits(data.Position)+" з "+digits(data.Total))+10, s.y, "нове", amber)
		}
		if gain != "" {
			width := s.right(s.regular(13), cardWidth-margin, s.y, "до оцінки", muted)
			s.right(s.medium(17), cardWidth-margin-width-5, s.y+0.5, gain, blue)
		}
		s.y += 8
		s.paragraph(s.semiBold(23), margin, inner, 29, 4, plain(s.clean(data.Fix.Act), ink))
		s.y += 20
		s.text(s.regular(14), margin, s.y, data.Fix.Where(), muted)
		s.y += 16
		s.proof(&data)
		s.footer(data.Head, "")
	})
}

// panel малює темне поле під доказом: draw каже, скільки місця він зайняв.
func (s *sheet) panel(draw func(x, width float64)) {
	top := s.y
	target := s.canvas
	s.canvas, s.y = nil, top+14
	draw(margin+14, inner-28)
	bottom := s.y + 14
	s.canvas, s.y = target, top+14
	s.paint(func(c *canvas) { c.box(margin, top, cardWidth-margin, bottom, 12, field) })
	draw(margin+14, inner-28)
	s.y = bottom
}

func (s *sheet) proof(data *Fix) {
	fix := &data.Fix
	switch {
	case fix.Route != nil:
		s.panel(func(x, width float64) { s.route(fix.Route, data.Origin, x, width) })
	case fix.Snippet != nil && s.readable(fix.Snippet):
		s.panel(func(x, width float64) { s.snippet(fix, x, width) })
	case fix.Key == "thin_content" && len(fix.Rows) > 0:
		s.panel(func(x, width float64) { s.numbers(fix, x, width) })
	default:
		s.panel(func(x, width float64) { s.pair(fix, x, width) })
	}
}

// route показує шлях адреси зараз і таким, яким він має бути.
func (s *sheet) route(route *auditor.Route, origin string, x, width float64) {
	s.steps("Зараз", route.Now, origin, x, width, true)
	s.y += 12
	s.steps("Має бути", route.Want, origin, x, width, false)
	if route.Note != "" {
		s.y += 6
		s.paragraph(s.regular(12.5), x, width, 17, 3, plain(s.clean(route.Note), muted))
	}
}

func (s *sheet) steps(title string, steps []auditor.Step, origin string, x, width float64, now bool) {
	s.y += 11
	s.text(s.regular(12.5), x, s.y, title, muted)
	s.y += 9
	own := true
	for _, step := range steps {
		if strings.HasPrefix(step.Text, "http") && !strings.HasPrefix(step.Text, origin+"/") {
			own = false
		}
	}
	style := s.mono(12)
	const height, indent = 27.0, 17.0
	at, first := x, true
	for _, step := range steps {
		text := step.Text
		if own {
			text = plan.Path(text)
		} else {
			text = strings.TrimSuffix(text, "/")
		}
		text = s.clean(text)
		code := ""
		if step.Code != "" {
			code = " " + step.Code
		}
		label := style.middle(text, width-indent-18-style.width(code))
		pill := style.width(label+code) + 18
		if !first {
			// Стрілка й адреса разом переходять на новий рядок.
			if at+indent+4+pill > x+width+0.5 {
				at, s.y = x, s.y+height+6
			} else {
				at += 6
			}
			s.arrow(at, s.y+height/2, 9, 1.4, muted)
			at += indent
		}
		border, text1, codeInk := empty, soft, muted
		if step.Bad && now {
			border, text1, codeInk = redLine, red, red
		} else if !now && step.Code != "" {
			codeInk = blue
		}
		s.paint(func(c *canvas) { c.outlined(at, s.y, at+pill, s.y+height, 7, 1, border, field) })
		done := s.text(style, at+9, s.y+17.5, label, text1)
		s.text(style, at+9+done, s.y+17.5, code, codeInk)
		at += pill
		first = false
	}
	s.y += height
}

func (s *sheet) readable(snippet *auditor.Snippet) bool {
	_, ok := clean(s.fonts.regular, snippet.Shown+snippet.Cut+snippet.Title)
	return ok
}

func crumbs(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return raw
	}
	parts := []string{strings.TrimPrefix(parsed.Host, "www.")}
	for _, part := range strings.Split(parsed.Path, "/") {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return strings.Join(parts, " › ")
}

// snippet показує сторінку так, як її видно в Google; зайве виділено.
func (s *sheet) snippet(fix *plan.Fix, x, width float64) {
	snippet := fix.Snippet
	title := snippet.Field == "title"
	blank := snippet.Shown == "" && snippet.Cut == ""
	small := s.regular(12)
	s.y += 11
	s.text(small, x, s.y, small.middle(s.clean(crumbs(snippet.URL)), width), muted)
	s.y += 6
	value := []span{{s.clean(snippet.Shown), ink}, {glue(snippet.Shown, snippet.Cut) + s.clean(snippet.Cut), red}}
	head := plain(s.clean(snippet.Title), ink)
	if title {
		head = value
	}
	if title && blank || !title && snippet.Title == "" {
		head = plain("Без title", red)
	}
	s.paragraph(s.regular(17), x, width, 23, 4, head)
	s.y += 3
	text := s.regular(13)
	if title {
		if snippet.Description != "" {
			s.paragraph(text, x, width, 18.5, 2, plain(s.clean(snippet.Description), soft))
		}
	} else if blank {
		s.paragraph(text, x, width, 18.5, 1, plain("Без опису", red))
	} else {
		value[0].ink = soft
		s.paragraph(text, x, width, 18.5, 7, value)
	}
	s.y += 6
	s.paragraph(s.regular(12.5), x, width, 17, 2, plain(snippetNote(fix), muted))
}

// snippetNote пояснює, що не так із виглядом у Google.
func snippetNote(fix *plan.Fix) string {
	snippet := fix.Snippet
	title, blank := snippet.Field == "title", snippet.Shown == "" && snippet.Cut == ""
	twins := 0
	if strings.HasSuffix(fix.Key, "_duplicate") {
		for _, row := range fix.Rows {
			if row.Found == fix.Rows[0].Found {
				twins++
			}
		}
	}
	name := "опис"
	if title {
		name = "title"
	}
	note := "Приблизно " + plan.Number(snippet.Width) + " px із " + strconv.Itoa(snippet.Limit) + "."
	switch {
	case blank && title:
		note = "Заголовок Google підбере сам."
	case blank:
		note = "Опис Google збере сам із тексту сторінки."
	case twins > 1:
		note = "Такий самий " + name + " мають " + plan.Pages(twins) + "."
	case snippet.Cut != "":
		note = "Приблизно " + plan.Number(snippet.Width) + " px, у видачі видно " + strconv.Itoa(snippet.Limit) + ". Виділене не поміститься."
	}
	return note
}

// glue повертає пробіл, який стояв між видимою частиною й обрізаною.
func glue(shown, cut string) string {
	if strings.HasSuffix(shown, " ") || strings.HasPrefix(cut, " ") {
		return " "
	}
	return ""
}

// numbers порівнює сторінки за кількістю власних слів.
func (s *sheet) numbers(fix *plan.Fix, x, width float64) {
	style := s.mono(12)
	for i, row := range fix.Rows[:min(len(fix.Rows), 5)] {
		if i > 0 {
			s.y += 9
		}
		words := 0
		for _, char := range row.Found {
			if char >= '0' && char <= '9' {
				words = min(words*10+int(char-'0'), 1_000_000)
			} else if words > 0 {
				break
			}
		}
		s.y += 11
		taken := s.right(s.medium(13), x+width, s.y, plan.Number(words), ink)
		s.text(style, x, s.y, style.middle(s.clean(plan.Path(row.URL)), width-taken-14), soft)
		s.y += 7
		y := s.y
		s.paint(func(c *canvas) {
			c.box(x, y, x+width, y+4, 2, empty)
			if words > 0 {
				c.box(x, y, x+width*min(1, float64(words)/100), y+4, 2, amber)
			}
		})
		s.y += 4
	}
	s.y += 8
	s.paragraph(s.regular(12.5), x, width, 17, 2, plain("Власні слова сторінки, без меню й підвалу. Орієнтир від 100.", muted))
}

// pair ставить поруч те, що є зараз, і те, що має бути.
func (s *sheet) pair(fix *plan.Fix, x, width float64) {
	style := s.mono(12.5)
	block := func(title, text string, paint color.NRGBA) {
		s.y += 11
		s.text(s.regular(12.5), x, s.y, title, muted)
		s.y += 4
		s.paragraph(style, x, width, 19, 5, plain(s.clean(text), paint))
	}
	if found := fix.Found(); found != "" {
		block("Зараз", found, red)
		s.y += 10
	}
	block("Має бути", fix.Want, soft)
}

package cards

import (
	"image/color"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/plan"
)

// Score — результат перевірки: оцінка, прогноз після правок і карта сайту.
type Score struct {
	Head
	// Now — оцінка зараз; nil, якщо жодної сторінки оцінити не вдалося.
	Now *int
	// After — оцінка після правок, які варто зробити першими; 0, якщо правок немає.
	After int
	// Was — оцінка минулої перевірки.
	Was    *int
	Note   string
	Tiles  []plan.Tile
	Legend plan.Legend
	Pages  string
}

func (data Score) PNG() ([]byte, error) {
	return render(func(s *sheet) {
		s.header(data.Head)
		s.score(data.Now, data.After, data.Was, data.Note)
		s.y += 18
		s.tiles(data.Tiles, 132)
		s.legend(data.Legend)
		s.footer(data.Head, data.Pages)
	})
}

func scoreInk(score int) color.NRGBA {
	switch {
	case score < 60:
		return red
	case score < 90:
		return amber
	}
	return blue
}

// score — велике число зліва, прогноз або минуле значення справа.
func (s *sheet) score(now *int, after int, was *int, note string) {
	number := "—"
	paint := muted
	if now != nil {
		number, paint = digits(*now), scoreInk(*now)
	}
	base := s.y + 84
	x := margin - 4
	x += s.text(s.light(104), x, base, number, paint)
	if now != nil && after > *now {
		s.arrow(x+16, base-25, 26, 2.2, soft)
		s.text(s.light(56), x+54, base-5, digits(after), ink)
		if note != "" {
			s.text(s.regular(13), x+57, base+16, note, muted)
		}
	} else if note != "" {
		style := s.regular(15)
		lines := style.wrap(plain(note, soft), cardWidth-margin-x-16, 3)
		for i, row := range lines {
			s.text(style, x+16, base-6-float64(len(lines)-1-i)*20, row.text(), soft)
		}
	}
	s.y = base + 18
	if was != nil && now != nil && *was != *now {
		s.y += 4
		s.text(s.regular(13), margin, s.y, "минулого разу "+digits(*was), muted)
		s.y += 4
	}
}

// Start — перша картка: що надіслати боту й що він покаже у відповідь.
type Start struct {
	Head
	Tiles []plan.Tile
}

func (data Start) PNG() ([]byte, error) {
	return render(func(s *sheet) {
		s.y = 18
		s.tiles(data.Tiles, 110)
		s.y += 20
		s.paragraph(s.semiBold(27), margin, inner, 33, 3, plain("Надішліть адресу сайту", ink))
		s.y += 6
		s.paragraph(s.regular(15.5), margin, inner, 22, 4, plain("Покажу, що заважає йому в Google, і що виправити першим", soft))
		s.y += 14
		s.paint(func(c *canvas) { c.outlined(margin, s.y, cardWidth-margin, s.y+46, 13, 1, empty, field) })
		width := s.text(s.regular(16), margin+15, s.y+28.5, "example.com", ink)
		s.paint(func(c *canvas) { c.box(margin+18+width, s.y+14, margin+19.6+width, s.y+32, 0.8, blue) })
		s.paint(func(c *canvas) { c.box(cardWidth-margin-39, s.y+7, cardWidth-margin-7, s.y+39, 9, blue) })
		s.paint(func(c *canvas) {
			x, y := cardWidth-margin-30, s.y+23
			c.line(background, 2, point{x, y}, point{x + 14, y})
			c.line(background, 2, point{x + 8.5, y - 5.5}, point{x + 14, y}, point{x + 8.5, y + 5.5})
		})
		s.y += 46
		s.footer(data.Head, "безкоштовно, без реєстрації")
	})
}

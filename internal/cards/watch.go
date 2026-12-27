package cards

import (
	"image/color"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/plan"
)

// Row — рядок картки змін: адреса з кодом відповіді або закрита правка.
type Row struct {
	Text string
	Code string
	Done bool
	Bad  bool
}

// Change — що змінилося на сайті від минулої перевірки.
type Change struct {
	Head
	Now, Was *int
	Title    string
	Rows     []Row
	// More — скільки рядків не вмістилося.
	More int
	Bad  bool
}

func (data Change) PNG() ([]byte, error) {
	return render(func(s *sheet) {
		s.header(data.Head)
		s.y += 12
		paint := ink
		if data.Bad {
			paint = red
		}
		s.paragraph(s.semiBold(25), margin, inner, 31, 4, plain(s.clean(data.Title), paint))
		if data.Now != nil {
			s.y += 40
			x := margin
			if data.Was != nil && *data.Was != *data.Now {
				x += s.text(s.light(38), x, s.y, digits(*data.Was), muted)
				s.arrow(x+11, s.y-12.5, 18, 1.8, muted)
				x += 40
			}
			x += s.text(s.light(38), x, s.y, digits(*data.Now), scoreInk(*data.Now))
			s.text(s.regular(13), x+10, s.y-1, "оцінка", muted)
			s.y += 6
		}
		s.y += 12
		s.panel(func(x, width float64) {
			style := s.mono(12)
			for i, row := range data.Rows {
				if i > 0 {
					s.y += 9
				}
				if row.Done || row.Bad {
					if row.Done {
						s.check(x, s.y+7, blue)
					} else {
						y := s.y
						s.paint(func(c *canvas) { c.box(x+1, y+3, x+9, y+11, 2.4, red) })
					}
					s.paragraph(s.regular(14), x+19, width-19, 19, 2, plain(s.clean(row.Text), soft))
					s.y -= 3
					continue
				}
				s.y += 12
				s.text(style, x, s.y, style.middle(s.clean(row.Text), width-style.width(row.Code)-14), soft)
				s.right(style, x+width, s.y, row.Code, red)
			}
			if data.More > 0 {
				s.y += 24
				s.text(s.regular(13), x, s.y, "ще "+plan.Number(data.More), muted)
			}
		})
		s.footer(data.Head, "")
	})
}

// Стани однієї риски на графіку сторожа.
const (
	BeatNone = iota // сторож ще не працював
	BeatUp
	BeatDown
)

// Pulse — сторож: доступність сайту за добу.
type Pulse struct {
	Head
	Title string
	Text  string
	Beats []int
	Bad   bool
}

func beatInk(beat int) color.NRGBA {
	switch beat {
	case BeatUp:
		return blue
	case BeatDown:
		return red
	}
	return empty
}

func (s *sheet) beats(beats []int, x, width, height float64) {
	if len(beats) == 0 {
		return
	}
	step := width / float64(len(beats))
	bar := step * 0.62
	s.paint(func(c *canvas) {
		for i, beat := range beats {
			left, top := x+float64(i)*step, s.y
			if beat == BeatNone {
				top += height * 0.7
			}
			c.box(left, top, left+bar, s.y+height, bar/2, beatInk(beat))
		}
	})
	s.y += height
}

func (data Pulse) PNG() ([]byte, error) {
	return render(func(s *sheet) {
		s.header(data.Head)
		s.y += 12
		paint := blue
		if data.Bad {
			paint = red
		}
		s.paragraph(s.semiBold(30), margin, inner, 37, 3, plain(s.clean(data.Title), paint))
		s.y += 4
		s.paragraph(s.regular(15.5), margin, inner, 22, 4, plain(s.clean(data.Text), soft))
		s.y += 20
		s.beats(data.Beats, margin, inner, 46)
		s.y += 18
		s.text(s.regular(12), margin, s.y, "доба тому", muted)
		s.right(s.regular(12), cardWidth-margin, s.y, "зараз", muted)
		s.footer(data.Head, "перевірка кожні 10 хвилин")
	})
}

// Site — рядок картки «Мої сайти».
type Site struct {
	Name  string
	Text  string
	Score *int
	Delta int
	Beats []int
	Bad   bool
}

type Sites struct {
	Head
	Sites []Site
}

func (data Sites) PNG() ([]byte, error) {
	return render(func(s *sheet) {
		s.header(Head{Site: "Мої сайти", Date: data.Date})
		s.y += 4
		for i, site := range data.Sites {
			if i > 0 {
				s.paint(func(c *canvas) { c.box(margin, s.y, cardWidth-margin, s.y+1, 0.5, divider) })
			}
			top := s.y
			scoreWidth := 0.0
			if site.Score != nil {
				scoreWidth = s.right(s.light(38), cardWidth-margin, top+42, digits(*site.Score), scoreInk(*site.Score))
				if site.Delta != 0 {
					sign, paint := "+", blue
					if site.Delta < 0 {
						sign, paint = "−", red
						site.Delta = -site.Delta
					}
					s.right(s.regular(12), cardWidth-margin, top+60, sign+digits(site.Delta), paint)
				}
			}
			name := s.medium(16)
			s.text(name, margin, top+27, name.middle(s.clean(site.Name), inner-scoreWidth-16), ink)
			paint := muted
			if site.Bad {
				paint = red
			}
			note := s.regular(12.5)
			s.text(note, margin, top+45, note.middle(s.clean(site.Text), inner-scoreWidth-16), paint)
			s.y = top + 54
			s.beats(site.Beats, margin, 170, 10)
			s.y = top + 78
		}
		s.y -= 14
		s.footer(data.Head, "останні 24 години")
	})
}

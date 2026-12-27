// Package cards малює картки, які бот надсилає як фото, і звіт PDF: оцінку з картою сайту, правку
// з доказом, сторожа та перелік сайтів. Вигляд той самий, що й у програмі SEO Auditor.
package cards

import (
	"bytes"
	"fmt"
	"image/color"
	"image/png"
	"math"
	"strconv"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/plan"
)

var (
	background = color.NRGBA{0x19, 0x19, 0x1a, 0xff}
	field      = color.NRGBA{0x0f, 0x0f, 0x10, 0xff}
	empty      = color.NRGBA{0x33, 0x33, 0x38, 0xff}
	divider    = color.NRGBA{0x31, 0x31, 0x35, 0xff}
	ink        = color.NRGBA{0xf4, 0xf3, 0xf1, 0xff}
	soft       = color.NRGBA{0xcf, 0xcd, 0xc9, 0xff}
	muted      = color.NRGBA{0xa5, 0xa2, 0x9d, 0xff}
	blue       = color.NRGBA{0xa9, 0xd3, 0xff, 0xff}
	red        = color.NRGBA{0xff, 0x8d, 0x7e, 0xff}
	redLine    = color.NRGBA{0x6b, 0x3d, 0x37, 0xff}
	amber      = color.NRGBA{0xe8, 0xc7, 0x7f, 0xff}
	grey       = color.NRGBA{0x8f, 0x8c, 0x96, 0xff}
)

const (
	cardWidth = 346.0
	margin    = 20.0
	inner     = cardWidth - 2*margin
)

// Head — однаковий верх кожної картки: який сайт і коли.
type Head struct {
	Site string
	Date string
	Bot  string
}

// sheet — картка, на якій малюють згори вниз. Висоту дізнаємося під час першого проходу,
// коли canvas порожній, а другий прохід малює вже на полотні потрібного розміру.
type sheet struct {
	canvas *canvas
	fonts  *typefaces
	y      float64
	err    error
}

func render(draw func(s *sheet)) ([]byte, error) {
	fonts, err := loadTypefaces()
	if err != nil {
		return nil, err
	}
	measured := &sheet{fonts: fonts}
	draw(measured)
	if measured.err != nil {
		return nil, measured.err
	}
	painted := &sheet{fonts: fonts, canvas: newCanvas(cardWidth, math.Ceil(measured.y), background)}
	draw(painted)
	if painted.err != nil {
		return nil, painted.err
	}
	var buffer bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := encoder.Encode(&buffer, painted.canvas.pixels); err != nil {
		return nil, fmt.Errorf("encode card: %w", err)
	}
	return buffer.Bytes(), nil
}

func (s *sheet) light(size float64) textStyle    { return textStyle{s.fonts.light, size} }
func (s *sheet) regular(size float64) textStyle  { return textStyle{s.fonts.regular, size} }
func (s *sheet) medium(size float64) textStyle   { return textStyle{s.fonts.medium, size} }
func (s *sheet) semiBold(size float64) textStyle { return textStyle{s.fonts.semiBold, size} }
func (s *sheet) mono(size float64) textStyle     { return textStyle{s.fonts.mono, size} }

func (s *sheet) clean(text string) string {
	cleaned, _ := clean(s.fonts.regular, text)
	return cleaned
}

// text ставить рядок базовою лінією на y і повертає його ширину.
func (s *sheet) text(style textStyle, x, y float64, text string, ink color.NRGBA) float64 {
	if s.canvas == nil {
		return style.width(text)
	}
	outline, width, err := style.outline(text, x, y)
	if err != nil {
		s.err = err
		return 0
	}
	s.canvas.fill(outline, ink)
	return width
}

func (s *sheet) right(style textStyle, x, y float64, text string, ink color.NRGBA) float64 {
	width := style.width(text)
	s.text(style, x-width, y, text, ink)
	return width
}

// paragraph малює перенесений текст від s.y і зсуває s.y під нього.
func (s *sheet) paragraph(style textStyle, x, width, leading float64, limit int, spans []span) {
	for _, row := range style.wrap(spans, width, limit) {
		s.y += leading
		at := x
		for _, part := range row {
			at += s.text(style, at, s.y-leading*0.27, part.text, part.ink)
		}
	}
}

func (s *sheet) paint(draw func(c *canvas)) {
	if s.canvas != nil {
		draw(s.canvas)
	}
}

func (s *sheet) logo(x, y, size float64) {
	s.paint(func(c *canvas) {
		cell, gap := size*0.46, size*0.08
		for i, ink := range []color.NRGBA{blue, amber, blue, red} {
			left, top := x+float64(i%2)*(cell+gap), y+float64(i/2)*(cell+gap)
			c.box(left, top, left+cell, top+cell, cell*0.28, ink)
		}
	})
}

func (s *sheet) header(head Head) {
	s.logo(margin, 19, 14)
	dateWidth := 0.0
	if head.Date != "" {
		dateWidth = s.right(s.regular(12.5), cardWidth-margin, 30.5, head.Date, muted) + 12
	}
	name := s.medium(15)
	s.text(name, margin+22, 31, name.middle(s.clean(head.Site), inner-22-dateWidth), ink)
	s.y = 40
}

func (s *sheet) footer(head Head, note string) {
	s.y += 16
	s.paint(func(c *canvas) { c.box(margin, s.y, cardWidth-margin, s.y+1, 0.5, divider) })
	s.y += 24
	width := s.text(s.regular(12), margin, s.y-2, head.Bot, muted)
	if note != "" {
		style := s.regular(12)
		s.right(style, cardWidth-margin, s.y-2, style.middle(note, inner-width-14), muted)
	}
	s.y += 13
}

// arrow — стрілка вправо заввишки size; лінія така ж тонка, як цифри поруч.
func (s *sheet) arrow(x, y, size, width float64, ink color.NRGBA) {
	s.paint(func(c *canvas) {
		c.line(ink, width, point{x, y}, point{x + size, y})
		c.line(ink, width, point{x + size*0.62, y - size*0.34}, point{x + size, y}, point{x + size*0.62, y + size*0.34})
	})
}

func (s *sheet) check(x, y float64, ink color.NRGBA) {
	s.paint(func(c *canvas) {
		c.line(ink, 1.8, point{x, y}, point{x + 3.6, y + 3.6}, point{x + 10, y - 4})
	})
}

func toneInk(tone string) color.NRGBA {
	switch tone {
	case plan.ToneHigh:
		return red
	case plan.ToneMedium:
		return amber
	case plan.ToneLow:
		return grey
	}
	return blue
}

// tiles малює карту: квадрат — сторінка, колір — найгірша проблема на ній.
func (s *sheet) tiles(tiles []plan.Tile, maxHeight float64) {
	if len(tiles) == 0 {
		return
	}
	cols, cell, gap := 0, 0.0, 0.0
	for size := 24.0; size >= 5; size -= 0.5 {
		gap = math.Max(1.5, size*0.2)
		cols = int((inner + gap) / (size + gap))
		cell = (inner - float64(cols-1)*gap) / float64(cols)
		rows := (len(tiles) + cols - 1) / cols
		if float64(rows)*(cell+gap)-gap <= maxHeight {
			break
		}
	}
	rows := (len(tiles) + cols - 1) / cols
	s.paint(func(c *canvas) {
		for i, tile := range tiles {
			x, y := margin+float64(i%cols)*(cell+gap), s.y+float64(i/cols)*(cell+gap)
			paint := toneInk(tile.Tone)
			if tile.Share > 0 && tile.Share < 1 {
				paint = mix(paint, empty, math.Max(0.5, tile.Share))
			}
			c.box(x, y, x+cell, y+cell, cell*0.26, paint)
		}
	})
	s.y += float64(rows)*(cell+gap) - gap
}

func (s *sheet) legend(legend plan.Legend) {
	s.y += 24
	x := margin
	for _, item := range []struct {
		ink   color.NRGBA
		count int
		label string
	}{{red, legend.High, "серйозне"}, {amber, legend.Medium, "покращити"}, {grey, legend.Low, "дрібне"}, {blue, legend.Good, "добре"}} {
		if item.count == 0 {
			continue
		}
		style := s.regular(12)
		label := plan.Number(item.count) + " " + item.label
		if x+13+style.width(label) > cardWidth-margin {
			x, s.y = margin, s.y+18
		}
		s.paint(func(c *canvas) { c.box(x, s.y-8, x+8.5, s.y+0.5, 2.4, item.ink) })
		x += 13
		x += s.text(style, x, s.y, label, soft) + 13
	}
}

func digits(value int) string { return strconv.Itoa(value) }

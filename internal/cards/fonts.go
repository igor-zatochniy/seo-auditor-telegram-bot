package cards

import (
	_ "embed"
	"fmt"
	"math"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// IBM Plex за ліцензією SIL OFL 1.1 (текст поруч), той самий шрифт, що й у SEO Auditor.
// Файли скорочено до латиниці, кирилиці, цифр і потрібних знаків.
var (
	//go:embed fonts/IBMPlexSans-Light.ttf
	lightTTF []byte
	//go:embed fonts/IBMPlexSans-Regular.ttf
	regularTTF []byte
	//go:embed fonts/IBMPlexSans-Medium.ttf
	mediumTTF []byte
	//go:embed fonts/IBMPlexSans-SemiBold.ttf
	semiBoldTTF []byte
	//go:embed fonts/IBMPlexMono-Regular.ttf
	monoTTF []byte
)

type typefaces struct{ light, regular, medium, semiBold, mono *sfnt.Font }

var loadTypefaces = sync.OnceValues(func() (*typefaces, error) {
	loaded := &typefaces{}
	for _, item := range []struct {
		target **sfnt.Font
		data   []byte
	}{{&loaded.light, lightTTF}, {&loaded.regular, regularTTF}, {&loaded.medium, mediumTTF}, {&loaded.semiBold, semiBoldTTF}, {&loaded.mono, monoTTF}} {
		parsed, err := sfnt.Parse(item.data)
		if err != nil {
			return nil, fmt.Errorf("parse card font: %w", err)
		}
		*item.target = parsed
	}
	return loaded, nil
})

func fixedToFloat(value fixed.Int26_6) float64 { return float64(value) / 64 }

// textStyle описує рядок у координатах макета.
type textStyle struct {
	face *sfnt.Font
	size float64
}

func (s textStyle) ppem() fixed.Int26_6 { return fixed.Int26_6(math.Round(s.size * scale * 64)) }

// layout викликає place для кожного гліфа й повертає ширину рядка. Одиниці — пікселі зображення.
func (s textStyle) layout(text string, place func(glyph sfnt.GlyphIndex, x float64) error) (float64, error) {
	var buffer sfnt.Buffer
	x := 0.0
	var previous sfnt.GlyphIndex
	for i, char := range []rune(text) {
		glyph, err := s.face.GlyphIndex(&buffer, char)
		if err != nil {
			return 0, err
		}
		if i > 0 {
			if kern, err := s.face.Kern(&buffer, previous, glyph, s.ppem(), font.HintingNone); err == nil {
				x += fixedToFloat(kern)
			}
		}
		if place != nil {
			if err := place(glyph, x); err != nil {
				return 0, err
			}
		}
		advance, err := s.face.GlyphAdvance(&buffer, glyph, s.ppem(), font.HintingNone)
		if err != nil {
			return 0, err
		}
		x += fixedToFloat(advance)
		previous = glyph
	}
	return x, nil
}

// width — ширина рядка в одиницях макета.
func (s textStyle) width(text string) float64 {
	width, err := s.layout(text, nil)
	if err != nil {
		return 0
	}
	return width / scale
}

// outline будує контур рядка з базовою лінією в точці (x, y).
func (s textStyle) outline(text string, x, y float64) (path, float64, error) {
	var result path
	var buffer sfnt.Buffer
	width, err := s.layout(text, func(glyph sfnt.GlyphIndex, offset float64) error {
		segments, err := s.face.LoadGlyph(&buffer, glyph, s.ppem(), nil)
		if err != nil {
			return err
		}
		at := func(p fixed.Point26_6) point {
			return point{x*scale + offset + fixedToFloat(p.X), y*scale + fixedToFloat(p.Y)}
		}
		for _, segment := range segments {
			switch segment.Op {
			case sfnt.SegmentOpMoveTo:
				result.moveTo(at(segment.Args[0]))
			case sfnt.SegmentOpLineTo:
				result.lineTo(at(segment.Args[0]))
			case sfnt.SegmentOpQuadTo:
				result.quadTo(at(segment.Args[0]), at(segment.Args[1]))
			case sfnt.SegmentOpCubeTo:
				result.cubeTo(at(segment.Args[0]), at(segment.Args[1]), at(segment.Args[2]))
			}
		}
		return nil
	})
	return result, width / scale, err
}

// clean прибирає знаки, яких немає у шрифті, наприклад емодзі в чужому title. Другий
// результат — чи лишився текст читабельним: сайт може бути написаний іншим письмом.
func clean(face *sfnt.Font, text string) (string, bool) {
	var buffer sfnt.Buffer
	var result strings.Builder
	letters, lost := 0, 0
	for _, char := range text {
		if unicode.IsSpace(char) {
			char = ' '
		}
		letter := unicode.IsLetter(char)
		if letter {
			letters++
		}
		if glyph, err := face.GlyphIndex(&buffer, char); err != nil || glyph == 0 {
			if letter {
				lost++
			}
			// Емодзі часто розділяє слова, тому лишаємо на його місці пробіл.
			if !unicode.IsMark(char) && !unicode.Is(unicode.Variation_Selector, char) {
				result.WriteByte(' ')
			}
			continue
		}
		result.WriteRune(char)
	}
	return strings.Join(strings.Fields(result.String()), " "), lost*10 <= letters
}

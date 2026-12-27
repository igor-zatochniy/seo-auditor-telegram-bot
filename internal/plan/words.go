// Package plan перетворює результат аудиту на зрозумілий порядок правок.
// Групування й прогноз такі самі, як у програмі SEO Auditor.
package plan

import (
	"math"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const nbsp = "\u00a0"

// Number ділить тисячі нерозривним пробілом: 1 484.
func Number(n int) string {
	digits := strconv.Itoa(n)
	sign := ""
	if n < 0 {
		sign, digits = "−", digits[1:]
	}
	var result strings.Builder
	for i, digit := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			result.WriteString(nbsp)
		}
		result.WriteRune(digit)
	}
	return sign + result.String()
}

func form(n int, one, few, many string) string {
	switch last, tens := n%10, n%100; {
	case last == 1 && tens != 11:
		return one
	case last >= 2 && last <= 4 && (tens < 12 || tens > 14):
		return few
	}
	return many
}

// Count ставить слово у форму, якої вимагає число: 1 сторінка, 2 сторінки, 5 сторінок.
func Count(n int, one, few, many string) string {
	return Number(n) + " " + form(n, one, few, many)
}

func Pages(n int) string { return Count(n, "сторінка", "сторінки", "сторінок") }
func Fixes(n int) string { return Count(n, "правка", "правки", "правок") }

// Whole округлює оцінку. 100 означає, що виправляти нічого, тому 99,6 до неї не округлюємо.
func Whole(score float64) int {
	if score < 100 {
		return min(99, int(math.Round(score)))
	}
	return 100
}

// Gain — скільки балів додасть правка: +6,1.
func Gain(points float64) string {
	if points <= 0 {
		return ""
	}
	if points < 0.05 {
		return "<0,1"
	}
	text := strconv.FormatFloat(math.Round(points*10)/10, 'f', -1, 64)
	return "+" + strings.Replace(text, ".", ",", 1)
}

func lower(text string) string {
	first, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToLower(first)) + text[size:]
}

// Path лишає від адреси шлях із читабельною кирилицею.
func Path(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return raw
	}
	path := parsed.Path
	if path == "" {
		path = "/"
	}
	if parsed.RawQuery != "" {
		path += "?" + parsed.RawQuery
	}
	return path
}

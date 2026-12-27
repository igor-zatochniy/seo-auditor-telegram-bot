package cards

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/auditor"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/plan"
)

func sampleReport(fixes int) Report {
	score, after := 56.0, 98.0
	result := &plan.Result{Label: "магазин.укр", Origin: "https://xn--80aaxitdbjk.xn--j1amh", Score: &score, After: &after, Pages: 300, Starters: fixes, Legend: plan.Legend{High: 40, Good: 260}}
	for i := range fixes {
		fix := plan.Fix{ID: strconv.Itoa(i), Key: "broken_links", Priority: "high", Act: "Прибрати посилання на неіснуючі сторінки", Why: "Чому це важливо для сайту 😀.", Fix: strings.Repeat("Довге пояснення, що саме зробити. ", 8), Want: "HTTP 200", Count: 40, Pages: 40, Points: 3.5}
		for row := range 8 {
			fix.Rows = append(fix.Rows, auditor.Row{URL: fmt.Sprintf("https://example.com/каталог/(товар)-%d?a=1", row), HTTP: "404"})
		}
		result.Fixes = append(result.Fixes, fix)
	}
	result.Fixes = append(result.Fixes, plan.Fix{ID: "small", Act: "Описати картинки", Count: 2, Points: 0.01})
	result.Reviews = []plan.Fix{{ID: "review", Act: "Перевірити noindex", Count: 3}}
	for i := range 260 {
		result.Tiles = append(result.Tiles, plan.Tile{Tone: []string{plan.ToneGood, plan.ToneHigh, plan.ToneMedium, plan.ToneLow}[i%4], Share: float64(i%3) / 2})
	}
	return Report{Site: "магазин.укр", Date: "28 грудня 2026", Bot: "https://t.me/seo_bot", Contact: "https://t.me/example", Summary: "Висновок.", Note: "Примітка.", Result: result}
}

// readPDF перевіряє таблицю об'єктів і повертає розпаковані потоки.
func readPDF(t *testing.T, content []byte) (text string) {
	t.Helper()
	start := bytes.LastIndex(content, []byte("startxref\n"))
	if !bytes.HasPrefix(content, []byte("%PDF-1.7\n")) || start < 0 || !bytes.HasSuffix(content, []byte("%%EOF\n")) {
		t.Fatal("not a PDF")
	}
	table, err := strconv.Atoi(strings.TrimSpace(string(content[start+10 : len(content)-6])))
	if err != nil || !bytes.HasPrefix(content[table:], []byte("xref\n0 ")) {
		t.Fatalf("wrong startxref: %v", err)
	}
	for i, entry := range regexp.MustCompile(`(\d{10}) 00000 n `).FindAllSubmatch(content[table:start], -1) {
		offset, _ := strconv.Atoi(string(entry[1]))
		if !bytes.HasPrefix(content[offset:], []byte(strconv.Itoa(i+1)+" 0 obj\n")) {
			t.Fatalf("object %d is not at %d", i+1, offset)
		}
	}
	var streams strings.Builder
	for _, match := range regexp.MustCompile(`/Length (\d+) /Filter /FlateDecode [^\n]*>>\nstream\n`).FindAllSubmatchIndex(content, -1) {
		length, _ := strconv.Atoi(string(content[match[2]:match[3]]))
		reader, err := zlib.NewReader(bytes.NewReader(content[match[1] : match[1]+length]))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(raw, []byte{0, 1, 0, 0}) { // не шрифт
			streams.Write(raw)
		}
	}
	return streams.String()
}

func TestReportPDF(t *testing.T) {
	pages := regexp.MustCompile(`/Type /Page /Parent`)
	for _, fixes := range []int{0, 1, 12} {
		content, err := sampleReport(fixes).PDF()
		if err != nil {
			t.Fatal(err)
		}
		if len(content) > 400_000 {
			t.Errorf("%d fixes take %d bytes", fixes, len(content))
		}
		count := len(pages.FindAll(content, -1))
		if count < 2 || count > 2+(fixes+1)/2 {
			t.Errorf("%d fixes take %d pages", fixes, count)
		}
		// Контакт є на кожній сторінці, а в кінці ще раз, якщо лишилося місце.
		if links := bytes.Count(content, []byte("/URI (https://t.me/example)")); links != count && links != count+1 {
			t.Errorf("%d contact links on %d pages", links, count)
		}
		if fixes > 0 && !bytes.Contains(content, []byte("/URI (https://example.com/%D0%BA%D0%B0%D1%82%D0%B0%D0%BB%D0%BE%D0%B3/%28")) {
			t.Error("addresses are not links")
		}
		if text := readPDF(t, content); !strings.Contains(text, "<0043>") && !strings.Contains(text, "<0441>") || !strings.Contains(text, "] TJ ET") {
			t.Error("the text cannot be searched")
		}
	}
}

func TestReportWithoutScore(t *testing.T) {
	report := sampleReport(0)
	report.Result.Score, report.Result.After, report.Result.Fixes, report.Result.Reviews, report.Result.Tiles = nil, nil, nil, nil, nil
	report.Contact, report.Bot = "", ""
	content, err := report.PDF()
	if err != nil {
		t.Fatal(err)
	}
	readPDF(t, content)
}

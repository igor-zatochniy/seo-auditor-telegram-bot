//go:build integration

package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/auditor"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/pulse"
)

// TestWithRealAuditor проходить увесь шлях зі справжнім SEO Auditor: від адреси в чаті до
// оцінки, правок, файлу й сторожа. Запуск: AUDITOR_URL, AUDITOR_TOKEN і E2E_SITE; з E2E_OUT
// усі повідомлення лишаються у файлах, щоб подивитися на них очима.
func TestWithRealAuditor(t *testing.T) {
	address, site := os.Getenv("AUDITOR_URL"), os.Getenv("E2E_SITE")
	if address == "" || site == "" {
		t.Skip("AUDITOR_URL and E2E_SITE are not set")
	}
	b := start(t, auditor.NewClient(address, os.Getenv("AUDITOR_TOKEN")), func(b *bench) {
		b.app.pace.Progress, b.app.pace.Refresh = 300*time.Millisecond, 600*time.Millisecond
		b.app.watcher = pulse.NewTestChecker(http.DefaultTransport)
	})
	b.claim(t)
	const limit = 3 * time.Minute
	b.telegram.write(owner, site)
	result := b.telegram.waitFor(t, limit, owner, " зі 100")
	b.telegram.press(result, result.button("Стежити за сайтом"))
	b.telegram.waitFor(t, limit, owner, "Стежу за")
	var screens []*chatMessage
	current := result
	b.telegram.press(current, current.button("Що виправити першим"))
	for number := 0; ; number++ {
		var next *chatMessage
		for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if next = b.telegram.wait(t, owner, "Що зробити.</b>"); strings.HasSuffix(next.button("Завдання для виконавця"), fmt.Sprintf(":%d", number)) {
				break
			}
		}
		screens = append(screens, next)
		current = next
		b.telegram.press(current, current.button("Завдання для виконавця"))
		if current.button("Наступна ›") == "" {
			break
		}
		b.telegram.press(current, current.button("Наступна ›"))
	}
	b.telegram.press(result, result.button("Звіт PDF"))
	document := b.telegram.waitFor(t, limit, owner, "Звіт у PDF")
	b.telegram.press(document, document.button("Усі адреси для розробника"))
	file := b.telegram.waitFor(t, limit, owner, "Повний звіт")
	if len(file.Content) < 1000 {
		t.Fatalf("report file has %d bytes", len(file.Content))
	}
	b.telegram.write(owner, "/sites")
	b.telegram.waitFor(t, limit, owner, "Стежу за 1")
	t.Logf("%s: %d fixes", site, len(screens))

	out := os.Getenv("E2E_OUT")
	if out == "" {
		return
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	type saved struct {
		Name     string `json:"name"`
		Text     string `json:"text"`
		Keyboard any    `json:"keyboard"`
		Photo    bool   `json:"photo"`
		File     string `json:"file"`
	}
	var list []saved
	add := func(name string, message *chatMessage) {
		if message.Photo != nil {
			if err := os.WriteFile(filepath.Join(out, name+".png"), message.Photo, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if message.Content != nil {
			if err := os.WriteFile(filepath.Join(out, message.File), message.Content, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		list = append(list, saved{name, message.Text, message.Keyboard, message.Photo != nil, message.File})
	}
	add("result", result)
	for i, screen := range screens {
		add(fmt.Sprintf("fix-%d", i+1), screen)
	}
	b.telegram.mu.Lock()
	defer b.telegram.mu.Unlock()
	for i, message := range b.telegram.messages {
		if !message.Deleted {
			add(fmt.Sprintf("chat-%02d", i), message)
		}
	}
	raw, err := json.MarshalIndent(list, "", " ")
	if err == nil {
		err = os.WriteFile(filepath.Join(out, "messages.json"), raw, 0o644)
	}
	if err != nil {
		t.Fatal(err)
	}
}

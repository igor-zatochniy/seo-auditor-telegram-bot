//go:build integration

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/config"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/pulse"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/store"
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/telegram"
)

// chatMessage — повідомлення так, як його бачить людина в чаті.
type chatMessage struct {
	ID       int64
	Chat     int64
	Text     string
	Photo    []byte
	File     string
	Content  []byte
	Keyboard telegram.Keyboard
	Silent   bool
	Deleted  bool
	Edits    int
}

func (m *chatMessage) button(text string) string {
	for _, row := range m.Keyboard {
		for _, button := range row {
			if button.Text == text {
				return button.Data
			}
		}
	}
	return ""
}

// fakeTelegram — Bot API у пам'яті: приймає повідомлення бота й підкидає йому відповіді людей.
type fakeTelegram struct {
	// username — нікнейм людини, яка натискає кнопки; порожній, якщо його немає.
	username string
	mu       sync.Mutex
	server   *httptest.Server
	updates  []telegram.Update
	nextID   int64
	messages []*chatMessage
	answers  []string
	avatars  [][]byte
	// refuse повертає код і опис відмови для методу; 0 — прийняти.
	refuse func(method string, chat int64) (int, string)
}

func newFakeTelegram(t *testing.T) *fakeTelegram {
	fake := &fakeTelegram{nextID: 100}
	fake.server = httptest.NewServer(http.HandlerFunc(fake.serve))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *fakeTelegram) serve(w http.ResponseWriter, r *http.Request) {
	method := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
	params := map[string]json.RawMessage{}
	var photo, content, avatar []byte
	file := ""
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		if err := r.ParseMultipartForm(64 << 20); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		for name, values := range r.MultipartForm.Value {
			if json.Valid([]byte(values[0])) {
				params[name] = json.RawMessage(values[0])
			} else {
				raw, _ := json.Marshal(values[0])
				params[name] = raw
			}
		}
		for name, files := range r.MultipartForm.File {
			opened, _ := files[0].Open()
			raw, _ := io.ReadAll(opened)
			switch name {
			case "photo":
				photo = raw
			case "avatar":
				avatar = raw
			default:
				content, file = raw, files[0].Filename
			}
		}
	} else if err := json.NewDecoder(r.Body).Decode(&params); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	text := func(name string) string {
		var value string
		_ = json.Unmarshal(params[name], &value)
		return value
	}
	number := func(name string) int64 {
		var value int64
		if json.Unmarshal(params[name], &value) != nil {
			_, _ = fmt.Sscan(text(name), &value)
		}
		return value
	}
	reply := func(result any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": result})
	}
	reject := func(code int, description string) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": code, "description": description})
	}
	if method == "getUpdates" {
		offset, deadline := number("offset"), time.Now().Add(100*time.Millisecond)
		for {
			f.mu.Lock()
			var fresh []telegram.Update
			for _, update := range f.updates {
				if update.ID >= offset {
					fresh = append(fresh, update)
				}
			}
			f.mu.Unlock()
			if len(fresh) > 0 || time.Now().After(deadline) {
				reply(fresh)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse != nil {
		if code, description := f.refuse(method, number("chat_id")); code != 0 {
			reject(code, description)
			return
		}
	}
	var markup struct {
		Rows telegram.Keyboard `json:"inline_keyboard"`
	}
	_ = json.Unmarshal(params["reply_markup"], &markup)
	find := func() *chatMessage {
		for _, message := range f.messages {
			if message.ID == number("message_id") && !message.Deleted {
				return message
			}
		}
		return nil
	}
	switch method {
	case "getMe":
		reply(telegram.User{ID: 1, Username: "seo_auditor_bot"})
	case "getUserProfilePhotos":
		reply(map[string]any{"total_count": len(f.avatars)})
	case "setMyProfilePhoto":
		if string(params["photo"]) != `{"photo":"attach://avatar","type":"static"}` {
			reject(400, "Bad Request: wrong photo")
			return
		}
		f.avatars = append(f.avatars, avatar)
		reply(true)
	case "sendMessage", "sendPhoto", "sendDocument":
		f.nextID++
		message := &chatMessage{ID: f.nextID, Chat: number("chat_id"), Text: text("text") + text("caption"), Photo: photo, File: file, Content: content, Keyboard: markup.Rows, Silent: string(params["disable_notification"]) == "true"}
		if len([]rune(message.Text)) > 4096 || photo != nil && len([]rune(message.Text)) > telegram.CaptionLimit+100 || strings.Count(message.Text, "<b>") != strings.Count(message.Text, "</b>") {
			reject(400, "Bad Request: message is too long or can't parse entities")
			return
		}
		f.messages = append(f.messages, message)
		reply(map[string]any{"message_id": message.ID})
	case "editMessageText", "editMessageMedia", "editMessageReplyMarkup":
		message := find()
		if message == nil {
			reject(400, "Bad Request: message to edit not found")
			return
		}
		switch method {
		case "editMessageText":
			if message.Text == text("text") {
				reject(400, "Bad Request: message is not modified")
				return
			}
			message.Text = text("text")
		case "editMessageMedia":
			var media struct {
				Caption string `json:"caption"`
			}
			_ = json.Unmarshal(params["media"], &media)
			message.Text, message.Photo = media.Caption, photo
		}
		message.Keyboard = markup.Rows
		message.Edits++
		reply(true)
	case "deleteMessage":
		if message := find(); message != nil {
			message.Deleted = true
		}
		reply(true)
	case "answerCallbackQuery":
		f.answers = append(f.answers, text("text"))
		reply(true)
	default:
		reply(true)
	}
}

func (f *fakeTelegram) push(update telegram.Update) {
	f.mu.Lock()
	defer f.mu.Unlock()
	update.ID = int64(len(f.updates) + 1)
	f.updates = append(f.updates, update)
}

func (f *fakeTelegram) write(chat int64, text string) {
	kind := "private"
	if chat < 0 {
		kind = "supergroup"
	}
	f.push(telegram.Update{Message: &telegram.Message{ID: 1, Chat: telegram.Chat{ID: chat, Type: kind}, From: &telegram.User{ID: max(chat, -chat)}, Text: text}})
}

func (f *fakeTelegram) press(message *chatMessage, data string) {
	shown := &telegram.Message{ID: message.ID, Chat: telegram.Chat{ID: message.Chat, Type: "private"}}
	if message.Photo != nil {
		shown.Photo = []json.RawMessage{[]byte(`{}`)}
	}
	f.push(telegram.Update{Callback: &telegram.Callback{ID: "press", From: telegram.User{ID: message.Chat, FirstName: "Олена", LastName: "<Коваль>", Username: f.username}, Message: shown, Data: data}})
}

// wait повертає останнє видиме повідомлення чату з таким текстом.
func (f *fakeTelegram) wait(t *testing.T, chat int64, part string) *chatMessage {
	t.Helper()
	return f.waitFor(t, 10*time.Second, chat, part)
}

func (f *fakeTelegram) waitFor(t *testing.T, limit time.Duration, chat int64, part string) *chatMessage {
	t.Helper()
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		f.mu.Lock()
		for i := len(f.messages) - 1; i >= 0; i-- {
			if message := f.messages[i]; message.Chat == chat && !message.Deleted && strings.Contains(message.Text, part) {
				seen := *message
				f.mu.Unlock()
				return &seen
			}
		}
		f.mu.Unlock()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var texts []string
	for _, message := range f.messages {
		texts = append(texts, fmt.Sprintf("%d: %q", message.Chat, message.Text))
	}
	t.Fatalf("chat %d has no message with %q; messages:\n%s", chat, part, strings.Join(texts, "\n"))
	return nil
}

func (f *fakeTelegram) count(chat int64) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, message := range f.messages {
		if message.Chat == chat {
			count++
		}
	}
	return count
}

// fakeSites — відповіді сторожа; їх можна міняти під час тесту.
type fakeSites struct {
	mu    sync.Mutex
	looks map[string]pulse.Result
}

func (f *fakeSites) set(address string, result pulse.Result) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.looks == nil {
		f.looks = map[string]pulse.Result{}
	}
	f.looks[address] = result
}

func (f *fakeSites) Check(_ context.Context, address string) pulse.Result {
	f.mu.Lock()
	defer f.mu.Unlock()
	if result, known := f.looks[address]; known {
		if result.State == pulse.Up && result.Final == "" {
			result.Final = address
		}
		return result
	}
	return pulse.Result{State: pulse.Up, Code: 200, Final: address}
}

func testDatabase(t *testing.T) *store.Store {
	t.Helper()
	address := os.Getenv("INTEGRATION_DATABASE_URL")
	if address == "" {
		t.Skip("INTEGRATION_DATABASE_URL is not set")
	}
	ctx := t.Context()
	admin, err := pgx.Connect(ctx, address)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("bot_test_%d", time.Now().UnixNano())
	if _, err = admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	cfg := admin.Config()
	target := fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", cfg.User, cfg.Password, cfg.Host, cfg.Port, name)
	database, err := store.Open(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		database.Close()
		_, _ = admin.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)")
		_ = admin.Close(context.Background())
	})
	return database
}

const ownerCode = "test-owner-code-0123456789"

type bench struct {
	app      *App
	telegram *fakeTelegram
	sites    *fakeSites
	store    *store.Store
	online   bool
	stop     func()
}

func testConfig() config.Config {
	return config.Config{OwnerCode: ownerCode, ProgramURL: "https://example.com/program", ContactURL: "https://t.me/example",
		Owner: config.Limits{Pages: 500, Sites: 50}, Guest: config.Limits{Pages: 200, Checks: 3, Sites: 2}}
}

// start запускає справжнього бота з підробленими Telegram, сайтами й SEO Auditor.
func start(t *testing.T, engine Engine, tune func(*bench)) *bench {
	t.Helper()
	b := &bench{telegram: newFakeTelegram(t), sites: &fakeSites{}, store: testDatabase(t), online: true}
	pace := Pace{Poll: time.Second, Progress: 20 * time.Millisecond, Refresh: 40 * time.Millisecond, Queue: 30 * time.Millisecond, Pulse: 60 * time.Millisecond, Again: 30 * time.Millisecond, Audit: time.Minute, Turn: time.Minute}
	b.app = New(testConfig(), pace, b.store, telegram.New(b.telegram.server.URL, "token"), engine, b.sites, func(context.Context) bool { return b.online })
	if tune != nil {
		tune(b)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := b.app.Run(ctx); err != nil {
			t.Errorf("bot stopped: %v", err)
		}
	}()
	var once sync.Once
	b.stop = func() { once.Do(func() { cancel(); <-done }) }
	t.Cleanup(b.stop)
	return b
}

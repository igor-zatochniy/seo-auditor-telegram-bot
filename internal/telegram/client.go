// Package telegram — невеликий клієнт Bot API: рівно ті методи, які потрібні боту.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// CaptionLimit — найдовший підпис під фото, який приймає Telegram.
const CaptionLimit = 1024

type Client struct {
	endpoint, token string
	http            *http.Client
}

func New(endpoint, token string) *Client {
	return &Client{endpoint: strings.TrimRight(endpoint, "/"), token: token, http: &http.Client{Timeout: 90 * time.Second}}
}

// Error — відмова Telegram. RetryAfter ненульовий, якщо повідомлень забагато.
type Error struct {
	Code        int
	Description string
	RetryAfter  time.Duration
}

func (e *Error) Error() string { return fmt.Sprintf("telegram: %d %s", e.Code, e.Description) }

// Gone — чат більше недоступний: бота заблоковано, вилучено з групи або чат видалено.
func Gone(err error) bool {
	var failure *Error
	if !errors.As(err, &failure) {
		return false
	}
	return failure.Code == http.StatusForbidden || failure.Code == http.StatusBadRequest &&
		(strings.Contains(failure.Description, "chat not found") || strings.Contains(failure.Description, "upgraded to a supergroup"))
}

// Unchanged — повідомлення вже виглядає саме так.
func Unchanged(err error) bool {
	var failure *Error
	return errors.As(err, &failure) && strings.Contains(failure.Description, "message is not modified")
}

// Rejected — Telegram не прийме цей самий запит і вдруге.
func Rejected(err error) bool {
	var failure *Error
	return errors.As(err, &failure) && failure.Code >= 400 && failure.Code < 500 && failure.Code != http.StatusTooManyRequests
}

// RetryAfter каже, скільки Telegram просить зачекати.
func RetryAfter(err error) time.Duration {
	var failure *Error
	if errors.As(err, &failure) {
		return failure.RetryAfter
	}
	return 0
}

type file struct {
	field, name string
	content     []byte
}

func (c *Client) call(ctx context.Context, method string, params map[string]any, upload *file, result any) error {
	var body bytes.Buffer
	contentType := "application/json"
	if upload == nil {
		if err := json.NewEncoder(&body).Encode(params); err != nil {
			return fmt.Errorf("telegram %s: %w", method, err)
		}
	} else {
		form := multipart.NewWriter(&body)
		for name, value := range params {
			text, isText := value.(string)
			if !isText {
				raw, err := json.Marshal(value)
				if err != nil {
					return fmt.Errorf("telegram %s: %w", method, err)
				}
				text = string(raw)
			}
			if err := form.WriteField(name, text); err != nil {
				return fmt.Errorf("telegram %s: %w", method, err)
			}
		}
		part, err := form.CreateFormFile(upload.field, upload.name)
		if err == nil {
			_, err = part.Write(upload.content)
		}
		if err == nil {
			err = form.Close()
		}
		if err != nil {
			return fmt.Errorf("telegram %s: %w", method, err)
		}
		contentType = form.FormDataContentType()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+"/bot"+c.token+"/"+method, &body)
	if err != nil {
		return c.hide(method, err)
	}
	request.Header.Set("Content-Type", contentType)
	response, err := c.http.Do(request)
	if err != nil {
		return c.hide(method, err)
	}
	defer func() { _ = response.Body.Close() }()
	var answer struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		Description string          `json:"description"`
		ErrorCode   int             `json:"error_code"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 16<<20)).Decode(&answer); err != nil {
		return fmt.Errorf("telegram %s: status %d: %w", method, response.StatusCode, err)
	}
	if !answer.OK {
		return &Error{Code: answer.ErrorCode, Description: answer.Description, RetryAfter: time.Duration(answer.Parameters.RetryAfter) * time.Second}
	}
	if result == nil {
		return nil
	}
	return json.Unmarshal(answer.Result, result)
}

// hide прибирає токен бота з помилок мережі: у них є адреса запиту.
func (c *Client) hide(method string, err error) error {
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	return fmt.Errorf("telegram %s: %s", method, strings.ReplaceAll(err.Error(), c.token, "***"))
}

type User struct {
	ID           int64  `json:"id"`
	FirstName    string `json:"first_name"`
	LastName     string `json:"last_name"`
	Username     string `json:"username"`
	LanguageCode string `json:"language_code"`
}

type Chat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

func (c Chat) Private() bool { return c.Type == "private" }

type Message struct {
	ID              int64             `json:"message_id"`
	Chat            Chat              `json:"chat"`
	From            *User             `json:"from"`
	Text            string            `json:"text"`
	Caption         string            `json:"caption"`
	Photo           []json.RawMessage `json:"photo"`
	MigrateToChatID int64             `json:"migrate_to_chat_id"`
}

type Callback struct {
	ID      string   `json:"id"`
	From    User     `json:"from"`
	Message *Message `json:"message"`
	Data    string   `json:"data"`
}

type Membership struct {
	Chat   Chat `json:"chat"`
	Member struct {
		Status string `json:"status"`
	} `json:"new_chat_member"`
}

type Update struct {
	ID         int64       `json:"update_id"`
	Message    *Message    `json:"message"`
	Callback   *Callback   `json:"callback_query"`
	Membership *Membership `json:"my_chat_member"`
}

// ChatID — чат, у якому щось сталося; 0, якщо оновлення боту не цікаве.
func (u Update) ChatID() int64 {
	switch {
	case u.Message != nil:
		return u.Message.Chat.ID
	case u.Callback != nil && u.Callback.Message != nil:
		return u.Callback.Message.Chat.ID
	case u.Membership != nil:
		return u.Membership.Chat.ID
	}
	return 0
}

func (c *Client) Me(ctx context.Context) (User, error) {
	var me User
	err := c.call(ctx, "getMe", map[string]any{}, nil, &me)
	return me, err
}

// Updates чекає нових повідомлень до wait. offset підтверджує всі попередні.
func (c *Client) Updates(ctx context.Context, offset int64, wait time.Duration) ([]Update, error) {
	var updates []Update
	err := c.call(ctx, "getUpdates", map[string]any{"offset": offset, "timeout": int(wait.Seconds()), "limit": 100,
		"allowed_updates": []string{"message", "callback_query", "my_chat_member"}}, nil, &updates)
	return updates, err
}

// Button — кнопка під повідомленням: з дією Data або з посиланням URL.
type Button struct {
	Text  string `json:"text"`
	Data  string `json:"callback_data,omitempty"`
	URL   string `json:"url,omitempty"`
	Style string `json:"style,omitempty"`
}

// Primary робить кнопку синьою: на екрані вона одна, це наступний крок.
// Застосунки, які не знають кольорів, показують звичайну.
func (b Button) Primary() Button {
	b.Style = "primary"
	return b
}

type Keyboard [][]Button

// Outgoing — повідомлення бота. З картинкою Text стає підписом під нею.
type Outgoing struct {
	Text     string
	Photo    []byte
	Keyboard Keyboard
	Silent   bool
}

func (m Outgoing) params(chat int64) map[string]any {
	params := map[string]any{"chat_id": chat, "parse_mode": "HTML"}
	if m.Silent {
		params["disable_notification"] = true
	}
	if len(m.Keyboard) > 0 {
		params["reply_markup"] = map[string]any{"inline_keyboard": m.Keyboard}
	}
	return params
}

func (c *Client) Send(ctx context.Context, chat int64, message Outgoing) (int64, error) {
	var sent Message
	params := message.params(chat)
	if message.Photo != nil {
		params["caption"] = message.Text
		err := c.call(ctx, "sendPhoto", params, &file{"photo", "card.png", message.Photo}, &sent)
		return sent.ID, err
	}
	params["text"] = message.Text
	params["link_preview_options"] = map[string]any{"is_disabled": true}
	err := c.call(ctx, "sendMessage", params, nil, &sent)
	return sent.ID, err
}

// Edit змінює повідомлення на місці. Фото можна замінити лише фото, а текст — текстом.
func (c *Client) Edit(ctx context.Context, chat, message int64, next Outgoing) error {
	params := next.params(chat)
	params["message_id"] = message
	if next.Photo != nil {
		delete(params, "parse_mode")
		params["media"] = map[string]any{"type": "photo", "media": "attach://photo", "caption": next.Text, "parse_mode": "HTML"}
		return c.call(ctx, "editMessageMedia", params, &file{"photo", "card.png", next.Photo}, nil)
	}
	params["text"] = next.Text
	params["link_preview_options"] = map[string]any{"is_disabled": true}
	return c.call(ctx, "editMessageText", params, nil, nil)
}

func (c *Client) EditKeyboard(ctx context.Context, chat, message int64, keyboard Keyboard) error {
	return c.call(ctx, "editMessageReplyMarkup", map[string]any{"chat_id": chat, "message_id": message, "reply_markup": map[string]any{"inline_keyboard": keyboard}}, nil, nil)
}

func (c *Client) Delete(ctx context.Context, chat, message int64) error {
	return c.call(ctx, "deleteMessage", map[string]any{"chat_id": chat, "message_id": message}, nil, nil)
}

func (c *Client) SendFile(ctx context.Context, chat int64, name string, content []byte, caption string, keyboard Keyboard) error {
	params := map[string]any{"chat_id": strconv.FormatInt(chat, 10), "caption": caption, "parse_mode": "HTML"}
	if len(keyboard) > 0 {
		params["reply_markup"] = map[string]any{"inline_keyboard": keyboard}
	}
	return c.call(ctx, "sendDocument", params, &file{"document", name, content}, nil)
}

// Answer прибирає годинник із кнопки; text з'являється вгорі чату на кілька секунд.
func (c *Client) Answer(ctx context.Context, callback, text string) error {
	return c.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": callback, "text": text}, nil, nil)
}

// Typing показує, що бот готує файл або картинку.
func (c *Client) Typing(ctx context.Context, chat int64, action string) error {
	return c.call(ctx, "sendChatAction", map[string]any{"chat_id": chat, "action": action}, nil, nil)
}

// HasPhoto каже, чи є в бота аватар.
func (c *Client) HasPhoto(ctx context.Context, bot int64) (bool, error) {
	var photos struct {
		Total int `json:"total_count"`
	}
	err := c.call(ctx, "getUserProfilePhotos", map[string]any{"user_id": bot, "limit": 1}, nil, &photos)
	return photos.Total > 0, err
}

// SetPhoto ставить аватар бота; Telegram приймає лише JPEG.
func (c *Client) SetPhoto(ctx context.Context, picture []byte) error {
	return c.call(ctx, "setMyProfilePhoto", map[string]any{"photo": map[string]any{"type": "static", "photo": "attach://avatar"}}, &file{"avatar", "avatar.jpg", picture}, nil)
}

type Command struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

// Profile — меню команд і тексти, які видно до першого /start.
type Profile struct {
	Commands           []Command
	About, Description string
}

func (c *Client) SetProfile(ctx context.Context, profile Profile) error {
	return errors.Join(
		c.call(ctx, "setMyCommands", map[string]any{"commands": profile.Commands}, nil, nil),
		c.call(ctx, "setMyShortDescription", map[string]any{"short_description": profile.About}, nil, nil),
		c.call(ctx, "setMyDescription", map[string]any{"description": profile.Description}, nil, nil),
	)
}

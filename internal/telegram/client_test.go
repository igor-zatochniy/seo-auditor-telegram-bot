package telegram

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func answer(t *testing.T, body string) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
	t.Cleanup(server.Close)
	return New(server.URL, "123:secret")
}

func TestErrorsAreClassified(t *testing.T) {
	for _, test := range []struct {
		body                      string
		gone, unchanged, rejected bool
		retry                     time.Duration
	}{
		{`{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`, true, false, true, 0},
		{`{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`, true, false, true, 0},
		{`{"ok":false,"error_code":400,"description":"Bad Request: message is not modified: ..."}`, false, true, true, 0},
		{`{"ok":false,"error_code":400,"description":"Bad Request: message to edit not found"}`, false, false, true, 0},
		{`{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":7}}`, false, false, false, 7 * time.Second},
		{`{"ok":false,"error_code":502,"description":"Bad Gateway"}`, false, false, false, 0},
		{`<html>502</html>`, false, false, false, 0},
	} {
		_, err := answer(t, test.body).Send(context.Background(), 1, Outgoing{Text: "x"})
		if err == nil || Gone(err) != test.gone || Unchanged(err) != test.unchanged || Rejected(err) != test.rejected || RetryAfter(err) != test.retry {
			t.Errorf("%s: gone %v, unchanged %v, rejected %v, retry %v", test.body, Gone(err), Unchanged(err), Rejected(err), RetryAfter(err))
		}
	}
}

func TestTokenStaysOutOfErrors(t *testing.T) {
	client := New("http://127.0.0.1:1", "123:secret")
	if _, err := client.Me(context.Background()); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("error = %v", err)
	}
}

func TestEditReplacesPhotoWithCaption(t *testing.T) {
	var media, photo string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
		}
		media = r.FormValue("media")
		if file, _, err := r.FormFile("photo"); err == nil {
			raw := make([]byte, 8)
			n, _ := file.Read(raw)
			photo = string(raw[:n])
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer server.Close()
	if err := New(server.URL, "t").Edit(context.Background(), 1, 2, Outgoing{Text: "<b>Підпис</b>", Photo: []byte("png")}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(media, `"attach://photo"`) || !strings.Contains(media, `"parse_mode":"HTML"`) || photo != "png" {
		t.Fatalf("media = %s, photo = %q", media, photo)
	}
}

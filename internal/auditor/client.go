package auditor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

var (
	// ErrBusy — SEO Auditor робить один аудит за раз, і він ще триває.
	ErrBusy = errors.New("auditor is busy")
	// ErrNotReady — підсумок ще рахується або аудит не завершився.
	ErrNotReady = errors.New("audit result is not ready")
	ErrNotFound = errors.New("audit not found")
)

// RejectedError — SEO Auditor відмовився від адреси; Message можна показати людині.
type RejectedError struct{ Message string }

func (e *RejectedError) Error() string { return "auditor rejected the address: " + e.Message }

// SEO Auditor приймає лише запити, адресовані власному комп'ютеру. Бот працює поруч
// у тій самій закритій мережі Docker, тому називає цей хост і підтверджує себе ключем.
const localAuthority = "127.0.0.1:8080"

const maxReportBytes = 64 << 20

type Client struct {
	base, token string
	http        *http.Client
}

func NewClient(base, token string) *Client {
	return &Client{base: strings.TrimRight(base, "/"), token: token, http: &http.Client{Timeout: 3 * time.Minute}}
}

func (c *Client) do(ctx context.Context, method, path string, body any) (*http.Response, error) {
	var payload io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		payload = bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, payload)
	if err != nil {
		return nil, err
	}
	request.Host = localAuthority
	request.Header.Set("Authorization", "Bearer "+c.token)
	if method != http.MethodGet {
		request.Header.Set("Origin", "http://"+localAuthority)
		request.Header.Set("X-SEO-Auditor-Request", "1")
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, fmt.Errorf("auditor is unavailable: %w", err)
	}
	if response.StatusCode < 300 {
		return response, nil
	}
	defer func() { _ = response.Body.Close() }()
	var failure struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&failure)
	switch code := failure.Error.Code; {
	case code == "audit_active" || code == "submission_active":
		return nil, ErrBusy
	case code == "audit_running":
		return nil, ErrNotReady
	case response.StatusCode == http.StatusNotFound:
		return nil, ErrNotFound
	case code == "invalid_site" || code == "invalid_urls":
		return nil, &RejectedError{Message: failure.Error.Message}
	default:
		return nil, fmt.Errorf("auditor answered %d %s", response.StatusCode, code)
	}
}

func (c *Client) decode(ctx context.Context, method, path string, body, result any) error {
	response, err := c.do(ctx, method, path, body)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if result == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, maxReportBytes)).Decode(result); err != nil {
		return fmt.Errorf("decode auditor answer: %w", err)
	}
	return nil
}

func (c *Client) Ready(ctx context.Context) error {
	return c.decode(ctx, http.MethodGet, "/readyz", nil, nil)
}

// Reach відкриває одну сторінку сайту самим SEO Auditor. Він виходить в інтернет через власний
// фаєрвол, тому відповідь боту чи серверу ще не означає, що сайти відкриваються і йому.
func (c *Client) Reach(ctx context.Context, address string) error {
	run, err := c.Start(ctx, address, 1, false)
	if err != nil {
		return err
	}
	defer func() {
		// Пробний аудит не лишаємо в історії, навіть якщо час на перевірку вийшов.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		_ = c.Cancel(ctx, run)
		for c.Delete(ctx, run) != nil && ctx.Err() == nil {
			time.Sleep(time.Second)
		}
	}()
	for {
		report, err := c.Report(ctx, run)
		if err == nil {
			for _, section := range report.Overview.Sections {
				for _, page := range section.Pages {
					if page.Code > 0 {
						return nil
					}
				}
			}
			return fmt.Errorf("auditor cannot open %s", address)
		}
		if !errors.Is(err, ErrNotReady) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// Start запускає обхід сайту й повертає номер аудиту. Обережна швидкість — до 4 запитів на
// секунду: чужий сайт не помітить навантаження.
func (c *Client) Start(ctx context.Context, address string, pages int, fast bool) (string, error) {
	speed := "careful"
	if fast {
		speed = "max"
	}
	body := map[string]any{"mode": "site", "speed": speed, "site": map[string]any{
		"root_url": address, "max_pages": pages, "max_depth": 100,
		"use_sitemaps": true, "skip_variants": true, "check_resources": true,
	}}
	var started struct {
		ID string `json:"id"`
	}
	if err := c.decode(ctx, http.MethodPost, "/api/audits", body, &started); err != nil {
		return "", err
	}
	return started.ID, nil
}

func (c *Client) Progress(ctx context.Context, id string) (Progress, error) {
	var progress Progress
	err := c.decode(ctx, http.MethodGet, "/api/audits/"+id+"/progress", nil, &progress)
	return progress, err
}

func (c *Client) Report(ctx context.Context, id string) (*Report, error) {
	var report Report
	if err := c.decode(ctx, http.MethodGet, "/api/audits/"+id+"/overview", nil, &report); err != nil {
		return nil, err
	}
	if report.Overview == nil {
		return nil, ErrNotReady
	}
	return &report, nil
}

func (c *Client) Cancel(ctx context.Context, id string) error {
	return c.decode(ctx, http.MethodPost, "/api/audits/"+id+"/cancel", struct{}{}, nil)
}

// Resume продовжує перерваний обхід із того місця, де він зупинився.
func (c *Client) Resume(ctx context.Context, id string) error {
	return c.decode(ctx, http.MethodPost, "/api/audits/"+id+"/resume", struct{}{}, nil)
}

func (c *Client) Delete(ctx context.Context, id string) error {
	err := c.decode(ctx, http.MethodDelete, "/api/audits/"+id, struct{}{}, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// Export завантажує готовий файл: issues-html або issues-csv.
func (c *Client) Export(ctx context.Context, id, format string, limit int64) ([]byte, error) {
	response, err := c.do(ctx, http.MethodGet, "/api/audits/"+id+"/export/"+format, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	content, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read auditor file: %w", err)
	}
	if int64(len(content)) > limit {
		return nil, fmt.Errorf("auditor file is larger than %d bytes", limit)
	}
	return content, nil
}

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/plan"
)

// Стани аудиту в черзі бота.
const (
	Queued   = "queued"
	Running  = "running"
	Done     = "done"
	Failed   = "failed"
	Canceled = "canceled"
)

type Site struct {
	ID   int64
	Host string
	URL  string
}

// Site знаходить сайт або додає його. Адресу початку обходу оновлює: сайт міг переїхати на https.
func (s *Store) Site(ctx context.Context, host, address string) (Site, error) {
	site := Site{Host: host, URL: address}
	err := s.pool.QueryRow(ctx, "INSERT INTO sites(host,url) VALUES($1,$2) ON CONFLICT(host) DO UPDATE SET url=EXCLUDED.url RETURNING id", host, address).Scan(&site.ID)
	return site, err
}

func (s *Store) SiteByID(ctx context.Context, id int64) (Site, error) {
	site := Site{ID: id}
	err := s.pool.QueryRow(ctx, "SELECT host,url FROM sites WHERE id=$1", id).Scan(&site.Host, &site.URL)
	return site, err
}

// SiteByHost знаходить сайт, який хтось уже надсилав боту.
func (s *Store) SiteByHost(ctx context.Context, host string) (Site, error) {
	site := Site{Host: host}
	err := s.pool.QueryRow(ctx, "SELECT id,url FROM sites WHERE host=$1", host).Scan(&site.ID, &site.URL)
	return site, err
}

// LastFailure — чому не вдалася остання перевірка сайту. Порожньо, якщо вона вдалася або її не було.
func (s *Store) LastFailure(ctx context.Context, site int64) (string, error) {
	var reason string
	err := s.pool.QueryRow(ctx, `SELECT COALESCE((SELECT CASE WHEN status='failed' THEN reason ELSE '' END FROM audits
		WHERE site_id=$1 AND status IN ('done','failed') ORDER BY id DESC LIMIT 1),'')`, site).Scan(&reason)
	return reason, err
}

type Audit struct {
	ID       int64
	Site     Site
	URL      string
	Pages    int
	Priority int
	Status   string
	Run      string
	Reason   string
	Result   *plan.Result
	Changed  *plan.Result
	SinceRun string
	Started  *time.Time
	Finished *time.Time
	// Turn — початок теперішньої частини обходу, Spent — скільки тривали попередні.
	Turn  *time.Time
	Spent time.Duration
}

const auditColumns = `a.id,a.site_id,s.host,s.url,a.url,a.pages,a.priority,a.status,COALESCE(a.run_id::TEXT,''),a.reason,a.result,a.changed,COALESCE(a.since_run::TEXT,''),a.started_at,a.finished_at,a.turn_at,a.spent`

func scanAudit(row pgx.Row) (*Audit, error) {
	var audit Audit
	var result, changed []byte
	if err := row.Scan(&audit.ID, &audit.Site.ID, &audit.Site.Host, &audit.Site.URL, &audit.URL, &audit.Pages, &audit.Priority, &audit.Status, &audit.Run, &audit.Reason, &result, &changed,
		&audit.SinceRun, &audit.Started, &audit.Finished, &audit.Turn, &audit.Spent); err != nil {
		return nil, err
	}
	for _, part := range []struct {
		raw    []byte
		target **plan.Result
	}{{result, &audit.Result}, {changed, &audit.Changed}} {
		if part.raw == nil {
			continue
		}
		if err := json.Unmarshal(part.raw, part.target); err != nil {
			return nil, fmt.Errorf("decode audit %d: %w", audit.ID, err)
		}
	}
	return &audit, nil
}

func (s *Store) Audit(ctx context.Context, id int64) (*Audit, error) {
	return scanAudit(s.pool.QueryRow(ctx, "SELECT "+auditColumns+" FROM audits a JOIN sites s ON s.id=a.site_id WHERE a.id=$1", id))
}

// AuditOfRun — завершена перевірка за її номером у SEO Auditor.
func (s *Store) AuditOfRun(ctx context.Context, run string) (*Audit, error) {
	return scanAudit(s.pool.QueryRow(ctx, "SELECT "+auditColumns+" FROM audits a JOIN sites s ON s.id=a.site_id WHERE a.run_id=$1 AND a.status='done'", run))
}

// SaveResult замінює результат завершеної перевірки.
func (s *Store) SaveResult(ctx context.Context, id int64, result *plan.Result) error {
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return s.exec(ctx, "UPDATE audits SET result=$2 WHERE id=$1", id, raw)
}

// RecentAudit — готовий результат цього сайту, не старший за age і не менший за pages.
func (s *Store) RecentAudit(ctx context.Context, site int64, pages int, age time.Duration) (*Audit, error) {
	return scanAudit(s.pool.QueryRow(ctx, "SELECT "+auditColumns+` FROM audits a JOIN sites s ON s.id=a.site_id
		WHERE a.site_id=$1 AND a.status='done' AND a.finished_at>now()-$3::INTERVAL AND (a.pages>=$2 OR (a.result->>'page_limit') IS NULL)
		ORDER BY a.id DESC LIMIT 1`, site, pages, age))
}

// CountAsked — скільки перевірок чат попросив за останню добу.
func (s *Store) CountAsked(ctx context.Context, chat int64) (int, error) {
	var asked int
	err := s.pool.QueryRow(ctx, "SELECT COUNT(*) FROM waiters WHERE chat_id=$1 AND created_at>now()-INTERVAL '1 day'", chat).Scan(&asked)
	return asked, err
}

// QueueSize — скільки аудитів ще не зроблено.
func (s *Store) QueueSize(ctx context.Context) (int, error) {
	var size int
	err := s.pool.QueryRow(ctx, "SELECT COUNT(*) FROM audits WHERE status IN ('queued','running')").Scan(&size)
	return size, err
}

// Request ставить сайт у чергу або приєднує чат до аудиту, який уже чекає чи триває.
// chat 0 — плановий аудит: його ніхто не чекає просто зараз.
func (s *Store) Request(ctx context.Context, chat int64, site Site, pages, priority int) (int64, error) {
	var id int64
	err := s.tx(ctx, func(tx pgx.Tx) error {
		// Блокування рядка сайту не дає двом чатам створити два аудити одночасно.
		if _, err := tx.Exec(ctx, "SELECT 1 FROM sites WHERE id=$1 FOR UPDATE", site.ID); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, "SELECT id FROM audits WHERE site_id=$1 AND status IN ('queued','running')", site.ID).Scan(&id)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			err = tx.QueryRow(ctx, "INSERT INTO audits(site_id,url,pages,priority,planned) VALUES($1,$2,$3,$4,$5) RETURNING id", site.ID, site.URL, pages, priority, chat == 0).Scan(&id)
		case err == nil:
			_, err = tx.Exec(ctx, `UPDATE audits SET pages=CASE WHEN run_id IS NULL THEN GREATEST(pages,$2) ELSE pages END,priority=GREATEST(priority,$3),planned=planned OR $4 WHERE id=$1`, id, pages, priority, chat == 0)
		}
		if err != nil || chat == 0 {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO waiters(audit_id,chat_id) VALUES($1,$2) ON CONFLICT(audit_id,chat_id) DO NOTHING", id, chat)
		return err
	})
	return id, err
}

// inTurn — порядок черги: спершу ті, кого хтось чекає, серед них новий сайт власника, далі за
// часом. Призупинений аудит стає в кінець, тому довгий сайт не затримує решту.
func inTurn(audit string) string {
	return strings.ReplaceAll("ROW(@.priority>0,@.priority>1 AND @.run_id IS NULL,-EXTRACT(EPOCH FROM @.queued_at),-@.id)", "@", audit)
}

// Ahead — скільки аудитів буде раніше за цей, разом із тим, що триває.
func (s *Store) Ahead(ctx context.Context, id int64) (int, error) {
	var ahead int
	err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM audits o,audits a WHERE a.id=$1 AND a.status='queued' AND o.id<>a.id
		AND (o.status='running' OR o.status='queued' AND `+inTurn("o")+">"+inTurn("a")+")", id).Scan(&ahead)
	return ahead, err
}

// Line — хто стоїть у черзі за аудитом, який триває.
type Line struct {
	// Asked — сам аудит хтось чекає; інакше це планова перевірка.
	Asked bool
	// New — у черзі є сайт, який ще не починали; Any — є хоч хтось, кого чекають люди.
	New, Any bool
}

func (s *Store) Line(ctx context.Context, id int64) (Line, error) {
	var line Line
	err := s.pool.QueryRow(ctx, `SELECT a.priority>0,COALESCE(bool_or(o.run_id IS NULL),FALSE),COUNT(o.id)>0
		FROM audits a LEFT JOIN audits o ON o.id<>a.id AND o.status='queued' AND o.priority>0 WHERE a.id=$1 GROUP BY a.id`, id).Scan(&line.Asked, &line.New, &line.Any)
	return line, err
}

// Waiter — чат, який чекає на результат, і повідомлення з ходом перевірки.
type Waiter struct {
	Chat    int64
	Message int64
}

func (s *Store) Waiters(ctx context.Context, audit int64) ([]Waiter, error) {
	rows, err := s.pool.Query(ctx, "SELECT chat_id,COALESCE(message_id,0) FROM waiters WHERE audit_id=$1 ORDER BY created_at", audit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Waiter])
}

// SetWaiterMessage запам'ятовує повідомлення з ходом перевірки й повертає попереднє, якщо
// той самий сайт попросили ще раз.
func (s *Store) SetWaiterMessage(ctx context.Context, audit, chat, message int64) (int64, error) {
	var previous int64
	err := s.pool.QueryRow(ctx, `UPDATE waiters w SET message_id=$3 FROM (SELECT message_id FROM waiters WHERE audit_id=$1 AND chat_id=$2 FOR UPDATE) old
		WHERE w.audit_id=$1 AND w.chat_id=$2 RETURNING COALESCE(old.message_id,0)`, audit, chat, message).Scan(&previous)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return previous, err
}

// GiveUp прибирає чат з очікування. true — аудиту більше ніхто не чекає, і його можна зупинити.
func (s *Store) GiveUp(ctx context.Context, audit, chat int64) (idle bool, err error) {
	err = s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM waiters WHERE audit_id=$1 AND chat_id=$2", audit, chat); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT NOT planned AND NOT EXISTS(SELECT 1 FROM waiters WHERE audit_id=$1) FROM audits WHERE id=$1`, audit).Scan(&idle); err != nil || !idle {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE audits SET status='canceled',finished_at=now() WHERE id=$1 AND status IN ('queued','running')", audit)
		return err
	})
	return idle, err
}

// NextAudit — аудит, який уже триває (після перезапуску бота), або наступний у черзі.
func (s *Store) NextAudit(ctx context.Context) (*Audit, error) {
	return scanAudit(s.pool.QueryRow(ctx, "SELECT "+auditColumns+` FROM audits a JOIN sites s ON s.id=a.site_id WHERE a.status IN ('running','queued')
		ORDER BY a.status='running' DESC,`+inTurn("a")+" DESC LIMIT 1"))
}

func (s *Store) StartAudit(ctx context.Context, id int64, run string) (bool, error) {
	tag, err := s.pool.Exec(ctx, "UPDATE audits SET status='running',run_id=$2,started_at=now(),turn_at=now() WHERE id=$1 AND status='queued'", id, run)
	return tag.RowsAffected() == 1, err
}

// PauseAudit ставить розпочатий аудит у кінець черги; spent — скільки він уже тривав.
func (s *Store) PauseAudit(ctx context.Context, id int64, spent time.Duration) (bool, error) {
	tag, err := s.pool.Exec(ctx, "UPDATE audits SET status='queued',queued_at=now(),turn_at=NULL,spent=$2 WHERE id=$1 AND status='running'", id, spent)
	return tag.RowsAffected() == 1, err
}

// ContinueAudit повертає призупинений аудит до роботи.
func (s *Store) ContinueAudit(ctx context.Context, id int64) (bool, error) {
	tag, err := s.pool.Exec(ctx, "UPDATE audits SET status='running',turn_at=now() WHERE id=$1 AND status='queued' AND run_id IS NOT NULL", id)
	return tag.RowsAffected() == 1, err
}

// AuditStatus дозволяє помітити, що аудит скасували, доки він тривав.
func (s *Store) AuditStatus(ctx context.Context, id int64) (string, error) {
	var status string
	err := s.pool.QueryRow(ctx, "SELECT status FROM audits WHERE id=$1", id).Scan(&status)
	return status, err
}

// Outcome — чим закінчився аудит.
type Outcome struct {
	Status, Reason  string
	Result, Changed *plan.Result
	SinceRun        string
}

// Message — повідомлення, яке треба надіслати після запису в базу.
type Message struct {
	Chat int64
	Kind string
	Data []byte
}

// FinishAudit записує результат разом із повідомленнями про нього. false — аудит уже скасовано.
func (s *Store) FinishAudit(ctx context.Context, id int64, outcome Outcome, messages []Message) (bool, error) {
	encode := func(value *plan.Result) (any, error) {
		if value == nil {
			return nil, nil
		}
		return json.Marshal(value)
	}
	result, err := encode(outcome.Result)
	if err != nil {
		return false, err
	}
	changed, err := encode(outcome.Changed)
	if err != nil {
		return false, err
	}
	finished := false
	err = s.tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE audits SET status=$2,reason=$3,result=$4,changed=$5,since_run=NULLIF($6,'')::UUID,finished_at=now() WHERE id=$1 AND status IN ('running','queued')`,
			id, outcome.Status, outcome.Reason, result, changed, outcome.SinceRun)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		finished = true
		for _, message := range messages {
			if err := queue(ctx, tx, message.Chat, message.Kind, message.Data); err != nil {
				return err
			}
		}
		return nil
	})
	return finished, err
}

// Seen — що цей чат уже знає про сайт.
type Seen struct {
	Watched  bool
	Audit    int64
	Previous int64
}

func (s *Store) Seen(ctx context.Context, chat, site int64) (Seen, error) {
	var seen Seen
	err := s.pool.QueryRow(ctx, "SELECT watched,COALESCE(audit_id,0),COALESCE(prev_audit_id,0) FROM chat_sites WHERE chat_id=$1 AND site_id=$2", chat, site).Scan(&seen.Watched, &seen.Audit, &seen.Previous)
	if errors.Is(err, pgx.ErrNoRows) {
		return Seen{}, nil
	}
	return seen, err
}

// Show запам'ятовує, що чат побачив результат: наступного разу порівнюватимемо з ним.
func (s *Store) Show(ctx context.Context, chat int64, audit *Audit) error {
	return s.exec(ctx, `INSERT INTO chat_sites(chat_id,site_id,audit_id) VALUES($1,$2,$3) ON CONFLICT(chat_id,site_id) DO UPDATE SET
		prev_audit_id=CASE WHEN chat_sites.audit_id IS DISTINCT FROM $3 THEN chat_sites.audit_id ELSE chat_sites.prev_audit_id END,audit_id=$3
		WHERE chat_sites.audit_id IS NULL OR chat_sites.audit_id<=$3`, chat, audit.Site.ID, audit.ID)
}

// StaleRuns — аудити, які SEO Auditor може видалити: на сайт лишаємо два останні, а якщо
// за ним ніхто не стежить, то лише на місяць.
func (s *Store) StaleRuns(ctx context.Context) (map[int64]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,run_id::TEXT FROM (SELECT a.id,a.run_id,a.finished_at,a.status,a.engine_clean,ROW_NUMBER() OVER(PARTITION BY a.site_id ORDER BY a.status='done' DESC,a.id DESC) place,
		EXISTS(SELECT 1 FROM chat_sites c WHERE c.site_id=a.site_id AND c.watched) watched FROM audits a WHERE a.run_id IS NOT NULL AND a.status IN ('done','failed','canceled')) x
		WHERE NOT engine_clean AND finished_at<now()-INTERVAL '1 hour' AND (place>2 OR status<>'done' OR NOT watched AND finished_at<now()-INTERVAL '30 days') ORDER BY id LIMIT 50`)
	if err != nil {
		return nil, err
	}
	stale := map[int64]string{}
	var id int64
	var run string
	_, err = pgx.ForEachRow(rows, []any{&id, &run}, func() error { stale[id] = run; return nil })
	return stale, err
}

func (s *Store) MarkClean(ctx context.Context, audit int64) error {
	return s.exec(ctx, "UPDATE audits SET engine_clean=TRUE WHERE id=$1", audit)
}

// Tidy видаляє те, що вже нікому не потрібне.
func (s *Store) Tidy(ctx context.Context) error {
	for _, query := range []string{
		"DELETE FROM beats WHERE at<now()-INTERVAL '8 days'",
		"DELETE FROM incidents WHERE closed_at<now()-INTERVAL '90 days'",
		"DELETE FROM chat_sites WHERE NOT watched AND created_at<now()-INTERVAL '90 days' AND NOT EXISTS(SELECT 1 FROM audits a WHERE a.id=audit_id AND a.finished_at>now()-INTERVAL '90 days')",
		`DELETE FROM audits a WHERE finished_at<now()-INTERVAL '90 days' AND (engine_clean OR run_id IS NULL)
			AND NOT EXISTS(SELECT 1 FROM chat_sites c WHERE c.audit_id=a.id OR c.prev_audit_id=a.id)`,
		`DELETE FROM sites s WHERE created_at<now()-INTERVAL '90 days' AND NOT EXISTS(SELECT 1 FROM chat_sites c WHERE c.site_id=s.id) AND NOT EXISTS(SELECT 1 FROM audits a WHERE a.site_id=s.id)
			AND NOT EXISTS(SELECT 1 FROM leads l WHERE l.site_id=s.id)`,
	} {
		if err := s.exec(ctx, query); err != nil {
			return err
		}
	}
	return nil
}

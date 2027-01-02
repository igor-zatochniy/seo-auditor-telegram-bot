package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Види подій сторожа.
const (
	KindDown        = "down"
	KindMoved       = "moved"
	KindNoIndex     = "noindex"
	KindRobots      = "robots"
	KindCertificate = "certificate"
)

// Watch вмикає сторожа. nextAudit — коли сайт перевіряти повністю.
func (s *Store) Watch(ctx context.Context, chat, site int64, nextAudit time.Time) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "INSERT INTO chat_sites(chat_id,site_id,watched) VALUES($1,$2,TRUE) ON CONFLICT(chat_id,site_id) DO UPDATE SET watched=TRUE", chat, site); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE sites SET next_pulse_at=COALESCE(next_pulse_at,now()),next_audit_at=COALESCE(next_audit_at,$2) WHERE id=$1", site, nextAudit)
		return err
	})
}

func (s *Store) Unwatch(ctx context.Context, chat, site int64) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "UPDATE chat_sites SET watched=FALSE WHERE chat_id=$1 AND site_id=$2", chat, site); err != nil {
			return err
		}
		return rest(ctx, tx)
	})
}

func (s *Store) CountWatched(ctx context.Context, chat int64) (int, error) {
	var count int
	err := s.pool.QueryRow(ctx, "SELECT COUNT(*) FROM chat_sites WHERE chat_id=$1 AND watched", chat).Scan(&count)
	return count, err
}

// Watchers — чати, які стежать за сайтом.
func (s *Store) Watchers(ctx context.Context, site int64) ([]int64, error) {
	rows, err := s.pool.Query(ctx, "SELECT c.chat_id FROM chat_sites c JOIN chats h ON h.id=c.chat_id WHERE c.site_id=$1 AND c.watched AND h.gone_at IS NULL ORDER BY c.chat_id", site)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

type Watched struct {
	Site
	Audit    int64
	Previous int64
	NextFull *time.Time
}

func (s *Store) WatchedSites(ctx context.Context, chat int64) ([]Watched, error) {
	rows, err := s.pool.Query(ctx, `SELECT s.id,s.host,s.url,COALESCE(c.audit_id,0),COALESCE(c.prev_audit_id,0),s.next_audit_at FROM chat_sites c JOIN sites s ON s.id=c.site_id
		WHERE c.chat_id=$1 AND c.watched ORDER BY c.created_at`, chat)
	if err != nil {
		return nil, err
	}
	var sites []Watched
	var site Watched
	_, err = pgx.ForEachRow(rows, []any{&site.ID, &site.Host, &site.URL, &site.Audit, &site.Previous, &site.NextFull}, func() error {
		sites = append(sites, site)
		site.NextFull = nil
		return nil
	})
	return sites, err
}

type Due struct {
	Site
	Fails    int
	Baseline bool
}

// DuePulses — сайти, які час перевірити сторожу.
func (s *Store) DuePulses(ctx context.Context, limit int) ([]Due, error) {
	rows, err := s.pool.Query(ctx, "SELECT id,host,url,pulse_fails,baseline FROM sites WHERE next_pulse_at<=now() ORDER BY next_pulse_at LIMIT $1", limit)
	if err != nil {
		return nil, err
	}
	var due []Due
	var one Due
	_, err = pgx.ForEachRow(rows, []any{&one.ID, &one.Host, &one.URL, &one.Fails, &one.Baseline}, func() error { due = append(due, one); return nil })
	return due, err
}

type Incident struct {
	ID     int64
	Site   int64
	Kind   string
	Reason string
	Code   int
	Opened time.Time
	Closed *time.Time
}

const incidentColumns = "id,site_id,kind,reason,code,opened_at,closed_at"

func (s *Store) incidents(ctx context.Context, query string, args ...any) ([]Incident, error) {
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	var list []Incident
	var one Incident
	_, err = pgx.ForEachRow(rows, []any{&one.ID, &one.Site, &one.Kind, &one.Reason, &one.Code, &one.Opened, &one.Closed}, func() error {
		list = append(list, one)
		one.Closed = nil
		return nil
	})
	return list, err
}

func (s *Store) OpenIncidents(ctx context.Context, site int64) ([]Incident, error) {
	return s.incidents(ctx, "SELECT "+incidentColumns+" FROM incidents WHERE site_id=$1 AND closed_at IS NULL ORDER BY opened_at", site)
}

func (s *Store) Incident(ctx context.Context, id int64) (Incident, error) {
	list, err := s.incidents(ctx, "SELECT "+incidentColumns+" FROM incidents WHERE id=$1", id)
	if err != nil {
		return Incident{}, err
	}
	if len(list) == 0 {
		return Incident{}, ErrNotFound
	}
	return list[0], nil
}

// Beat — одна перевірка сторожа та зміни, які вона принесла.
type Beat struct {
	State string
	Code  int
	Took  time.Duration
	Next  time.Duration
	Fails int
	// Open і Close — події, які почалися й закінчилися.
	Open  []Incident
	Close []Incident
	// Announce — повідомити про них чати; перша перевірка лише запам'ятовує стан.
	Announce bool
	// Kind — вид повідомлення в черзі, Data будує його з номера події.
	Kind string
	Data func(incident int64, closed bool) ([]byte, error)
}

// Record зберігає перевірку, події й повідомлення однією транзакцією: після збою подія
// не лишиться без повідомлення, а повідомлення не повториться.
func (s *Store) Record(ctx context.Context, site int64, beat Beat) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		// Сторожа могли вимкнути, доки тривала перевірка: тоді результат уже нікому не потрібен.
		tag, err := tx.Exec(ctx, "UPDATE sites SET next_pulse_at=now()+$2::INTERVAL,pulse_fails=$3,baseline=TRUE WHERE id=$1 AND next_pulse_at IS NOT NULL", site, beat.Next, beat.Fails)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if _, err = tx.Exec(ctx, "INSERT INTO beats(site_id,state,code,ms) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING", site, beat.State, beat.Code, beat.Took.Milliseconds()); err != nil {
			return err
		}
		var announced []struct {
			id     int64
			closed bool
		}
		for _, event := range beat.Open {
			var id int64
			opened := event.Opened
			if opened.IsZero() {
				opened = time.Now()
			}
			if err = tx.QueryRow(ctx, `INSERT INTO incidents(site_id,kind,reason,code,opened_at) VALUES($1,$2,$3,$4,$5)
				ON CONFLICT(site_id,kind) WHERE closed_at IS NULL DO UPDATE SET reason=EXCLUDED.reason RETURNING id`, site, event.Kind, event.Reason, event.Code, opened).Scan(&id); err != nil {
				return err
			}
			announced = append(announced, struct {
				id     int64
				closed bool
			}{id, false})
		}
		for _, event := range beat.Close {
			if _, err = tx.Exec(ctx, "UPDATE incidents SET closed_at=now() WHERE id=$1", event.ID); err != nil {
				return err
			}
			announced = append(announced, struct {
				id     int64
				closed bool
			}{event.ID, true})
		}
		if !beat.Announce || len(announced) == 0 {
			return nil
		}
		rows, err := tx.Query(ctx, "SELECT chat_id FROM chat_sites WHERE site_id=$1 AND watched ORDER BY chat_id", site)
		if err != nil {
			return err
		}
		chats, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return err
		}
		for _, event := range announced {
			data, err := beat.Data(event.id, event.closed)
			if err != nil {
				return err
			}
			for _, chat := range chats {
				if err = queue(ctx, tx, chat, beat.Kind, data); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// Postpone переносить перевірку, не записуючи нічого: зв'язку не мав сам сервер.
func (s *Store) Postpone(ctx context.Context, site int64, wait time.Duration) error {
	return s.exec(ctx, "UPDATE sites SET next_pulse_at=now()+$2::INTERVAL WHERE id=$1 AND next_pulse_at IS NOT NULL", site, wait)
}

type Mark struct {
	At    time.Time
	State string
}

func (s *Store) Beats(ctx context.Context, site int64, since time.Duration) ([]Mark, error) {
	rows, err := s.pool.Query(ctx, "SELECT at,state FROM beats WHERE site_id=$1 AND at>now()-$2::INTERVAL ORDER BY at", site, since)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Mark])
}

// DueAudits — сайти, яким час на планову повну перевірку.
func (s *Store) DueAudits(ctx context.Context, limit int) ([]Site, error) {
	rows, err := s.pool.Query(ctx, "SELECT id,host,url FROM sites WHERE next_audit_at<=now() ORDER BY next_audit_at LIMIT $1", limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Site])
}

// WatchedPages — ліміт сторінок планової перевірки: найбільший із тих, що вже бачили чати, які стежать.
func (s *Store) WatchedPages(ctx context.Context, site int64, least int) (int, error) {
	var pages int
	err := s.pool.QueryRow(ctx, "SELECT GREATEST($2,COALESCE(MAX(a.pages),0))::INT FROM chat_sites c JOIN audits a ON a.id=c.audit_id WHERE c.site_id=$1 AND c.watched", site, least).Scan(&pages)
	return pages, err
}

func (s *Store) ScheduleAudit(ctx context.Context, site int64, at time.Time) error {
	return s.exec(ctx, "UPDATE sites SET next_audit_at=$2 WHERE id=$1 AND next_audit_at IS NOT NULL", site, at)
}

// Stats — що відбувається в боті; бачить лише власник.
type Stats struct {
	People, NewPeople, Active int
	Watched                   int
	Today, Week, Failed       int
	Queue, Waiting            int
	NewLeads, Leads           int
	Services                  []Service // заявки за послугами, за весь час
	Seconds                   int
	Down                      []string
	Failures                  []Failure
	Sources                   []Source
}

type Service struct {
	Key   string
	Leads int
}

// Failure — чому не вдалися перевірки за тиждень і на яких сайтах.
type Failure struct {
	Reason string
	Count  int
	Sites  []string
}

type Source struct {
	Name           string
	People, Active int
	Leads          int
}

func (s *Store) Stats(ctx context.Context) (Stats, error) {
	var stats Stats
	if err := s.pool.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM chats WHERE gone_at IS NULL),
		(SELECT COUNT(*) FROM chats WHERE created_at>now()-INTERVAL '7 days'),
		(SELECT COUNT(DISTINCT chat_id) FROM chat_sites WHERE watched),
		(SELECT COUNT(*) FROM sites WHERE next_pulse_at IS NOT NULL),
		(SELECT COUNT(*) FROM audits WHERE status='done' AND finished_at>now()-INTERVAL '1 day'),
		(SELECT COUNT(*) FROM audits WHERE status='done' AND finished_at>now()-INTERVAL '7 days'),
		(SELECT COUNT(*) FROM audits WHERE status='failed' AND finished_at>now()-INTERVAL '7 days'),
		(SELECT COUNT(*) FROM audits WHERE status IN ('queued','running')),
		(SELECT COUNT(*) FROM outbox),
		(SELECT COUNT(*) FROM leads WHERE created_at>now()-INTERVAL '7 days'),
		(SELECT COUNT(*) FROM leads),
		(SELECT COALESCE(percentile_cont(0.5) WITHIN GROUP (ORDER BY EXTRACT(EPOCH FROM spent+(finished_at-turn_at))),0)::INT FROM audits WHERE status='done' AND finished_at>now()-INTERVAL '7 days')`).
		Scan(&stats.People, &stats.NewPeople, &stats.Active, &stats.Watched, &stats.Today, &stats.Week, &stats.Failed, &stats.Queue, &stats.Waiting, &stats.NewLeads, &stats.Leads, &stats.Seconds); err != nil {
		return stats, err
	}
	rows, err := s.pool.Query(ctx, "SELECT s.host FROM incidents i JOIN sites s ON s.id=i.site_id WHERE i.kind='down' AND i.closed_at IS NULL ORDER BY i.opened_at LIMIT 10")
	if err != nil {
		return stats, err
	}
	if stats.Down, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return stats, err
	}
	if rows, err = s.pool.Query(ctx, "SELECT service,COUNT(*)::INT FROM leads GROUP BY service"); err != nil {
		return stats, err
	}
	if stats.Services, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Service]); err != nil {
		return stats, err
	}
	if rows, err = s.pool.Query(ctx, `SELECT a.reason,COUNT(*)::INT,array_agg(DISTINCT s.host) FROM audits a JOIN sites s ON s.id=a.site_id
		WHERE a.status='failed' AND a.finished_at>now()-INTERVAL '7 days' GROUP BY a.reason ORDER BY 2 DESC,1`); err != nil {
		return stats, err
	}
	if stats.Failures, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Failure]); err != nil {
		return stats, err
	}
	if rows, err = s.pool.Query(ctx, `SELECT source,COUNT(*)::INT,COUNT(*) FILTER(WHERE EXISTS(SELECT 1 FROM chat_sites c WHERE c.chat_id=chats.id AND c.watched))::INT,
		COALESCE(SUM((SELECT COUNT(*) FROM leads l WHERE l.chat_id=chats.id)),0)::INT
		FROM chats WHERE source<>'' GROUP BY source ORDER BY 4 DESC,2 DESC,1 LIMIT 20`); err != nil {
		return stats, err
	}
	stats.Sources, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Source])
	return stats, err
}

// Package store зберігає стан бота в PostgreSQL.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib" // драйвер для міграцій
	"github.com/pressly/goose/v3"

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/migrations"
)

// ErrAnotherBot — ту саму базу вже використовує інший запущений бот.
var ErrAnotherBot = errors.New("another copy of the bot is running")

var ErrNotFound = pgx.ErrNoRows

// lockKey однаковий для всіх копій бота, що працюють з однією базою.
const lockKey = 7_346_001

type Store struct {
	pool *pgxpool.Pool
	lock *pgxpool.Conn
}

// Open під'єднується до бази, оновлює схему й не дає запустити другого бота.
func Open(ctx context.Context, address string) (*Store, error) {
	pool, err := pgxpool.New(ctx, address)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err = pool.Ping(ctx); err == nil {
		err = migrate(ctx, address)
	}
	if err != nil {
		pool.Close()
		return nil, err
	}
	store := &Store{pool: pool}
	if store.lock, err = pool.Acquire(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("acquire bot lock: %w", err)
	}
	var alone bool
	if err = store.lock.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockKey).Scan(&alone); err == nil && !alone {
		err = ErrAnotherBot
	}
	if err != nil {
		store.Close()
		return nil, err
	}
	return store, nil
}

// Reach лише перевіряє з'єднання з базою, тож не заважає боту, який уже працює.
func Reach(ctx context.Context, address string) error {
	connection, err := pgx.Connect(ctx, address)
	if err != nil {
		return err
	}
	return connection.Close(ctx)
}

func migrate(ctx context.Context, address string) error {
	database, err := sql.Open("pgx", address)
	if err != nil {
		return fmt.Errorf("open database for migrations: %w", err)
	}
	defer func() { _ = database.Close() }()
	provider, err := goose.NewProvider(goose.DialectPostgres, database, migrations.FS)
	if err != nil {
		return fmt.Errorf("prepare migrations: %w", err)
	}
	if _, err = provider.Up(ctx); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	return nil
}

func (s *Store) Close() {
	if s.lock != nil {
		s.lock.Release()
	}
	s.pool.Close()
}

// Ping перевіряє, чи відповідає база.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func (s *Store) tx(ctx context.Context, work func(tx pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, work)
}

func (s *Store) exec(ctx context.Context, query string, args ...any) error {
	_, err := s.pool.Exec(ctx, query, args...)
	return err
}

// State читає налаштування бота; порожній рядок, якщо його ще немає.
func (s *Store) State(ctx context.Context, key string) (string, error) {
	var value string
	err := s.pool.QueryRow(ctx, "SELECT value FROM bot_state WHERE key=$1", key).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return value, err
}

func (s *Store) SetState(ctx context.Context, key, value string) error {
	return s.exec(ctx, "INSERT INTO bot_state(key,value) VALUES($1,$2) ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value", key, value)
}

// SetStateOnce записує значення, лише якщо його ще немає; true — записано саме зараз.
func (s *Store) SetStateOnce(ctx context.Context, key, value string) (bool, error) {
	tag, err := s.pool.Exec(ctx, "INSERT INTO bot_state(key,value) VALUES($1,$2) ON CONFLICT(key) DO NOTHING", key, value)
	return tag.RowsAffected() == 1, err
}

type Chat struct {
	ID          int64
	Allowed     bool
	QuietNights bool
	// New — бот бачить цей чат уперше.
	New bool
}

// Visit запам'ятовує чат і першу мітку посилання, з якою він прийшов. Хто спершу знайшов бота
// сам, а потім відкрив посилання з міткою, теж рахується за нею.
func (s *Store) Visit(ctx context.Context, id int64, source string) (Chat, error) {
	chat := Chat{ID: id}
	err := s.pool.QueryRow(ctx, `INSERT INTO chats(id,source) VALUES($1,$2)
		ON CONFLICT(id) DO UPDATE SET seen_at=now(),gone_at=NULL,source=CASE WHEN chats.source='' THEN EXCLUDED.source ELSE chats.source END RETURNING allowed,quiet_nights,xmax=0`, id, source).
		Scan(&chat.Allowed, &chat.QuietNights, &chat.New)
	return chat, err
}

// Allowed — чи має доступ людина, особистий чат якої має той самий номер.
func (s *Store) Allowed(ctx context.Context, user int64) (bool, error) {
	var allowed bool
	err := s.pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM chats WHERE id=$1 AND allowed)", user).Scan(&allowed)
	return allowed, err
}

func (s *Store) Allow(ctx context.Context, chat int64) error {
	return s.exec(ctx, "UPDATE chats SET allowed=TRUE WHERE id=$1", chat)
}

func (s *Store) SetQuietNights(ctx context.Context, chat int64, quiet bool) error {
	return s.exec(ctx, "UPDATE chats SET quiet_nights=$2 WHERE id=$1", chat, quiet)
}

// Leave зупиняє все, що бот робив для чату: його заблокували або вилучили з групи.
func (s *Store) Leave(ctx context.Context, chat int64) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		for _, query := range []string{
			"UPDATE chats SET gone_at=now() WHERE id=$1",
			"UPDATE chat_sites SET watched=FALSE WHERE chat_id=$1",
			"DELETE FROM outbox WHERE chat_id=$1",
			"DELETE FROM waiters WHERE chat_id=$1",
		} {
			if _, err := tx.Exec(ctx, query, chat); err != nil {
				return err
			}
		}
		return rest(ctx, tx)
	})
}

// Forget видаляє все про чат. Самі сайти лишаються, доки за ними стежить хтось інший.
func (s *Store) Forget(ctx context.Context, chat int64) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "DELETE FROM chats WHERE id=$1", chat); err != nil {
			return err
		}
		return rest(ctx, tx)
	})
}

// Move переносить групу на новий номер, коли Telegram робить її супергрупою.
func (s *Store) Move(ctx context.Context, from, to int64) error {
	return s.tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO chats(id,source,allowed,quiet_nights,created_at) SELECT $2,source,allowed,quiet_nights,created_at FROM chats WHERE id=$1
			ON CONFLICT(id) DO NOTHING`, from, to); err != nil {
			return err
		}
		for _, query := range []string{
			"UPDATE chat_sites c SET chat_id=$2 WHERE chat_id=$1 AND NOT EXISTS(SELECT 1 FROM chat_sites n WHERE n.chat_id=$2 AND n.site_id=c.site_id)",
			"UPDATE waiters w SET chat_id=$2,message_id=NULL WHERE chat_id=$1 AND NOT EXISTS(SELECT 1 FROM waiters n WHERE n.chat_id=$2 AND n.audit_id=w.audit_id)",
			"UPDATE outbox SET chat_id=$2 WHERE chat_id=$1",
			"UPDATE leads SET chat_id=$2 WHERE chat_id=$1",
		} {
			if _, err := tx.Exec(ctx, query, from, to); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, "DELETE FROM chats WHERE id=$1", from)
		return err
	})
}

// rest вимикає сторожа й планові аудити для сайтів, за якими вже ніхто не стежить.
func rest(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `UPDATE sites s SET next_pulse_at=NULL,next_audit_at=NULL,pulse_fails=0,baseline=FALSE
		WHERE next_pulse_at IS NOT NULL AND NOT EXISTS(SELECT 1 FROM chat_sites c WHERE c.site_id=s.id AND c.watched)`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE incidents SET closed_at=now() WHERE closed_at IS NULL AND site_id IN (SELECT id FROM sites WHERE next_pulse_at IS NULL)`); err != nil {
		return err
	}
	// Аудит у черзі, якого ніхто не чекає, робити немає для кого.
	_, err := tx.Exec(ctx, `UPDATE audits a SET status='canceled',finished_at=now() WHERE status='queued' AND NOT EXISTS(SELECT 1 FROM waiters w WHERE w.audit_id=a.id)
		AND NOT (planned AND EXISTS(SELECT 1 FROM chat_sites c WHERE c.site_id=a.site_id AND c.watched))`)
	return err
}

// Note — повідомлення в черзі на відправлення.
type Note struct {
	ID       int64
	Chat     int64
	Kind     string
	Data     []byte
	Attempts int
	Created  time.Time
	Quiet    bool
}

func queue(ctx context.Context, tx pgx.Tx, chat int64, kind string, data []byte) error {
	_, err := tx.Exec(ctx, "INSERT INTO outbox(chat_id,kind,data) VALUES($1,$2,$3)", chat, kind, data)
	return err
}

func (s *Store) Queue(ctx context.Context, chat int64, kind string, data []byte) error {
	return s.tx(ctx, func(tx pgx.Tx) error { return queue(ctx, tx, chat, kind, data) })
}

// NextNote — найстаріше повідомлення, яке час надсилати.
func (s *Store) NextNote(ctx context.Context) (Note, error) {
	var note Note
	err := s.pool.QueryRow(ctx, `SELECT o.id,o.chat_id,o.kind,o.data,o.attempts,o.created_at,c.quiet_nights FROM outbox o JOIN chats c ON c.id=o.chat_id
		WHERE o.next_try_at<=now() ORDER BY o.next_try_at,o.id LIMIT 1`).Scan(&note.ID, &note.Chat, &note.Kind, &note.Data, &note.Attempts, &note.Created, &note.Quiet)
	return note, err
}

func (s *Store) DropNote(ctx context.Context, id int64) error {
	return s.exec(ctx, "DELETE FROM outbox WHERE id=$1", id)
}

func (s *Store) DelayNote(ctx context.Context, id int64, wait time.Duration) error {
	return s.exec(ctx, "UPDATE outbox SET attempts=attempts+1,next_try_at=now()+$2 WHERE id=$1", id, wait)
}

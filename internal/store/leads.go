package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// Послуги, про які просять заявки.
const (
	LeadAudit   = "audit"
	LeadFixes   = "fixes"
	LeadSupport = "support"
)

// leadsPerDay не дає одному чату засипати власника заявками.
const leadsPerDay = 5

// ErrManyLeads — чат уже надіслав сьогодні всі заявки, які міг.
var ErrManyLeads = errors.New("too many leads from one chat")

// AddLead записує заявку й ставить повідомлення власнику в чергу. false — про цю послугу для
// цього сайту чат уже просив цього тижня.
func (s *Store) AddLead(ctx context.Context, chat, site int64, service string, message Message) (bool, error) {
	added := false
	err := s.tx(ctx, func(tx pgx.Tx) error {
		// Подвійне натискання не має створити дві заявки.
		if _, err := tx.Exec(ctx, "SELECT 1 FROM chats WHERE id=$1 FOR UPDATE", chat); err != nil {
			return err
		}
		var asked bool
		var today int
		if err := tx.QueryRow(ctx, `SELECT COALESCE(bool_or(site_id=$2 AND service=$3),FALSE),COUNT(*) FILTER(WHERE created_at>now()-INTERVAL '1 day')
			FROM leads WHERE chat_id=$1 AND created_at>now()-INTERVAL '7 days'`, chat, site, service).Scan(&asked, &today); err != nil || asked {
			return err
		}
		if today >= leadsPerDay {
			return ErrManyLeads
		}
		if _, err := tx.Exec(ctx, "INSERT INTO leads(chat_id,site_id,service) VALUES($1,$2,$3)", chat, site, service); err != nil {
			return err
		}
		added = true
		return queue(ctx, tx, message.Chat, message.Kind, message.Data)
	})
	return added && err == nil, err
}

// SourceOf — мітка посилання, з яким чат прийшов до бота.
func (s *Store) SourceOf(ctx context.Context, chat int64) (string, error) {
	var source string
	err := s.pool.QueryRow(ctx, "SELECT COALESCE((SELECT source FROM chats WHERE id=$1),'')", chat).Scan(&source)
	return source, err
}

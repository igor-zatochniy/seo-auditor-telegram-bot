package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// leadsPerDay не дає одному чату засипати власника заявками.
const leadsPerDay = 5

// AddLead записує заявку й ставить повідомлення власнику в чергу. false — про цей сайт
// чат уже просив цього тижня або заявок від нього сьогодні забагато.
func (s *Store) AddLead(ctx context.Context, chat, site int64, message Message) (bool, error) {
	added := false
	err := s.tx(ctx, func(tx pgx.Tx) error {
		// Подвійне натискання не має створити дві заявки.
		if _, err := tx.Exec(ctx, "SELECT 1 FROM chats WHERE id=$1 FOR UPDATE", chat); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO leads(chat_id,site_id) SELECT $1,$2
			WHERE NOT EXISTS(SELECT 1 FROM leads WHERE chat_id=$1 AND site_id=$2 AND created_at>now()-INTERVAL '7 days')
			AND (SELECT COUNT(*) FROM leads WHERE chat_id=$1 AND created_at>now()-INTERVAL '1 day')<$3`, chat, site, leadsPerDay)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		added = true
		return queue(ctx, tx, message.Chat, message.Kind, message.Data)
	})
	return added, err
}

// SourceOf — мітка посилання, з яким чат прийшов до бота.
func (s *Store) SourceOf(ctx context.Context, chat int64) (string, error) {
	var source string
	err := s.pool.QueryRow(ctx, "SELECT COALESCE((SELECT source FROM chats WHERE id=$1),'')", chat).Scan(&source)
	return source, err
}

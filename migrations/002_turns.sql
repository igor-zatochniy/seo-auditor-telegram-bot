-- +goose Up
-- Довга перевірка йде частинами: після своєї черги поступається тим, хто чекає, і стає в кінець.
ALTER TABLE audits
    ADD COLUMN queued_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    ADD COLUMN turn_at   TIMESTAMPTZ,
    -- spent: скільки аудит уже тривав до цієї частини; паузи сюди не входять.
    ADD COLUMN spent     INTERVAL    NOT NULL DEFAULT '0';
UPDATE audits SET queued_at = created_at, turn_at = started_at;

-- +goose Down
ALTER TABLE audits DROP COLUMN queued_at, DROP COLUMN turn_at, DROP COLUMN spent;

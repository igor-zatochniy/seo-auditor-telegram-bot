-- +goose Up
-- Заявки «Допомогти з правками». Ім'я й нікнейм тут не зберігаємо: їх бачить лише власник у повідомленні.
CREATE TABLE leads (
    id         BIGSERIAL PRIMARY KEY,
    chat_id    BIGINT      NOT NULL REFERENCES chats (id) ON DELETE CASCADE,
    site_id    BIGINT      NOT NULL REFERENCES sites (id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX leads_chat ON leads (chat_id, created_at DESC);

-- +goose Down
DROP TABLE leads;

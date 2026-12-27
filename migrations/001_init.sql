-- +goose Up
CREATE TABLE bot_state (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

-- Про людину зберігаємо лише номер чату: ні імені, ні нікнейму.
CREATE TABLE chats (
    id           BIGINT PRIMARY KEY,
    source       TEXT        NOT NULL DEFAULT '',
    allowed      BOOLEAN     NOT NULL DEFAULT FALSE,
    quiet_nights BOOLEAN     NOT NULL DEFAULT TRUE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    seen_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    gone_at      TIMESTAMPTZ
);

CREATE TABLE sites (
    id            BIGSERIAL PRIMARY KEY,
    host          TEXT        NOT NULL UNIQUE,
    url           TEXT        NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- Сторож: next_pulse_at порожній, доки за сайтом ніхто не стежить.
    next_pulse_at TIMESTAMPTZ,
    pulse_fails   INT         NOT NULL DEFAULT 0,
    -- baseline: сторож уже бачив сайт і може відрізнити нове від того, що було.
    baseline      BOOLEAN     NOT NULL DEFAULT FALSE,
    next_audit_at TIMESTAMPTZ
);
CREATE INDEX sites_next_pulse ON sites (next_pulse_at) WHERE next_pulse_at IS NOT NULL;
CREATE INDEX sites_next_audit ON sites (next_audit_at) WHERE next_audit_at IS NOT NULL;

CREATE TABLE beats (
    site_id BIGINT      NOT NULL REFERENCES sites (id) ON DELETE CASCADE,
    at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    state   TEXT        NOT NULL CHECK (state IN ('up', 'down', 'blocked')),
    code    INT         NOT NULL DEFAULT 0,
    ms      INT         NOT NULL DEFAULT 0,
    PRIMARY KEY (site_id, at)
);

CREATE TABLE incidents (
    id        BIGSERIAL PRIMARY KEY,
    site_id   BIGINT      NOT NULL REFERENCES sites (id) ON DELETE CASCADE,
    kind      TEXT        NOT NULL CHECK (kind IN ('down', 'moved', 'noindex', 'robots', 'certificate')),
    reason    TEXT        NOT NULL DEFAULT '',
    code      INT         NOT NULL DEFAULT 0,
    opened_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    closed_at TIMESTAMPTZ
);
CREATE UNIQUE INDEX incidents_one_open ON incidents (site_id, kind) WHERE closed_at IS NULL;

CREATE TABLE audits (
    id           BIGSERIAL PRIMARY KEY,
    site_id      BIGINT      NOT NULL REFERENCES sites (id) ON DELETE CASCADE,
    url          TEXT        NOT NULL,
    pages        INT         NOT NULL CHECK (pages > 0),
    priority     INT         NOT NULL DEFAULT 0,
    -- planned: щотижнева перевірка; вона потрібна, навіть якщо її ніхто не чекає просто зараз.
    planned      BOOLEAN     NOT NULL DEFAULT FALSE,
    status       TEXT        NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'done', 'failed', 'canceled')),
    run_id       UUID,
    reason       TEXT        NOT NULL DEFAULT '',
    -- result — план без порівняння; changed — той самий план із позначками «нове»
    -- відносно аудиту since_run, якщо щось справді змінилося.
    result       JSONB,
    changed      JSONB,
    since_run    UUID,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    started_at   TIMESTAMPTZ,
    finished_at  TIMESTAMPTZ,
    engine_clean BOOLEAN     NOT NULL DEFAULT FALSE
);
-- Один сайт перевіряється одним аудитом, хоч би скільки людей його чекали.
CREATE UNIQUE INDEX audits_one_active ON audits (site_id) WHERE status IN ('queued', 'running');
CREATE INDEX audits_site ON audits (site_id, id DESC);

CREATE TABLE waiters (
    audit_id   BIGINT      NOT NULL REFERENCES audits (id) ON DELETE CASCADE,
    chat_id    BIGINT      NOT NULL REFERENCES chats (id) ON DELETE CASCADE,
    message_id BIGINT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (audit_id, chat_id)
);

-- Сайт у чаті: чи стежимо за ним і який результат тут уже бачили.
CREATE TABLE chat_sites (
    chat_id       BIGINT      NOT NULL REFERENCES chats (id) ON DELETE CASCADE,
    site_id       BIGINT      NOT NULL REFERENCES sites (id) ON DELETE CASCADE,
    watched       BOOLEAN     NOT NULL DEFAULT FALSE,
    audit_id      BIGINT REFERENCES audits (id) ON DELETE SET NULL,
    prev_audit_id BIGINT REFERENCES audits (id) ON DELETE SET NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (chat_id, site_id)
);
CREATE INDEX chat_sites_watched ON chat_sites (site_id) WHERE watched;

-- Повідомлення, які бот надсилає сам: їх не можна загубити під час збою чи перезапуску.
CREATE TABLE outbox (
    id          BIGSERIAL PRIMARY KEY,
    chat_id     BIGINT      NOT NULL REFERENCES chats (id) ON DELETE CASCADE,
    kind        TEXT        NOT NULL,
    data        JSONB       NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    next_try_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    attempts    INT         NOT NULL DEFAULT 0
);
CREATE INDEX outbox_next ON outbox (next_try_at, id);

-- +goose Down
DROP TABLE outbox, chat_sites, waiters, audits, incidents, beats, sites, chats, bot_state;

-- +goose Up
-- Послуга, про яку просить заявка: повний аудит сайту чи допомога з правками.
ALTER TABLE leads ADD COLUMN service TEXT NOT NULL DEFAULT 'fixes' CHECK (service IN ('audit', 'fixes'));

-- +goose Down
ALTER TABLE leads DROP COLUMN service;

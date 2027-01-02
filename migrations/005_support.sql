-- +goose Up
-- Третя послуга: щомісячна підтримка сайту.
ALTER TABLE leads DROP CONSTRAINT leads_service_check;
ALTER TABLE leads ADD CONSTRAINT leads_service_check CHECK (service IN ('audit', 'fixes', 'support'));

-- +goose Down
DELETE FROM leads WHERE service = 'support';
ALTER TABLE leads DROP CONSTRAINT leads_service_check;
ALTER TABLE leads ADD CONSTRAINT leads_service_check CHECK (service IN ('audit', 'fixes'));

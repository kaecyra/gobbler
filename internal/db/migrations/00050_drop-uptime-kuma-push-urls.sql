-- +goose Up
-- Monitoring polls the health check instead of gobbler pushing to Uptime Kuma
-- (ADR-00063), so the push URLs an operator saved under ADR-00061 have no
-- reader. Each holds a monitor's token, so none is kept.
DELETE FROM integration_settings WHERE integration = 'uptime_kuma';

-- +goose Down
-- The deleted values were sealed secrets and are not recoverable; there is
-- nothing to restore.
SELECT 1;

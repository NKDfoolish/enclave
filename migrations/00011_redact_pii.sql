-- +goose Up
-- Whether the LLM Gateway replaces e-mail addresses, card, ID and phone numbers with placeholders
-- before content goes to an external provider (one outside Enclave). Providers inside Enclave
-- always get the original text. On by default: an admin who allows an external provider has
-- to turn it off on purpose, for example when answers must quote contact details.
ALTER TABLE workspace_ai_settings
    ADD COLUMN redact_pii boolean NOT NULL DEFAULT true;

-- +goose Down
ALTER TABLE workspace_ai_settings DROP COLUMN redact_pii;

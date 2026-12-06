-- +goose Up
-- Whether a safety model found an assistant answer supported by the sources it cites:
-- 'supported', 'unsupported' or 'unchecked' (no citations, no safety model, or it could not be
-- reached). Empty for questions and for answers stored before the check existed.
ALTER TABLE conversation_messages
    ADD COLUMN support text NOT NULL DEFAULT ''
    CHECK (support IN ('', 'supported', 'unsupported', 'unchecked'));

-- +goose Down
ALTER TABLE conversation_messages DROP COLUMN support;

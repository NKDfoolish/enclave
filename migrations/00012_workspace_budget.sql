-- +goose Up
-- A cap on what a workspace's model calls may cost per calendar month (UTC), in millionths of a
-- US dollar like llm_usage.cost_microusd. NULL means no cap. Once the month's llm_usage rows add
-- up to the cap, the LLM Gateway uses only routes that cost nothing (local and free models); a
-- model with no free route is refused until the month ends or an admin raises the cap.
ALTER TABLE workspace_ai_settings
    ADD COLUMN monthly_budget_microusd bigint CHECK (monthly_budget_microusd >= 0);

-- +goose Down
ALTER TABLE workspace_ai_settings DROP COLUMN monthly_budget_microusd;

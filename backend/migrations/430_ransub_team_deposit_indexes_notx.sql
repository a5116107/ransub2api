CREATE INDEX CONCURRENTLY IF NOT EXISTS batch_image_held_personal_user
    ON batch_image_money_holds(user_id) WHERE state = 'held' AND team_id IS NULL;

-- Match readTeamDepositFunds exactly. Hash the text so malformed or oversized
-- legacy IDs cannot break index construction or later journal writes.
CREATE INDEX CONCURRENTLY IF NOT EXISTS usage_billing_unsettled_personal_user
    ON usage_billing_events USING hash ((payload->'command'->>'UserID'))
    WHERE state IN ('pending','blocked') AND payload->'command'->>'team_id' IS NULL;

-- Match the read-only team lease report, including ambiguous receipts.
CREATE INDEX CONCURRENTLY IF NOT EXISTS usage_billing_team_lease_receipt
    ON usage_billing_events USING hash ((payload #>> '{command,funding_lease_id}'))
    WHERE payload #>> '{command,funding_lease_id}' IS NOT NULL;

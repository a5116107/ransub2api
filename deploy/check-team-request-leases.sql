-- Run as a standalone report on the upgraded primary. A missing event can
-- still be in flight. This report neither releases funds nor permits rollback.
BEGIN READ ONLY;
SET LOCAL lock_timeout = '3s';
SET LOCAL statement_timeout = '30s';
WITH matched AS (
    SELECT l.id, l.team_id, l.user_id, l.api_key_id, l.created_at, l.reserved_amount,
           count(e.request_id) AS events,
           bool_and(e.api_key_id = l.api_key_id AND e.payload->'command' @> jsonb_build_object(
               'funding_lease_id', l.id, 'team_id', l.team_id, 'UserID', l.user_id,
               'APIKeyID', l.api_key_id, 'RequestID', e.request_id)) AS same_owner,
           min(e.request_id) AS request_id, min(e.state) AS state
    FROM team_request_leases l
    -- Two hits already prove ambiguity. Keep unmatched leases in the report.
    LEFT JOIN LATERAL (
        SELECT request_id, api_key_id, payload, state FROM usage_billing_events
        WHERE payload #>> '{command,funding_lease_id}' = l.id
        LIMIT 2
    ) e ON true
    GROUP BY l.id
)
SELECT id AS lease_id, team_id, user_id, api_key_id, created_at, reserved_amount,
       CASE WHEN events = 1 AND same_owner THEN request_id END AS request_id,
       CASE WHEN events = 0 THEN 'no_event'
            WHEN events > 1 THEN 'multiple_events'
            WHEN same_owner IS NOT TRUE THEN 'identity_mismatch'
            ELSE state END AS finding
FROM matched
ORDER BY created_at, id;
COMMIT;

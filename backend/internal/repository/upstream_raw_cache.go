package repository

// The current account cohort only selects the operator's requested inventory.
// Every cache row uses the immutable final transport projection, never today's
// account credential/group. Two traces for one billed request remain unknown.
const upstreamRawCacheAggregate = `count(*) AS requests,
 count(*) FILTER (WHERE observed) AS observed_requests,
 count(*) FILTER (WHERE NOT observed) AS unknown_requests,
 count(*) FILTER (WHERE NOT identity_known) AS unattributed_requests,
 count(*) FILTER (WHERE observed AND raw_read>0) AS hit_requests,
 COALESCE(sum(raw_input) FILTER (WHERE observed),0) AS input_tokens,
 COALESCE(sum(raw_read) FILTER (WHERE observed),0) AS read_tokens,
 count(*) FILTER (WHERE observed)::numeric/NULLIF(count(*),0) AS coverage,
 count(*) FILTER (WHERE observed AND raw_read>0)::numeric/NULLIF(count(*) FILTER (WHERE observed),0) AS request_hit_rate,
 sum(raw_read) FILTER (WHERE observed)/NULLIF(sum(raw_input) FILTER (WHERE observed),0)::numeric AS token_read_rate,
 max(created_at) FILTER (WHERE observed) AS latest_sample_at`

// Columns and keys below are fixed implementation identifiers, never query input.
func upstreamValidFingerprint(path string) string {
	return `octet_length(` + path + `)=64 AND (` + path + `) COLLATE "C" !~ '[^0-9a-f]' AND ` + path + `<>repeat('0',64)`
}

// Check outer-row eligibility before expanding arrays. Only test candidate
// fields after counting matches, so conflicting duplicates stay ambiguous.
func upstreamUniqueAttempt(items, number, eligible string) string {
	return `(SELECT CASE WHEN jsonb_typeof(` + items + `)='array' THEN
  CASE WHEN jsonb_array_length(` + items + `)=1 THEN
   CASE WHEN ` + items + `->0->>'number'=` + number + ` THEN ` + items + `->0 END
  WHEN jsonb_array_length(` + items + `) BETWEEN 2 AND 32 THEN (
   SELECT (array_agg(candidate))[1] FROM jsonb_array_elements(` + items + `) candidate
   WHERE candidate->>'number'=` + number + ` HAVING count(*)=1
  ) END END AS item WHERE ` + eligible + ` OFFSET 0)`
}

func upstreamWaitAggregate(column string) string {
	return `jsonb_build_object('samples',count(` + column + `),'unknown_samples',count(*)-count(` + column + `),
 'mean_ms',avg(` + column + `),'coverage',count(` + column + `)::numeric/NULLIF(count(*),0),
 'latest_sample_at',max(created_at) FILTER (WHERE ` + column + ` IS NOT NULL))`
}

func upstreamWaitValue(item, key string) string {
	return `CASE WHEN ` + item + `->'` + key + `'->>'status'='measured'
 AND jsonb_typeof(` + item + `->'` + key + `'->'ms')='number'
 AND jsonb_typeof(detail_total_ms)='number'
 THEN CASE WHEN (` + item + `->'` + key + `'->>'ms')::numeric BETWEEN 0 AND (detail_total_ms#>>'{}')::numeric
 THEN (` + item + `->'` + key + `'->>'ms')::numeric END END`
}

var upstreamOperationsRawCache = `/* operations:raw_cache */ ` + upstreamOperationsBase + `, cache_traces AS (
 SELECT scoped.account_id,scoped.created_at,scoped.public_model,scoped.upstream_model,scoped.service_tier,scoped.reasoning_effort,scoped.stream,
 j.raw_cache cache,j.raw_upstream identity,j.version#>>'{}' trace_version,
 ` + upstreamTrafficSource + ` AS traffic_source,j.attempts AS detail_attempts,j.latency AS detail_latency,j.total_ms AS detail_total_ms,j.truncated AS detail_truncated,j.ttft_mode AS detail_ttft_mode,j.status AS detail_status,j.final_response_attempt AS detail_final_response_attempt
 FROM scoped LEFT JOIN LATERAL (
  -- Count before testing retention. Even one expired duplicate makes the
  -- final report ambiguous. Only expand the single surviving JSON value.
  SELECT detail #> '{}' AS detail FROM (
   SELECT detail,created_at,count(*) OVER () AS copies FROM (
    SELECT detail,created_at FROM request_timing_details
    WHERE usage_log_id=scoped.id AND scoped.created_at>=statement_timestamp()-interval '30 days' LIMIT 2
   ) limited
  ) retained WHERE copies=1 AND created_at>=statement_timestamp()-interval '30 days' OFFSET 0
 ) trace ON true
 CROSS JOIN LATERAL ` + upstreamTimingDetailRecord("trace.detail") + `
), raw_samples AS (
 SELECT *,
 COALESCE(trace_version='1' AND identity->>'version'='1' AND identity->>'status'='observed'
  AND identity->>'account_id'=account_id::text AND identity->>'transport' IN ('http','ws_turn')
  AND identity->>'credential_source'=CASE identity->>'transport' WHEN 'http' THEN 'http_transport_handoff' ELSE 'websocket_handshake_credentials' END
  AND ` + upstreamValidFingerprint("identity->>'credential_fingerprint'") + `
  AND ` + upstreamValidFingerprint("identity->>'route_fingerprint'") + `,false) identity_known
 FROM cache_traces ` + rawCacheObservationJoins + `
 -- Evaluate fingerprint validation once before both transport joins.
 OFFSET 0
), identified AS (
 SELECT *,raw_valid AND identity_known AS observed,
 CASE WHEN identity_known THEN identity->>'credential_fingerprint' END credential_fingerprint,
 CASE WHEN identity_known THEN identity->>'route_fingerprint' END route_fingerprint,
 CASE WHEN identity_known THEN identity->>'transport' END transport,
 CASE cache->>'source' WHEN 'canonical_responses_terminal_usage' THEN 'responses'
 WHEN 'canonical_messages_cumulative_usage' THEN 'messages' WHEN 'canonical_gemini_usage_metadata' THEN 'gemini'
 WHEN 'canonical_chat_completions_usage' THEN 'chat_completions' END protocol
 FROM raw_samples
), attributed AS (
 -- Only retain scalar metrics for the three consumers, not the large trace arrays.
 SELECT account_id,created_at,public_model,upstream_model,service_tier,reasoning_effort,stream,
 traffic_source,identity_known,credential_fingerprint,route_fingerprint,transport,protocol,
 observed,raw_input,raw_read,` + upstreamWaitValue("latency.item", "post_upload_first_byte_wait") + ` wait_first_byte,
 CASE WHEN NOT COALESCE(physical.item->'events' ? 'typed_content_truncated',false)
 THEN CASE transport WHEN 'ws_turn' THEN ` + upstreamWaitValue("ws_latency.item", "first_event") + `
 ELSE ` + upstreamWaitValue("latency.item", "post_upload_first_event_wait") + ` END END wait_first_event,
 CASE WHEN NOT COALESCE(physical.item->'events' ? 'typed_content_truncated',false)
 THEN CASE transport WHEN 'ws_turn' THEN ` + upstreamWaitValue("ws_latency.item", "first_reasoning") + `
 ELSE ` + upstreamWaitValue("latency.item", "post_upload_first_reasoning_wait") + ` END END wait_first_reasoning,
 CASE WHEN NOT COALESCE(physical.item->'events' ? 'typed_content_truncated',false)
 THEN CASE transport WHEN 'ws_turn' THEN ` + upstreamWaitValue("ws_latency.item", "first_text") + `
 ELSE ` + upstreamWaitValue("latency.item", "post_upload_first_text_wait") + ` END END wait_first_text
 FROM identified
 LEFT JOIN LATERAL ` + upstreamUniqueAttempt("detail_attempts", "identity->>'attempt_number'",
	`identity_known AND identity->>'attempt_number' ~ '^([1-9]|[12][0-9]|3[0-2])$'
  AND jsonb_typeof(identity->'attempt_number')='number' AND COALESCE(detail_truncated#>>'{}','false')='false'`) + ` physical ON true
 LEFT JOIN LATERAL ` + upstreamUniqueAttempt("detail_latency->'attempts'", "identity->>'attempt_number'",
	`transport='http' AND detail_latency->>'version'='1' AND physical.item->>'kind'='http'
  AND physical.item->>'account_id'=identity->>'account_id'
  AND physical.item->>'route_fingerprint'=route_fingerprint
  AND physical.item->'upstream_credential'->>'status'='observed'
  AND physical.item->'upstream_credential'->>'source'='http_transport_handoff'
  AND physical.item->'upstream_credential'->>'fingerprint'=credential_fingerprint`) + ` latency ON true
 LEFT JOIN LATERAL (SELECT detail_latency->'ws_turn' item) ws_latency
 ON transport='ws_turn' AND detail_ttft_mode#>>'{}'='ws_turn' AND detail_status#>>'{}'='0'
  AND detail_latency->>'version'='1'
  AND detail_latency->'ws_turn'->>'source'='physical_ws_turn_generation_start'
  AND detail_latency->'ws_turn'->>'number'='1'
  AND jsonb_typeof(detail_latency->'ws_turn'->'number')='number'
  AND COALESCE(detail_final_response_attempt#>>'{}','0') IN ('0','1')
  AND CASE jsonb_typeof(detail_attempts) WHEN 'array' THEN jsonb_array_length(detail_attempts)=1 ELSE false END
  AND physical.item->>'kind'='ws_turn' AND physical.item->>'number'='1'
  AND physical.item->>'status'='0' AND COALESCE(physical.item->>'parent','0')='0'
  AND physical.item->>'account_id'=identity->>'account_id'
  AND physical.item->>'route_fingerprint'=route_fingerprint
  AND physical.item->'upstream_credential'->>'status'='observed'
  AND physical.item->'upstream_credential'->>'source'='websocket_handshake_credentials'
  AND physical.item->'upstream_credential'->>'fingerprint'=credential_fingerprint
), buckets AS (
 SELECT account_id,credential_fingerprint,route_fingerprint,transport,protocol,traffic_source,
 public_model,upstream_model,service_tier,reasoning_effort,stream,
 'not_observed'::text AS upstream_group_status,` + upstreamRawCacheAggregate + `,
 jsonb_build_object('version',1,'source',CASE transport WHEN 'ws_turn' THEN 'canonical_physical_ws_turn_generation_start'
 ELSE 'canonical_final_physical_http_attempt' END,
 'first_byte',` + upstreamWaitAggregate("wait_first_byte") + `,
 'first_event',` + upstreamWaitAggregate("wait_first_event") + `,
 'first_reasoning',` + upstreamWaitAggregate("wait_first_reasoning") + `,
 'first_text',` + upstreamWaitAggregate("wait_first_text") + `) waits
 FROM attributed GROUP BY account_id,credential_fingerprint,route_fingerprint,transport,protocol,traffic_source,
 public_model,upstream_model,service_tier,reasoning_effort,stream
), summary AS (SELECT ` + upstreamRawCacheAggregate + ` FROM attributed)
 SELECT jsonb_build_object('source','canonical_final_transport_cache_reports',
 'scope','recorded_usage_unique_retained_trace_final_credentials; upstream_group_not_observed',
 'retention_days',30,'summary',(SELECT to_jsonb(s) FROM summary s),'total',(SELECT count(*) FROM buckets),
 'traffic',` + upstreamTrafficSummary + `,
 'rows',COALESCE((SELECT jsonb_agg(to_jsonb(b)) FROM (
  SELECT * FROM buckets ORDER BY requests DESC,account_id,credential_fingerprint NULLS LAST,
  route_fingerprint NULLS LAST,transport NULLS LAST,protocol NULLS LAST,public_model,upstream_model NULLS LAST,
  service_tier NULLS LAST,reasoning_effort NULLS LAST,stream,traffic_source LIMIT $9 OFFSET $10
 )b),'[]'::jsonb))`

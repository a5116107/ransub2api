-- Check for a second retained copy without scanning unrelated time windows.
CREATE INDEX CONCURRENTLY IF NOT EXISTS request_timing_details_trace_usage_idx
    ON request_timing_details (trace_id, usage_log_id);

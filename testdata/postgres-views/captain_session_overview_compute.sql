CREATE OR REPLACE VIEW public.captain_session_overview_compute AS
SELECT
  s.id,
  s.provider_session_id,
  s.source,
  s.provider,
  s.host_id,
  s.parent_session_id,
  s.root_session_id,
  COALESCE(s.root_session_id, s.id) AS thread_id,
  s.path,
  sel.history_file,
  sel.source_kind,
  sel.parser_version,
  s.project,
  s.cwd,
  s.title,
  s.initial_prompt,
  s.slug,
  s.agent_type,
  s.description,
  s.cli_version,
  s.lifecycle_status,
  s.activity_state,
  s.health_state,
  s.state_reason,
  s.state_version,
  s.state_observed_at,
  s.git,
  s.metadata,
  s.started_at,
  s.ended_at,
  s.last_activity_at,
  s.created_at,
  s.updated_at,
  sel.process_id,
  sel.pid,
  sel.process_status,
  sel.command,
  sel.process_cwd,
  sel.surface,
  sel.process_started_at,
  sel.last_heartbeat_at,
  sel.lease_owner,
  sel.lease_expires_at,
  sel.process_ended_at,
  sel.process_active,
  COALESCE(message_stats.message_count, 0) AS message_count,
  COALESCE(message_stats.tool_call_count, 0) AS tool_call_count,
  COALESCE(event_stats.event_count, 0) AS event_count,
  COALESCE(call_stats.turn_count, 0) AS turn_count,
  COALESCE(call_stats.model_call_count, 0) AS model_call_count,
  sel.agent_count,
  COALESCE(prompt_stats.prompt_run_count, 0) AS prompt_run_count,
  COALESCE(plan_stats.plan_count, 0) AS plan_count,
  COALESCE(request_stats.pending_request_count, 0) AS pending_request_count,
  COALESCE(request_stats.approved_request_count, 0) AS approved_request_count,
  COALESCE(request_stats.denied_request_count, 0) AS denied_request_count,
  COALESCE(file_stats.file_read_count, 0) AS file_read_count,
  COALESCE(file_stats.file_written_count, 0) AS file_written_count,
  sel.model,
  sel.model_provider,
  sel.model_mode,
  sel.effort,
  sel.context_tokens,
  sel.context_window_tokens,
  sel.context_free_percent,
  COALESCE(call_stats.input_tokens, 0) AS input_tokens,
  COALESCE(call_stats.output_tokens, 0) AS output_tokens,
  COALESCE(call_stats.reasoning_tokens, 0) AS reasoning_tokens,
  COALESCE(call_stats.cache_read_tokens, 0) AS cache_read_tokens,
  COALESCE(call_stats.cache_write_tokens, 0) AS cache_write_tokens,
  COALESCE(call_stats.input_tokens, 0)
    + COALESCE(call_stats.output_tokens, 0)
    + COALESCE(call_stats.reasoning_tokens, 0)
    + COALESCE(call_stats.cache_read_tokens, 0)
    + COALESCE(call_stats.cache_write_tokens, 0) AS total_tokens,
  COALESCE(call_stats.cost_usd, 0::numeric) AS cost_usd,
  sel.process_source,
  sel.cpu_percent,
  sel.memory_percent,
  sel.memory_rss_bytes,
  sel.process_sampled_at,
  sel.execution_mode,
  COALESCE(call_stats.provider_cost_usd, 0::numeric) AS provider_cost_usd,
  COALESCE(call_stats.input_cost, 0::numeric) AS input_cost,
  COALESCE(call_stats.output_cost, 0::numeric) AS output_cost,
  COALESCE(call_stats.reasoning_cost, 0::numeric) AS reasoning_cost,
  COALESCE(call_stats.cache_read_cost, 0::numeric) AS cache_read_cost,
  COALESCE(call_stats.cache_write_cost, 0::numeric) AS cache_write_cost,
  s.claude_cli_cost_usd,
  s.claude_cli_cost_observed_at,
  s.parent_relation,
  -- Not part of the view: the session list's inactive-empty filter.
  sel.source_path_present,
  COALESCE(execution_stats.execution_run_count, 0) AS execution_run_count
FROM public.captain_sessions s
JOIN public.captain_session_overview_selections sel ON sel.id = s.id
LEFT JOIN LATERAL (
  SELECT
    count(*)::bigint AS message_count,
    COALESCE(sum(public.captain_message_tool_call_count(m.parts)), 0)::bigint AS tool_call_count
  FROM public.captain_messages m
  WHERE m.session_id = s.id
) message_stats ON true
LEFT JOIN LATERAL (
  SELECT count(*)::bigint AS event_count
  FROM public.captain_events e
  WHERE e.session_id = s.id
) event_stats ON true
LEFT JOIN LATERAL (
  SELECT
    count(DISTINCT t.id)::bigint AS turn_count,
    count(c.id)::bigint AS model_call_count,
    COALESCE(sum(c.input_tokens), 0)::bigint AS input_tokens,
    COALESCE(sum(c.output_tokens), 0)::bigint AS output_tokens,
    COALESCE(sum(c.reasoning_tokens), 0)::bigint AS reasoning_tokens,
    COALESCE(sum(c.cache_read_tokens), 0)::bigint AS cache_read_tokens,
    COALESCE(sum(c.cache_write_tokens), 0)::bigint AS cache_write_tokens,
    COALESCE(sum(
      CASE
        WHEN c.provider_cost_usd > 0 THEN c.provider_cost_usd
        ELSE c.input_cost + c.output_cost + c.reasoning_cost + c.cache_read_cost + c.cache_write_cost
      END
    ) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS cost_usd,
    COALESCE(sum(c.provider_cost_usd) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS provider_cost_usd,
    COALESCE(sum(c.input_cost) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS input_cost,
    COALESCE(sum(c.output_cost) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS output_cost,
    COALESCE(sum(c.reasoning_cost) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS reasoning_cost,
    COALESCE(sum(c.cache_read_cost) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS cache_read_cost,
    COALESCE(sum(c.cache_write_cost) FILTER (WHERE upper(c.currency) = 'USD'), 0::numeric) AS cache_write_cost
  FROM public.captain_turns t
  LEFT JOIN public.captain_model_calls c ON c.turn_id = t.id
  WHERE t.session_id = s.id
) call_stats ON true
LEFT JOIN LATERAL (
  SELECT count(*)::bigint AS prompt_run_count
  FROM public.captain_prompt_runs r
  WHERE r.session_id = s.id
) prompt_stats ON true
LEFT JOIN LATERAL (
  SELECT count(*)::bigint AS execution_run_count
  FROM public.captain_prompt_runs r
  WHERE r.execution_session_id = s.id
) execution_stats ON true
LEFT JOIN LATERAL (
  SELECT count(*)::bigint AS plan_count
  FROM public.captain_plans p
  WHERE p.source_session_id = s.id
) plan_stats ON true
LEFT JOIN LATERAL (
  SELECT
    count(*) FILTER (WHERE r.state = 'pending')::bigint AS pending_request_count,
    count(*) FILTER (WHERE r.state IN ('approved', 'answered'))::bigint AS approved_request_count,
    count(*) FILTER (WHERE r.state = 'denied')::bigint AS denied_request_count
  FROM public.captain_turn_requests r
  WHERE r.session_id = s.id AND r.kind <> 'prompt'
) request_stats ON true
LEFT JOIN LATERAL (
  SELECT
    count(*) FILTER (WHERE a.kind = 'file.read')::bigint AS file_read_count,
    count(*) FILTER (WHERE a.kind IN ('file.write', 'file.edit', 'file.delete'))::bigint AS file_written_count
  FROM public.captain_artifacts a
  WHERE a.session_id = s.id
    AND a.kind LIKE 'file.%'
) file_stats ON true;

CREATE OR REPLACE VIEW public.captain_session_overview
WITH (security_barrier = true)
AS
SELECT
  o.id, o.provider_session_id, o.source, o.provider, o.host_id, o.parent_session_id,
  o.root_session_id, o.thread_id, o.path, o.history_file, o.source_kind, o.parser_version,
  o.project, o.cwd, o.title, o.initial_prompt, o.slug, o.agent_type, o.description,
  o.cli_version, o.lifecycle_status, o.activity_state, o.health_state, o.state_reason,
  o.state_version, o.state_observed_at, o.git, o.metadata, o.started_at, o.ended_at,
  o.last_activity_at, o.created_at, o.updated_at,
  CASE
    WHEN o.started_at IS NULL THEN NULL
    ELSE EXTRACT(EPOCH FROM COALESCE(o.ended_at, clock_timestamp()) - o.started_at)
  END AS duration_seconds,
  o.process_id, o.pid, o.process_status, o.command, o.process_cwd, o.surface,
  o.process_started_at, o.last_heartbeat_at, o.lease_owner, o.lease_expires_at,
  o.process_ended_at, o.process_active, o.message_count, o.tool_call_count, o.event_count,
  o.turn_count, o.model_call_count, o.agent_count, o.prompt_run_count, o.plan_count,
  o.pending_request_count, o.approved_request_count, o.denied_request_count, o.file_read_count,
  o.file_written_count, o.model, o.model_provider, o.model_mode, o.effort, o.context_tokens,
  o.context_window_tokens, o.context_free_percent, o.input_tokens, o.output_tokens,
  o.reasoning_tokens, o.cache_read_tokens, o.cache_write_tokens, o.total_tokens, o.cost_usd,
  o.process_source, o.cpu_percent, o.memory_percent, o.memory_rss_bytes, o.process_sampled_at,
  o.execution_mode, o.provider_cost_usd, o.input_cost, o.output_cost, o.reasoning_cost,
  o.cache_read_cost, o.cache_write_cost, o.claude_cli_cost_usd, o.claude_cli_cost_observed_at,
  o.parent_relation
FROM public.captain_session_overview_rows o;

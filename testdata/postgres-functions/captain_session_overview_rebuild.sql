CREATE OR REPLACE FUNCTION public.captain_session_overview_rebuild(ids uuid[] DEFAULT NULL)
RETURNS bigint
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
DECLARE
  target uuid[];
  rebuilt bigint;
BEGIN
  IF ids IS NULL THEN
    target := ARRAY(SELECT s.id FROM public.captain_sessions s ORDER BY s.id);
  ELSE
    target := ARRAY(SELECT DISTINCT i FROM unnest(ids) i WHERE i IS NOT NULL ORDER BY i);
  END IF;

  INSERT INTO public.captain_session_overview_rows (id)
  SELECT s.id FROM public.captain_sessions s WHERE s.id = ANY (target) ORDER BY s.id
  ON CONFLICT (id) DO NOTHING;

  PERFORM 1 FROM public.captain_session_overview_rows o
  WHERE o.id = ANY (target) ORDER BY o.id FOR UPDATE;

  UPDATE public.captain_session_overview_rows o
     SET (id, provider_session_id, source, provider, host_id, parent_session_id, root_session_id,
          thread_id, path, history_file, source_kind, parser_version, project, cwd, title,
          initial_prompt, slug, agent_type, description, cli_version, lifecycle_status,
          activity_state, health_state, state_reason, state_version, state_observed_at, git,
          metadata, started_at, ended_at, last_activity_at, created_at, updated_at, process_id,
          pid, process_status, command, process_cwd, surface, process_started_at,
          last_heartbeat_at, lease_owner, lease_expires_at, process_ended_at, process_active,
          message_count, tool_call_count, event_count, turn_count, model_call_count, agent_count,
          prompt_run_count, plan_count, pending_request_count, approved_request_count,
          denied_request_count, file_read_count, file_written_count, model, model_provider,
          model_mode, effort, context_tokens, context_window_tokens, context_free_percent,
          input_tokens, output_tokens, reasoning_tokens, cache_read_tokens, cache_write_tokens,
          total_tokens, cost_usd, process_source, cpu_percent, memory_percent, memory_rss_bytes,
          process_sampled_at, execution_mode, provider_cost_usd, input_cost, output_cost,
          reasoning_cost, cache_read_cost, cache_write_cost, claude_cli_cost_usd,
          claude_cli_cost_observed_at, parent_relation, source_path_present, execution_run_count)
       = ROW(x.*)
    FROM public.captain_session_overview_compute x
   WHERE x.id = o.id
     AND o.id = ANY (target)
     -- Filtering the view side too pushes the ids into the view's
     -- captain_sessions scan; with only the overview side filtered the planner
     -- aggregated every session (measured: >11 min for a 500-id batch on 24k
     -- sessions, against 5.7 s with this predicate).
     AND x.id = ANY (target);
  GET DIAGNOSTICS rebuilt = ROW_COUNT;
  RETURN rebuilt;
END;
$$;

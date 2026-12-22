CREATE OR REPLACE FUNCTION public.captain_prompt_run_overview_refresh(p_ids uuid[])
RETURNS void
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
DECLARE
  ids uuid[];
BEGIN
  ids := ARRAY(SELECT DISTINCT id FROM unnest(p_ids) AS id WHERE id IS NOT NULL ORDER BY id);
  IF cardinality(ids) = 0 THEN
    RETURN;
  END IF;
  -- The rows are NOT NULL throughout, so the row to lock is a computed one;
  -- the upsert below recomputes it under the lock.
  INSERT INTO public.captain_prompt_run_overview_rows
  SELECT * FROM public.captain_prompt_run_overview_rebuild(ARRAY(
    SELECT m.run_id FROM unnest(ids) AS m(run_id)
    WHERE NOT EXISTS (SELECT 1 FROM public.captain_prompt_run_overview_rows o WHERE o.id = m.run_id)
  )) ORDER BY id
  ON CONFLICT (id) DO NOTHING;
  PERFORM 1 FROM public.captain_prompt_run_overview_rows o
  WHERE o.id = ANY (ids) ORDER BY o.id FOR UPDATE;
  INSERT INTO public.captain_prompt_run_overview_rows AS o
  SELECT * FROM public.captain_prompt_run_overview_rebuild(ids) ORDER BY id
  ON CONFLICT (id) DO UPDATE SET (
    session_id, root_session_id, batch_id, parent_run_id, input_plan_id,
    input_plan_revision_id, origin, spec_profile, admission_key, rendered_spec,
    prompt_markdown, verification_markdown, phase, state, current_iteration,
    result_text, result_json, error, version, queued_at, started_at, finished_at,
    created_at, updated_at, iteration_count, succeeded_iteration_count,
    failed_iteration_count, latest_iteration_id, latest_iteration,
    latest_iteration_state, latest_iteration_feedback, latest_verification_result,
    latest_iteration_error, latest_iteration_started_at, latest_iteration_finished_at,
    model_call_count, input_tokens, output_tokens, reasoning_tokens,
    cache_read_tokens, cache_write_tokens, total_tokens, cost_usd, plan_count,
    latest_plan_id, latest_plan_approval_state, latest_plan_revision,
    execution_session_id, turn_id, runtime, provider_checkpoint_codec,
    provider_checkpoint_version, provider_cost_usd, input_cost, output_cost,
    reasoning_cost, cache_read_cost, cache_write_cost, workspace, verify_only,
    plan_mode, pending_turn_request_count
  ) = (
    EXCLUDED.session_id, EXCLUDED.root_session_id, EXCLUDED.batch_id, EXCLUDED.parent_run_id, EXCLUDED.input_plan_id,
    EXCLUDED.input_plan_revision_id, EXCLUDED.origin, EXCLUDED.spec_profile, EXCLUDED.admission_key, EXCLUDED.rendered_spec,
    EXCLUDED.prompt_markdown, EXCLUDED.verification_markdown, EXCLUDED.phase, EXCLUDED.state, EXCLUDED.current_iteration,
    EXCLUDED.result_text, EXCLUDED.result_json, EXCLUDED.error, EXCLUDED.version, EXCLUDED.queued_at, EXCLUDED.started_at, EXCLUDED.finished_at,
    EXCLUDED.created_at, EXCLUDED.updated_at, EXCLUDED.iteration_count, EXCLUDED.succeeded_iteration_count,
    EXCLUDED.failed_iteration_count, EXCLUDED.latest_iteration_id, EXCLUDED.latest_iteration,
    EXCLUDED.latest_iteration_state, EXCLUDED.latest_iteration_feedback, EXCLUDED.latest_verification_result,
    EXCLUDED.latest_iteration_error, EXCLUDED.latest_iteration_started_at, EXCLUDED.latest_iteration_finished_at,
    EXCLUDED.model_call_count, EXCLUDED.input_tokens, EXCLUDED.output_tokens, EXCLUDED.reasoning_tokens,
    EXCLUDED.cache_read_tokens, EXCLUDED.cache_write_tokens, EXCLUDED.total_tokens, EXCLUDED.cost_usd, EXCLUDED.plan_count,
    EXCLUDED.latest_plan_id, EXCLUDED.latest_plan_approval_state, EXCLUDED.latest_plan_revision,
    EXCLUDED.execution_session_id, EXCLUDED.turn_id, EXCLUDED.runtime, EXCLUDED.provider_checkpoint_codec,
    EXCLUDED.provider_checkpoint_version, EXCLUDED.provider_cost_usd, EXCLUDED.input_cost, EXCLUDED.output_cost,
    EXCLUDED.reasoning_cost, EXCLUDED.cache_read_cost, EXCLUDED.cache_write_cost, EXCLUDED.workspace, EXCLUDED.verify_only,
    EXCLUDED.plan_mode, EXCLUDED.pending_turn_request_count
  )
  WHERE ROW(o.*) IS DISTINCT FROM ROW(EXCLUDED.*);
END;
$$;

CREATE OR REPLACE FUNCTION public.captain_notify_row_identity(
  p_table text,
  p_op text,
  p_id uuid,
  p_session_id uuid,
  p_root_session_id uuid,
  p_prompt_run_id uuid
)
RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
  SELECT pg_notify('captain_row_change', jsonb_strip_nulls(jsonb_build_object(
    'table', p_table,
    'op', p_op,
    'id', p_id,
    'sessionId', p_session_id,
    'rootSessionId', p_root_session_id,
    'promptRunId', p_prompt_run_id
  ))::text);
$$;

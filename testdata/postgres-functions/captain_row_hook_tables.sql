CREATE OR REPLACE FUNCTION public.captain_row_hook_tables()
RETURNS text[]
LANGUAGE sql
IMMUTABLE
AS $$
  SELECT ARRAY['captain_sessions', 'captain_prompt_runs', 'captain_turn_requests', 'captain_prompt_run_iterations',
               'captain_session_overview_rows', 'captain_prompt_run_overview_rows'];
$$;

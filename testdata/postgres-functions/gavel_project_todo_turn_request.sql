CREATE OR REPLACE FUNCTION public.gavel_project_todo_turn_request(p_request_id uuid)
RETURNS integer
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
  request record;
BEGIN
  SELECT turn.prompt_run_id,
         GREATEST(turn.created_at, COALESCE(turn.resolved_at, turn.created_at)) AS activity_at
    INTO request
    FROM public.captain_turn_requests turn
   WHERE turn.id = p_request_id;
  IF NOT FOUND OR request.prompt_run_id IS NULL THEN
    RETURN 0;
  END IF;
  RETURN public.gavel_touch_todo_prompt_run(request.prompt_run_id, request.activity_at);
END
$$;

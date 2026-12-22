CREATE OR REPLACE FUNCTION public.gavel_project_todo_root_session(p_session_id uuid)
RETURNS integer
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
  target record;
BEGIN
  SELECT COALESCE(session.root_session_id, session.id) AS root_id,
         GREATEST(
           COALESCE(session.last_activity_at, '-infinity'::timestamptz),
           COALESCE(session.state_observed_at, '-infinity'::timestamptz),
           COALESCE(session.started_at, '-infinity'::timestamptz),
           COALESCE(session.ended_at, '-infinity'::timestamptz),
           session.updated_at
         ) AS activity_at
    INTO target
    FROM public.captain_sessions session
   WHERE session.id = p_session_id;
  IF NOT FOUND THEN
    RETURN 0;
  END IF;
  IF public.gavel_touch_todo_issue(target.root_id, target.activity_at) THEN
    RETURN 1;
  END IF;
  RETURN 0;
END
$$;

CREATE OR REPLACE FUNCTION public.captain_project_prompt_run_lifecycle()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
DECLARE
  lifecycle public.captain_session_lifecycle_status;
  settled boolean;
  terminal boolean;
  target uuid;
BEGIN
  CASE NEW.state
    WHEN 'pending' THEN
      RETURN NULL;
    WHEN 'running', 'waiting' THEN
      lifecycle := 'running';
    ELSE
      lifecycle := NEW.state::text::public.captain_session_lifecycle_status;
  END CASE;
  settled := lifecycle <> 'running';
  IF settled AND NEW.runtime ->> 'mode' = 'chat' THEN
    lifecycle := 'running';
  END IF;
  terminal := lifecycle <> 'running';

  FOREACH target IN ARRAY ARRAY[NEW.session_id, NEW.execution_session_id] LOOP
    CONTINUE WHEN target IS NULL;
    CONTINUE WHEN EXISTS (
      SELECT 1
        FROM public.captain_prompt_runs newer
       WHERE (newer.session_id = target OR newer.execution_session_id = target)
         AND newer.state <> 'pending'
         AND (newer.created_at, newer.id) > (NEW.created_at, NEW.id)
    );

    UPDATE public.captain_sessions s
       SET lifecycle_status = lifecycle,
           activity_state = CASE WHEN settled THEN 'idle' ELSE s.activity_state END,
           state_reason = CASE WHEN terminal THEN NULLIF(btrim(NEW.error), '') END,
           started_at = COALESCE(s.started_at, NEW.started_at),
           ended_at = CASE
             WHEN terminal THEN GREATEST(NEW.finished_at, COALESCE(s.started_at, NEW.started_at))
           END
     WHERE s.id = target
       AND (s.lifecycle_status IS DISTINCT FROM lifecycle
            OR (settled AND NOT terminal AND s.activity_state IS DISTINCT FROM 'idle'))
       AND NOT (settled AND s.lifecycle_status IN ('partial', 'interrupted'));
  END LOOP;

  RETURN NULL;
END;
$$;

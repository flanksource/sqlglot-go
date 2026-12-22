CREATE OR REPLACE FUNCTION public.captain_overview_flush()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
DECLARE
  runs uuid[];
  sessions uuid[];
BEGIN
  WITH taken AS (
    DELETE FROM public.captain_overview_pending p
    WHERE p.txid = pg_current_xact_id()
    RETURNING p.kind, p.id
  )
  SELECT ARRAY(SELECT t.id FROM taken t WHERE t.kind = 'prompt_run' ORDER BY t.id),
         ARRAY(SELECT t.id FROM taken t WHERE t.kind = 'session' ORDER BY t.id)
    INTO runs, sessions;
  IF cardinality(runs) > 0 THEN
    PERFORM public.captain_prompt_run_overview_refresh(runs);
  END IF;
  IF cardinality(sessions) > 0 THEN
    PERFORM public.captain_session_overview_rebuild(sessions);
  END IF;
  RETURN NULL;
END;
$$;

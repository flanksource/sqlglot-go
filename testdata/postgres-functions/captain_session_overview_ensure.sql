CREATE OR REPLACE FUNCTION public.captain_session_overview_ensure(batch_limit integer DEFAULT NULL)
RETURNS boolean
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
DECLARE
  missing uuid[];
BEGIN
  IF batch_limit IS NOT NULL AND batch_limit < 1 THEN
    RAISE EXCEPTION 'captain_session_overview_ensure batch_limit must be positive, got %', batch_limit;
  END IF;
  missing := ARRAY(
    SELECT s.id
    FROM public.captain_sessions s
    WHERE NOT EXISTS (SELECT 1 FROM public.captain_session_overview_rows o WHERE o.id = s.id)
    ORDER BY COALESCE(s.last_activity_at, s.started_at, s.created_at) DESC, s.id DESC
    LIMIT batch_limit
  );
  IF cardinality(missing) = 0 THEN
    RETURN false;
  END IF;
  PERFORM public.captain_session_overview_rebuild(missing);
  RETURN true;
END;
$$;

CREATE OR REPLACE FUNCTION public.captain_session_overview_lineage(seeds uuid[])
RETURNS uuid[]
LANGUAGE sql
STABLE
SET search_path = pg_catalog, public
AS $$
  WITH RECURSIVE up AS (
    SELECT s.id, s.parent_session_id, s.root_session_id
    FROM public.captain_sessions s
    WHERE s.id = ANY (seeds)
    UNION
    SELECT p.id, p.parent_session_id, p.root_session_id
    FROM public.captain_sessions p
    JOIN up ON p.id = up.parent_session_id
  )
  SELECT ARRAY(SELECT up.id FROM up UNION SELECT up.root_session_id FROM up WHERE up.root_session_id IS NOT NULL)
$$;

CREATE OR REPLACE FUNCTION public.captain_overview_enqueue(p_kind text, p_ids uuid[])
RETURNS void
LANGUAGE sql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
  INSERT INTO public.captain_overview_pending (txid, kind, id)
  SELECT DISTINCT pg_current_xact_id(), p_kind, queued.id
  FROM unnest(p_ids) AS queued(id)
  WHERE queued.id IS NOT NULL
  ON CONFLICT DO NOTHING
$$;

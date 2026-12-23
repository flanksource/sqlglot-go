CREATE OR REPLACE FUNCTION public.captain_overview_queue()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
DECLARE
  changed text := public.captain_session_overview_changed(TG_OP);
  branches text[] := '{}';
BEGIN
  IF TG_NARGS = 0 OR TG_NARGS % 2 <> 0 THEN
    RAISE EXCEPTION 'captain_overview_queue on % needs (kind, expression) pairs, got % arguments',
      TG_TABLE_NAME, TG_NARGS;
  END IF;
  FOR i IN 0 .. TG_NARGS - 1 BY 2 LOOP
    branches := branches || format('SELECT %L::text AS kind, (%s)::uuid AS id FROM %s c',
      TG_ARGV[i], TG_ARGV[i + 1], changed);
  END LOOP;
  EXECUTE format(
    'INSERT INTO public.captain_overview_pending (txid, kind, id)
     SELECT DISTINCT pg_current_xact_id(), q.kind, q.id FROM (%s) q
     WHERE q.id IS NOT NULL
     ON CONFLICT DO NOTHING',
    array_to_string(branches, ' UNION ALL '));
  RETURN NULL;
END;
$$;

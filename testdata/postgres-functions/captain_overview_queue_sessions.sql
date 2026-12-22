CREATE OR REPLACE FUNCTION public.captain_overview_queue_sessions()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
BEGIN
  CASE TG_OP
    WHEN 'INSERT' THEN
      PERFORM public.captain_overview_enqueue('session', ARRAY(SELECT n.id FROM new_rows n)
        || public.captain_session_overview_lineage(
          ARRAY(SELECT unnest(ARRAY[n.parent_session_id, n.root_session_id]) FROM new_rows n)));
    WHEN 'DELETE' THEN
      PERFORM public.captain_overview_enqueue('session', public.captain_session_overview_lineage(
        ARRAY(SELECT unnest(ARRAY[o.parent_session_id, o.root_session_id]) FROM old_rows o)));
    ELSE
      PERFORM public.captain_overview_enqueue('session', ARRAY(SELECT n.id FROM new_rows n)
        || public.captain_session_overview_lineage(ARRAY(
          SELECT unnest(ARRAY[n.parent_session_id, n.root_session_id, o.parent_session_id, o.root_session_id])
          FROM new_rows n
          JOIN old_rows o ON o.id = n.id
          WHERE (n.parent_session_id, n.root_session_id, n.parent_relation)
            IS DISTINCT FROM (o.parent_session_id, o.root_session_id, o.parent_relation))));
  END CASE;
  RETURN NULL;
END;
$$;

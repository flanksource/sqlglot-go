CREATE OR REPLACE FUNCTION public.captain_notify_session_overview_change()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
BEGIN
  PERFORM public.captain_call_row_hooks(TG_TABLE_NAME, TG_OP,
    ARRAY[NEW.id, NEW.id, COALESCE(NEW.root_session_id, NEW.id), NULL]);
  IF current_setting('captain.suppress_session_change', true) = 'on' THEN
    RETURN NULL;
  END IF;
  PERFORM pg_notify('captain_session_overview_change', NEW.id::text);
  RETURN NULL;
END;
$$;

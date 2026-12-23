CREATE OR REPLACE FUNCTION public.captain_notify_plan_change()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
BEGIN
  IF current_setting('captain.suppress_session_change', true) = 'on' THEN
    RETURN NEW;
  END IF;
  PERFORM pg_notify('captain_session_change', NEW.source_session_id::text);
  RETURN NEW;
END;
$$;

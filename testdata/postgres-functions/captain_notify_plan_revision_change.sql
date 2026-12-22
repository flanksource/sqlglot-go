CREATE OR REPLACE FUNCTION public.captain_notify_plan_revision_change()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
DECLARE
  session_id_value uuid;
BEGIN
  IF current_setting('captain.suppress_session_change', true) = 'on' THEN
    RETURN NEW;
  END IF;
  SELECT p.source_session_id
    INTO STRICT session_id_value
    FROM public.captain_plans p
   WHERE p.id = NEW.plan_id;
  PERFORM pg_notify('captain_session_change', session_id_value::text);
  RETURN NEW;
END;
$$;

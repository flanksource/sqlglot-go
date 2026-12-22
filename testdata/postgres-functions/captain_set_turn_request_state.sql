CREATE OR REPLACE FUNCTION public.captain_set_turn_request_state()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
BEGIN
  IF TG_OP = 'UPDATE' THEN
    IF ROW(
      NEW.state,
      NEW.response,
      NEW.resolved_by,
      NEW.reason
    ) IS DISTINCT FROM ROW(
      OLD.state,
      OLD.response,
      OLD.resolved_by,
      OLD.reason
    ) THEN
      NEW.version := OLD.version + 1;
    ELSE
      NEW.version := OLD.version;
    END IF;
  END IF;

  IF NEW.state = 'pending' THEN
    NEW.resolved_at := NULL;
  ELSE
    NEW.resolved_at := COALESCE(NEW.resolved_at, clock_timestamp());
    IF NEW.resolved_at < NEW.created_at THEN
      NEW.created_at := NEW.resolved_at;
    END IF;
  END IF;
  RETURN NEW;
END;
$$;

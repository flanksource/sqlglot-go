CREATE OR REPLACE FUNCTION public.captain_set_session_state()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
  observed_at timestamptz := clock_timestamp();
BEGIN
  IF TG_OP = 'UPDATE' THEN
    IF ROW(
      NEW.lifecycle_status,
      NEW.activity_state,
      NEW.health_state,
      NEW.state_reason
    ) IS DISTINCT FROM ROW(
      OLD.lifecycle_status,
      OLD.activity_state,
      OLD.health_state,
      OLD.state_reason
    ) THEN
      NEW.state_version := OLD.state_version + 1;
      NEW.state_observed_at := observed_at;
    ELSE
      NEW.state_version := OLD.state_version;
      NEW.state_observed_at := OLD.state_observed_at;
    END IF;
  END IF;

  IF NEW.lifecycle_status = 'running' THEN
    NEW.started_at := COALESCE(NEW.started_at, NEW.created_at, observed_at);
    NEW.ended_at := NULL;
  ELSIF NEW.lifecycle_status IN ('succeeded', 'partial', 'failed', 'cancelled', 'interrupted') THEN
    NEW.started_at := COALESCE(NEW.started_at, NEW.ended_at, NEW.created_at, observed_at);
    NEW.ended_at := COALESCE(NEW.ended_at, observed_at);
  END IF;

  RETURN NEW;
END;
$$;

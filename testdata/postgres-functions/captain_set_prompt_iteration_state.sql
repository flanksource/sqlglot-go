CREATE OR REPLACE FUNCTION public.captain_set_prompt_iteration_state()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
  observed_at timestamptz := clock_timestamp();
BEGIN
  IF NEW.state = 'running' THEN
    NEW.started_at := COALESCE(NEW.started_at, NEW.created_at, observed_at);
    NEW.finished_at := NULL;
  ELSIF NEW.state IN ('succeeded', 'failed', 'cancelled') THEN
    NEW.started_at := COALESCE(NEW.started_at, NEW.finished_at, NEW.created_at, observed_at);
    NEW.finished_at := COALESCE(NEW.finished_at, observed_at);
  END IF;
  RETURN NEW;
END;
$$;

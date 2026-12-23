CREATE OR REPLACE FUNCTION public.captain_sync_prompt_run_iteration()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
BEGIN
  UPDATE public.captain_prompt_runs
     SET current_iteration = GREATEST(current_iteration, NEW.iteration)
   WHERE id = NEW.prompt_run_id
     AND current_iteration < NEW.iteration;
  RETURN NEW;
END;
$$;

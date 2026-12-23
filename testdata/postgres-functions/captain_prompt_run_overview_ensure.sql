CREATE OR REPLACE FUNCTION public.captain_prompt_run_overview_ensure(batch_limit integer DEFAULT NULL)
RETURNS boolean
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
DECLARE
  missing uuid[];
BEGIN
  IF batch_limit IS NOT NULL AND batch_limit < 1 THEN
    RAISE EXCEPTION 'captain_prompt_run_overview_ensure batch_limit must be positive, got %', batch_limit;
  END IF;
  missing := ARRAY(
    SELECT r.id FROM public.captain_prompt_runs r
    WHERE NOT EXISTS (SELECT 1 FROM public.captain_prompt_run_overview_rows o WHERE o.id = r.id)
    ORDER BY r.created_at DESC, r.id DESC
    LIMIT batch_limit
  );
  IF cardinality(missing) = 0 THEN
    RETURN false;
  END IF;
  PERFORM public.captain_prompt_run_overview_refresh(missing);
  RETURN true;
END;
$$;

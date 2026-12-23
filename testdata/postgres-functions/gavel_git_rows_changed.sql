CREATE OR REPLACE FUNCTION public.gavel_git_rows_changed()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
  changed uuid;
BEGIN
  FOR changed IN SELECT DISTINCT repo_id FROM changed_rows ORDER BY repo_id LOOP
    PERFORM public.gavel_git_repo_changed(changed);
  END LOOP;
  RETURN NULL;
END
$$;

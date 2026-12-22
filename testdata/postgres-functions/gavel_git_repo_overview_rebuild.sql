CREATE OR REPLACE FUNCTION public.gavel_git_repo_overview_rebuild()
RETURNS integer
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
  affected integer := 0;
BEGIN
  INSERT INTO public.git_repo_overview AS overview (repo_id, refs_fingerprint, refs_scanned_at, generation)
  SELECT repo.id, CASE WHEN repo.error IS NULL THEN repo.refs_fingerprint END, repo.refs_scanned_at,
         nextval('public.git_repo_generation_seq')
  FROM public.git_repos repo
  ORDER BY repo.id
  ON CONFLICT (repo_id) DO UPDATE
    SET refs_fingerprint = EXCLUDED.refs_fingerprint,
        refs_scanned_at = GREATEST(overview.refs_scanned_at, EXCLUDED.refs_scanned_at),
        generation = EXCLUDED.generation;
  GET DIAGNOSTICS affected = ROW_COUNT;
  RETURN affected;
END
$$;

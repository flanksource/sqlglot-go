CREATE OR REPLACE FUNCTION public.gavel_git_repo_changed(p_repo_id uuid)
RETURNS void
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
BEGIN
  INSERT INTO public.git_repo_overview AS overview (repo_id, refs_fingerprint, refs_scanned_at, generation)
  SELECT repo.id, CASE WHEN repo.error IS NULL THEN repo.refs_fingerprint END, repo.refs_scanned_at,
         nextval('public.git_repo_generation_seq')
  FROM public.git_repos repo WHERE repo.id = p_repo_id
  ON CONFLICT (repo_id) DO UPDATE SET generation = EXCLUDED.generation;
  PERFORM pg_notify('gavel_git_change', p_repo_id::text);
END
$$;

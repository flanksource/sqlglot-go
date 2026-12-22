CREATE OR REPLACE FUNCTION public.gavel_git_worktree_overview_rebuild()
RETURNS integer
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
  affected integer := 0;
BEGIN
  INSERT INTO public.git_worktree_overview AS overview (repo_id, path, status_fingerprint, status_scanned_at)
  SELECT worktree.repo_id, worktree.path,
         CASE WHEN worktree.status_error IS NULL THEN worktree.status_fingerprint END,
         worktree.status_scanned_at
  FROM public.git_worktrees worktree
  ON CONFLICT (repo_id, path) DO UPDATE
    SET status_fingerprint = EXCLUDED.status_fingerprint,
        status_scanned_at = GREATEST(overview.status_scanned_at, EXCLUDED.status_scanned_at);
  GET DIAGNOSTICS affected = ROW_COUNT;
  RETURN affected;
END
$$;

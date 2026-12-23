CREATE OR REPLACE FUNCTION public.gavel_git_worktree_overview_sync()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
BEGIN
  INSERT INTO public.git_worktree_overview AS overview (repo_id, path, status_fingerprint, status_scanned_at)
  VALUES (
    NEW.repo_id, NEW.path,
    CASE WHEN NEW.status_error IS NULL THEN NEW.status_fingerprint END,
    NEW.status_scanned_at
  )
  ON CONFLICT (repo_id, path) DO UPDATE
    SET status_fingerprint = EXCLUDED.status_fingerprint,
        status_scanned_at = GREATEST(overview.status_scanned_at, EXCLUDED.status_scanned_at);
  RETURN NULL;
END
$$;

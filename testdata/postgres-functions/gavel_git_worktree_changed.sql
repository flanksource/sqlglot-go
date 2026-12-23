CREATE OR REPLACE FUNCTION public.gavel_git_worktree_changed()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
BEGIN
  PERFORM public.gavel_git_repo_changed(CASE WHEN TG_OP = 'DELETE' THEN OLD.repo_id ELSE NEW.repo_id END);
  RETURN NULL;
END
$$;

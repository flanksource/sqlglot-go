CREATE OR REPLACE FUNCTION public.gavel_git_overview_ensure()
RETURNS boolean
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
  repo uuid;
BEGIN
  IF (EXISTS (SELECT 1 FROM public.git_worktree_overview) OR NOT EXISTS (SELECT 1 FROM public.git_worktrees))
     AND (EXISTS (SELECT 1 FROM public.git_repo_overview) OR NOT EXISTS (SELECT 1 FROM public.git_repos)) THEN
    RETURN false;
  END IF;
  PERFORM public.gavel_git_worktree_overview_rebuild();
  PERFORM public.gavel_git_repo_overview_rebuild();
  FOR repo IN SELECT id FROM public.git_repos ORDER BY id LOOP
    PERFORM pg_notify('gavel_git_change', repo::text);
  END LOOP;
  RETURN true;
END
$$;

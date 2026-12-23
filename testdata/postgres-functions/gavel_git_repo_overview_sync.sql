CREATE OR REPLACE FUNCTION public.gavel_git_repo_overview_sync()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
  created boolean;
BEGIN
  INSERT INTO public.git_repo_overview AS overview (repo_id, refs_fingerprint, refs_scanned_at, generation)
  VALUES (NEW.id, CASE WHEN NEW.error IS NULL THEN NEW.refs_fingerprint END, NEW.refs_scanned_at,
          nextval('public.git_repo_generation_seq'))
  ON CONFLICT (repo_id) DO UPDATE
    SET refs_fingerprint = EXCLUDED.refs_fingerprint,
        refs_scanned_at = GREATEST(overview.refs_scanned_at, EXCLUDED.refs_scanned_at)
  RETURNING (xmax = 0) INTO created;
  IF TG_OP = 'UPDATE' AND (created OR
     (OLD.base_branch, OLD.base_sha, OLD.current_branch, OLD.base_checked_out, OLD.refs_fingerprint, OLD.error)
     IS DISTINCT FROM
     (NEW.base_branch, NEW.base_sha, NEW.current_branch, NEW.base_checked_out, NEW.refs_fingerprint, NEW.error)) THEN
    PERFORM public.gavel_git_repo_changed(NEW.id);
  END IF;
  RETURN NULL;
END
$$;

CREATE OR REPLACE FUNCTION public.gavel_touch_todo_issue(
  p_issue_id uuid,
  p_activity_at timestamptz
)
RETURNS boolean
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
  affected integer := 0;
BEGIN
  IF p_issue_id IS NULL OR p_activity_at IS NULL THEN
    RETURN false;
  END IF;
  UPDATE public.todo_issues
     SET updated_at = GREATEST(updated_at, p_activity_at)
   WHERE id = p_issue_id
     AND updated_at < p_activity_at;
  GET DIAGNOSTICS affected = ROW_COUNT;
  RETURN affected > 0;
END
$$;

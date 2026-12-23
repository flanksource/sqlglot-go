CREATE OR REPLACE FUNCTION public.gavel_touch_todo_prompt_run(
  p_prompt_run_id uuid,
  p_activity_at timestamptz
)
RETURNS integer
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
  linked record;
  changed_count integer := 0;
BEGIN
  IF p_prompt_run_id IS NULL OR p_activity_at IS NULL THEN
    RETURN 0;
  END IF;
  FOR linked IN
    SELECT issue.id AS issue_id
    FROM public.todo_issues issue
    JOIN public.todo_issue_prompt_runs link
      ON link.issue_id = issue.id AND link.prompt_run_id = issue.active_prompt_run_id
    WHERE link.prompt_run_id = p_prompt_run_id
  LOOP
    IF public.gavel_touch_todo_issue(linked.issue_id, p_activity_at) THEN
      changed_count := changed_count + 1;
    END IF;
  END LOOP;
  RETURN changed_count;
END
$$;

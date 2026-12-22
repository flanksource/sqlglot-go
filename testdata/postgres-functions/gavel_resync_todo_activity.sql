CREATE OR REPLACE FUNCTION public.gavel_resync_todo_activity()
RETURNS integer
LANGUAGE sql
SET search_path = pg_catalog, public
AS $$
WITH active AS (
  SELECT issue.id AS issue_id, run.id AS run_id, run.updated_at AS run_at,
         admission.provider_session_id
  FROM public.todo_issues issue
  JOIN public.todo_issue_prompt_runs link
    ON link.issue_id = issue.id AND link.prompt_run_id = issue.active_prompt_run_id
  JOIN public.captain_prompt_runs run ON run.id = link.prompt_run_id
  LEFT JOIN public.captain_sessions admission
    ON admission.id = run.root_session_id AND admission.source = 'gavel'
), agent_roots AS (
  SELECT active.issue_id, agent.id AS root_id
  FROM active
  JOIN public.captain_sessions agent
    ON active.provider_session_id IS NOT NULL
   AND agent.provider_session_id = active.provider_session_id
), tree_roots AS (
  SELECT issue.id AS issue_id, issue.id AS root_id FROM public.todo_issues issue
), roots AS (
  SELECT issue_id, root_id FROM agent_roots
  UNION ALL
  SELECT issue_id, root_id FROM tree_roots
), sessions AS (
  -- Two indexed lookups per root, joined by UNION ALL rather than one OR, for
  -- the same reason gavel_todo_issue_execution_state avoids the OR form.
  SELECT roots.issue_id, session.last_activity_at, session.state_observed_at,
         session.started_at, session.ended_at, session.updated_at
  FROM roots
  JOIN public.captain_sessions session ON session.id = roots.root_id
  UNION ALL
  SELECT roots.issue_id, session.last_activity_at, session.state_observed_at,
         session.started_at, session.ended_at, session.updated_at
  FROM roots
  JOIN public.captain_sessions session ON session.root_session_id = roots.root_id
), activity AS (
  SELECT active.issue_id, active.run_at AS activity_at FROM active
  UNION ALL
  SELECT active.issue_id,
         GREATEST(request.created_at, COALESCE(request.resolved_at, request.created_at))
  FROM active
  JOIN public.captain_turn_requests request ON request.prompt_run_id = active.run_id
  UNION ALL
  SELECT sessions.issue_id,
         GREATEST(
           COALESCE(sessions.last_activity_at, '-infinity'::timestamptz),
           COALESCE(sessions.state_observed_at, '-infinity'::timestamptz),
           COALESCE(sessions.started_at, '-infinity'::timestamptz),
           COALESCE(sessions.ended_at, '-infinity'::timestamptz),
           sessions.updated_at
         )
  FROM sessions
), latest AS (
  SELECT issue_id, max(activity_at) AS activity_at FROM activity GROUP BY issue_id
), advanced AS (
  UPDATE public.todo_issues issue
     SET updated_at = latest.activity_at
    FROM latest
   WHERE issue.id = latest.issue_id
     AND issue.updated_at < latest.activity_at
  RETURNING issue.id
)
SELECT count(*)::integer FROM advanced
$$;

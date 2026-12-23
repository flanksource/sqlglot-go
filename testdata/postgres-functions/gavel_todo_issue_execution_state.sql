CREATE OR REPLACE FUNCTION public.gavel_todo_issue_execution_state(p_issue_id uuid)
RETURNS text
LANGUAGE sql
STABLE
SET search_path = pg_catalog, public
AS $$
WITH active AS (
  SELECT
    issue.active_prompt_run_id,
    run.state::text AS prompt_state,
    run.phase::text AS prompt_phase,
    run.rendered_spec,
    run.root_session_id,
    root.provider_session_id,
    run.rendered_spec #> '{workflow,verify}' IS NOT NULL
      AND COALESCE(run.rendered_spec #>> '{prompt,user}', '') = '' AS verify_only
  FROM public.todo_issues issue
  LEFT JOIN public.todo_issue_prompt_runs link
    ON link.issue_id = issue.id
   AND link.prompt_run_id = issue.active_prompt_run_id
  LEFT JOIN public.captain_prompt_runs run ON run.id = link.prompt_run_id
  LEFT JOIN public.captain_sessions root ON root.id = run.root_session_id
  WHERE issue.id = p_issue_id
), agent_roots AS (
  SELECT session.id
  FROM active
  JOIN public.captain_sessions session
    ON active.provider_session_id IS NOT NULL
   AND session.provider_session_id = active.provider_session_id
   AND session.source IN ('claude', 'codex')
), session_tree AS (
  -- Two indexed lookups joined by UNION, not one OR: the OR form cannot use
  -- captain_sessions_pkey / captain_sessions_root_session_id_idx and seq-scanned
  -- every session once per issue with an active run.
  SELECT session.id, session.lifecycle_status::text AS lifecycle_status,
         session.activity_state::text AS activity_state,
         session.health_state::text AS health_state
  FROM public.captain_sessions session
  WHERE session.id IN (SELECT id FROM agent_roots)
  UNION
  SELECT session.id, session.lifecycle_status::text,
         session.activity_state::text,
         session.health_state::text
  FROM public.captain_sessions session
  WHERE session.root_session_id IN (SELECT id FROM agent_roots)
), signals AS (
  SELECT
    EXISTS (SELECT 1 FROM session_tree WHERE health_state = 'zombie' OR lifecycle_status = 'failed') AS failed,
    EXISTS (SELECT 1 FROM session_tree WHERE health_state = 'stalled') AS stalled,
    EXISTS (SELECT 1 FROM session_tree WHERE activity_state IN ('ask', 'approval')) AS waiting,
    EXISTS (SELECT 1 FROM session_tree WHERE lifecycle_status IN ('succeeded', 'cancelled')) AS terminal
), latest_iteration AS (
  SELECT COALESCE((
    SELECT iteration.state::text = 'failed' AND iteration.verification_result IS NOT NULL
    FROM active
    JOIN public.captain_prompt_run_iterations iteration
      ON iteration.prompt_run_id = active.active_prompt_run_id
    ORDER BY iteration.iteration DESC, iteration.created_at DESC, iteration.id DESC
    LIMIT 1
  ), false) AS verification_failed
), pending AS (
  SELECT EXISTS (
    SELECT 1
    FROM active
    JOIN public.captain_turn_requests request
      ON request.state::text = 'pending'
     AND (
       request.prompt_run_id = active.active_prompt_run_id
       OR request.session_id IN (SELECT id FROM session_tree)
     )
  ) AS waiting
), answered AS (
  -- A parked ask is answered once a Captain ask_answered event for the active
  -- run is newer than the latest ask outcome. Captain can resume a parked run's
  -- session without gavel; the read that notices records the answer, and the run
  -- stays `waiting` until that turn settles — but it is no longer asking.
  -- Gavel's own answers are not read here: a resume gavel drives moves the run
  -- itself, and one whose dispatcher died after admission is still asking.
  SELECT EXISTS (
    SELECT 1
    FROM active
    JOIN public.todo_issue_events answer
      ON answer.issue_id = p_issue_id
     AND answer.kind = 'ask_answered'
     AND answer.source = 'captain'
     AND answer.payload ->> 'promptRunId' = active.active_prompt_run_id::text
    WHERE active.prompt_state = 'waiting'
      AND answer.sequence > COALESCE((
      SELECT max(outcome.sequence)
      FROM public.todo_issue_events outcome
      WHERE outcome.issue_id = p_issue_id
        AND outcome.kind = 'lifecycle_outcome'
        AND outcome.payload ->> 'status' = 'ask'
    ), 0)
  ) AS after_ask
), unpersisted AS (
  -- A run Captain finished whose outcome gavel then failed to persist (a plan
  -- revision refused by its hooks, a status write that conflicted) is recorded
  -- by the lifecycle host as a failed lifecycle_outcome event carrying the
  -- error. Captain's row still reads the run's own end; the attempt failed.
  -- The run's latest outcome decides: a later outcome that did persist clears it.
  SELECT COALESCE((
    SELECT outcome.payload ->> 'status' = 'failed' AND outcome.payload ->> 'error' IS NOT NULL
    FROM active
    JOIN public.todo_issue_events outcome
      ON outcome.issue_id = p_issue_id
     AND outcome.kind = 'lifecycle_outcome'
     AND outcome.payload ->> 'promptRunId' = active.active_prompt_run_id::text
    ORDER BY outcome.sequence DESC
    LIMIT 1
  ), false) AS failed
)
SELECT CASE
  WHEN active.active_prompt_run_id IS NULL THEN 'idle'
  WHEN active.prompt_state = 'cancelled' THEN 'idle'
  WHEN active.prompt_state = 'failed' THEN
    CASE WHEN active.verify_only OR active.prompt_phase = 'verify' OR latest_iteration.verification_failed
         THEN 'verification_failed' ELSE 'failed' END
  WHEN unpersisted.failed THEN 'failed'
  WHEN signals.failed THEN 'failed'
  WHEN signals.stalled THEN 'stalled'
  WHEN active.prompt_state = 'waiting' AND answered.after_ask AND NOT pending.waiting THEN 'running'
  WHEN active.prompt_state = 'waiting' OR signals.waiting OR pending.waiting THEN 'waiting'
  WHEN signals.terminal THEN 'idle'
  WHEN active.prompt_state = 'succeeded' AND active.prompt_phase = 'finished' THEN 'idle'
  WHEN active.verify_only OR active.prompt_phase = 'verify' THEN 'verifying'
  WHEN active.rendered_spec #>> '{permissions,mode}' = 'plan' THEN 'planning'
  ELSE 'running'
END
FROM active
CROSS JOIN signals
CROSS JOIN latest_iteration
CROSS JOIN pending
CROSS JOIN answered
CROSS JOIN unpersisted
$$;

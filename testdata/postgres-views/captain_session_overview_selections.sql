CREATE OR REPLACE VIEW public.captain_session_overview_selections AS
SELECT
  s.id,
  COALESCE(source.path, s.path) AS history_file,
  source.source_kind,
  source.parser_version,
  process.id AS process_id,
  process.pid,
  process.status AS process_status,
  process.command,
  process.cwd AS process_cwd,
  process.surface,
  process.process_started_at,
  process.last_heartbeat_at,
  process.lease_owner,
  process.lease_expires_at,
  process.ended_at AS process_ended_at,
  process.id IS NOT NULL AND process.ended_at IS NULL AS process_active,
  process.source AS process_source,
  process.cpu_percent,
  process.memory_percent,
  process.memory_rss_bytes,
  process.sampled_at AS process_sampled_at,
  COALESCE(agent_stats.agent_count, 1) AS agent_count,
  latest_call.model,
  latest_call.provider AS model_provider,
  latest_call.mode AS model_mode,
  latest_call.effort,
  CASE WHEN latest_call.context_free_percent IS NOT NULL THEN latest_call.context_tokens END AS context_tokens,
  CASE WHEN latest_call.context_free_percent IS NOT NULL THEN latest_call.context_window_tokens END AS context_window_tokens,
  latest_call.context_free_percent,
  latest_run.execution_mode,
  -- The session list hides inactive empty sessions; a registered transcript
  -- with a path is content.
  EXISTS (
    SELECT 1 FROM public.captain_session_sources src
    WHERE src.session_id = s.id AND NULLIF(btrim(src.path), '') IS NOT NULL
  ) AS source_path_present
FROM public.captain_sessions s
LEFT JOIN LATERAL (
  SELECT p.*
  FROM public.captain_session_processes p
  WHERE p.session_id = s.id
    AND p.ended_at IS NULL
  ORDER BY COALESCE(p.last_heartbeat_at, p.process_started_at) DESC, p.id DESC
  LIMIT 1
) process ON true
LEFT JOIN LATERAL (
  SELECT src.path, src.source_kind, src.parser_version
  FROM public.captain_session_sources src
  WHERE src.session_id = s.id
  ORDER BY src.updated_at DESC, src.id DESC
  LIMIT 1
) source ON true
LEFT JOIN LATERAL (
  SELECT c.model, c.provider, c.mode, c.effort, c.context_tokens, c.context_window_tokens, c.context_free_percent
  FROM public.captain_turns t
  JOIN public.captain_model_calls c ON c.turn_id = t.id
  WHERE t.session_id = s.id
  -- c.id breaks the tie the old view left to scan order, so the incremental
  -- and rebuilt rows always pick the same call.
  ORDER BY COALESCE(c.ended_at, c.started_at, c.created_at) DESC, c.call_index DESC, c.id DESC
  LIMIT 1
) latest_call ON true
LEFT JOIN LATERAL (
  WITH RECURSIVE agents AS (
    SELECT child.id
    FROM public.captain_sessions child
    WHERE child.root_session_id = s.id
      AND (
        (child.parent_session_id = s.id AND child.parent_relation = 'agent')
        OR (child.parent_session_id IS NULL AND child.parent_relation IS NULL)
      )
    UNION ALL
    SELECT child.id
    FROM public.captain_sessions child
    JOIN agents parent ON child.parent_session_id = parent.id
    WHERE child.parent_relation = 'agent'
  )
  SELECT count(*)::bigint + 1 AS agent_count
  FROM agents
) agent_stats ON true
LEFT JOIN LATERAL (
  SELECT NULLIF(r.runtime ->> 'mode', '') AS execution_mode
  FROM public.captain_prompt_runs r
  WHERE r.session_id = s.id
  ORDER BY COALESCE(r.finished_at, r.started_at, r.created_at) DESC, r.id DESC
  LIMIT 1
) latest_run ON true;

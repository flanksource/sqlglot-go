CREATE OR REPLACE FUNCTION public.captain_notify_row_change()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
BEGIN
  CASE TG_TABLE_NAME
    WHEN 'captain_sessions' THEN
      IF TG_OP <> 'INSERT' THEN
        PERFORM public.captain_notify_row_identity(TG_TABLE_NAME, TG_OP,
          OLD.id, OLD.id, COALESCE(OLD.root_session_id, OLD.id), NULL);
      END IF;
      IF TG_OP <> 'DELETE' THEN
        PERFORM public.captain_notify_row_identity(TG_TABLE_NAME, TG_OP,
          NEW.id, NEW.id, COALESCE(NEW.root_session_id, NEW.id), NULL);
      END IF;
    WHEN 'captain_prompt_runs' THEN
      IF TG_OP <> 'INSERT' THEN
        PERFORM public.captain_notify_row_identity(TG_TABLE_NAME, TG_OP,
          OLD.id, OLD.session_id, OLD.root_session_id, OLD.id);
      END IF;
      IF TG_OP <> 'DELETE' THEN
        PERFORM public.captain_notify_row_identity(TG_TABLE_NAME, TG_OP,
          NEW.id, NEW.session_id, NEW.root_session_id, NEW.id);
      END IF;
    WHEN 'captain_turn_requests' THEN
      IF TG_OP <> 'INSERT' THEN
        PERFORM public.captain_notify_row_identity(TG_TABLE_NAME, TG_OP,
          OLD.id, OLD.session_id, NULL, OLD.prompt_run_id);
      END IF;
      IF TG_OP <> 'DELETE' THEN
        PERFORM public.captain_notify_row_identity(TG_TABLE_NAME, TG_OP,
          NEW.id, NEW.session_id, NULL, NEW.prompt_run_id);
      END IF;
    WHEN 'captain_prompt_run_iterations' THEN
      IF TG_OP <> 'INSERT' THEN
        PERFORM public.captain_notify_row_identity(TG_TABLE_NAME, TG_OP,
          OLD.id, NULL, NULL, OLD.prompt_run_id);
      END IF;
      IF TG_OP <> 'DELETE' THEN
        PERFORM public.captain_notify_row_identity(TG_TABLE_NAME, TG_OP,
          NEW.id, NULL, NULL, NEW.prompt_run_id);
      END IF;
  END CASE;
  RETURN NULL;
END;
$$;

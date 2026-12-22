CREATE OR REPLACE FUNCTION public.captain_dispatch_row_hooks()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
DECLARE
  old_identity uuid[];
  new_identity uuid[];
BEGIN
  IF NOT EXISTS (SELECT 1 FROM public.captain_row_hooks WHERE target_table = TG_TABLE_NAME) THEN
    RETURN NULL;
  END IF;
  CASE TG_TABLE_NAME
    WHEN 'captain_sessions' THEN
      IF TG_OP <> 'INSERT' THEN old_identity := ARRAY[OLD.id, OLD.id, COALESCE(OLD.root_session_id, OLD.id), NULL]; END IF;
      IF TG_OP <> 'DELETE' THEN new_identity := ARRAY[NEW.id, NEW.id, COALESCE(NEW.root_session_id, NEW.id), NULL]; END IF;
    WHEN 'captain_prompt_runs' THEN
      IF TG_OP <> 'INSERT' THEN old_identity := ARRAY[OLD.id, OLD.session_id, OLD.root_session_id, OLD.id]; END IF;
      IF TG_OP <> 'DELETE' THEN new_identity := ARRAY[NEW.id, NEW.session_id, NEW.root_session_id, NEW.id]; END IF;
    WHEN 'captain_turn_requests' THEN
      IF TG_OP <> 'INSERT' THEN old_identity := ARRAY[OLD.id, OLD.session_id, NULL, OLD.prompt_run_id]; END IF;
      IF TG_OP <> 'DELETE' THEN new_identity := ARRAY[NEW.id, NEW.session_id, NULL, NEW.prompt_run_id]; END IF;
    WHEN 'captain_prompt_run_iterations' THEN
      IF TG_OP <> 'INSERT' THEN old_identity := ARRAY[OLD.id, NULL, NULL, OLD.prompt_run_id]; END IF;
      IF TG_OP <> 'DELETE' THEN new_identity := ARRAY[NEW.id, NULL, NULL, NEW.prompt_run_id]; END IF;
  END CASE;
  IF old_identity IS NOT NULL THEN
    PERFORM public.captain_call_row_hooks(TG_TABLE_NAME, TG_OP, old_identity);
  END IF;
  IF new_identity IS NOT NULL AND new_identity IS DISTINCT FROM old_identity THEN
    PERFORM public.captain_call_row_hooks(TG_TABLE_NAME, TG_OP, new_identity);
  END IF;
  RETURN NULL;
END;
$$;

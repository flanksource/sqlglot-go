CREATE OR REPLACE FUNCTION public.captain_session_overview_rows_search_text()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
BEGIN
  NEW.search_text := concat_ws(' ', NEW.id::text, NEW.provider_session_id, NEW.source, NEW.provider,
    NEW.project, NEW.cwd, NEW.title, NEW.initial_prompt, NEW.slug, NEW.cli_version,
    NEW.git ->> 'branch', NEW.model, NEW.model_provider, NEW.model_mode, NEW.effort, NEW.pid::text,
    NEW.process_status, NEW.process_cwd, NEW.command);
  RETURN NEW;
END;
$$;

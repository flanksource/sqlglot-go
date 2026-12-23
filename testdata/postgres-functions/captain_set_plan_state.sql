CREATE OR REPLACE FUNCTION public.captain_set_plan_state()
RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    IF NEW.approval_state IN ('approved', 'rejected') THEN
      NEW.approval_created_at := COALESCE(NEW.approval_created_at, clock_timestamp());
    ELSIF NEW.approval_state = 'revision_requested' THEN
      NEW.feedback_at := COALESCE(NEW.feedback_at, clock_timestamp());
    END IF;
  ELSIF NEW.approval_state IS DISTINCT FROM OLD.approval_state THEN
    IF NEW.approval_state IN ('approved', 'rejected') THEN
      NEW.approval_created_at := COALESCE(NEW.approval_created_at, clock_timestamp());
    ELSIF NEW.approval_state = 'revision_requested' THEN
      NEW.feedback_at := COALESCE(NEW.feedback_at, clock_timestamp());
    END IF;
  END IF;
  RETURN NEW;
END;
$$;

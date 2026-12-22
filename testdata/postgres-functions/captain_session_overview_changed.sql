CREATE OR REPLACE FUNCTION public.captain_session_overview_changed(op text)
RETURNS text
LANGUAGE plpgsql
IMMUTABLE
SET search_path = pg_catalog
AS $$
BEGIN
  CASE op
    WHEN 'INSERT' THEN
      RETURN '(SELECT n.* FROM new_rows n)';
    WHEN 'DELETE' THEN
      RETURN '(SELECT o.* FROM old_rows o)';
    WHEN 'UPDATE' THEN
      RETURN '(SELECT n.* FROM new_rows n UNION ALL SELECT o.* FROM old_rows o)';
    ELSE
      RAISE EXCEPTION 'captain overview cannot queue a % statement', op;
  END CASE;
END;
$$;

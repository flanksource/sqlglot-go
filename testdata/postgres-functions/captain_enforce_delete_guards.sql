CREATE OR REPLACE FUNCTION public.captain_enforce_delete_guards()
RETURNS trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = pg_catalog, public
AS $$
DECLARE
  guard record;
  referenced boolean;
BEGIN
  FOR guard IN
    SELECT g.host_table, g.host_column, g.owner
      FROM public.captain_delete_guards g
     WHERE g.target_table = TG_TABLE_NAME
     ORDER BY g.host_table, g.host_column
  LOOP
    EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s WHERE %I = $1)', guard.host_table::regclass, guard.host_column)
      INTO referenced
      USING OLD.id;
    IF referenced THEN
      RAISE EXCEPTION USING
        ERRCODE = 'foreign_key_violation',
        CONSTRAINT = 'captain_delete_guard',
        SCHEMA = TG_TABLE_SCHEMA,
        TABLE = TG_TABLE_NAME,
        MESSAGE = format('delete from %s rejected: %s is still referenced by %s.%s (owner %s)',
          TG_TABLE_NAME, OLD.id, guard.host_table, guard.host_column, guard.owner),
        HINT = format('Remove the %s reference in %s before deleting the Captain row.', guard.owner, guard.host_table);
    END IF;
  END LOOP;
  RETURN OLD;
END;
$$;

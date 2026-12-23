CREATE OR REPLACE FUNCTION public.captain_register_delete_guard(
  p_target_table text,
  p_host_table text,
  p_host_column text,
  p_owner text
)
RETURNS void
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
  host_relation regclass;
  host_name text;
  column_type text;
BEGIN
  IF p_target_table IS NULL OR p_target_table NOT IN ('captain_prompt_runs', 'captain_plans') THEN
    RAISE EXCEPTION 'unsupported delete guard table "%"; supported: captain_prompt_runs, captain_plans', p_target_table
      USING ERRCODE = 'invalid_parameter_value';
  END IF;
  IF p_owner IS NULL OR btrim(p_owner) = '' THEN
    RAISE EXCEPTION 'delete guard owner is required' USING ERRCODE = 'invalid_parameter_value';
  END IF;

  host_relation := to_regclass(p_host_table);
  IF host_relation IS NULL THEN
    RAISE EXCEPTION 'delete guard host table "%" does not exist', p_host_table
      USING ERRCODE = 'undefined_table';
  END IF;
  SELECT format('%I.%I', n.nspname, c.relname)
    INTO host_name
    FROM pg_catalog.pg_class c
    JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
   WHERE c.oid = host_relation
     AND c.relkind IN ('r', 'p');
  IF host_name IS NULL THEN
    RAISE EXCEPTION 'delete guard host relation "%" is not a table', p_host_table
      USING ERRCODE = 'wrong_object_type';
  END IF;
  SELECT format_type(a.atttypid, a.atttypmod)
    INTO column_type
    FROM pg_catalog.pg_attribute a
   WHERE a.attrelid = host_relation
     AND a.attname = p_host_column
     AND a.attnum > 0
     AND NOT a.attisdropped;
  IF column_type IS NULL THEN
    RAISE EXCEPTION 'delete guard host table % has no column "%"', host_name, p_host_column
      USING ERRCODE = 'undefined_column';
  END IF;
  IF column_type <> 'uuid' THEN
    RAISE EXCEPTION 'delete guard host column %.% must be uuid, not %', host_name, p_host_column, column_type
      USING ERRCODE = 'datatype_mismatch';
  END IF;

  INSERT INTO public.captain_delete_guards (target_table, host_table, host_column, owner)
  VALUES (p_target_table, host_name, p_host_column, btrim(p_owner))
  ON CONFLICT (target_table, host_table, host_column) DO UPDATE SET owner = EXCLUDED.owner;
END;
$$;

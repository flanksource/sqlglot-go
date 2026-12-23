CREATE OR REPLACE FUNCTION public.captain_call_row_hooks(p_table text, p_op text, p_identity uuid[])
RETURNS void
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
  hook record;
BEGIN
  FOR hook IN
    SELECT h.hook_function, h.owner, format('%I.%I', n.nspname, p.proname) AS callee
      FROM public.captain_row_hooks h
      LEFT JOIN pg_catalog.pg_proc p ON p.oid = to_regprocedure(h.hook_function)
      LEFT JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
     WHERE h.target_table = p_table
     ORDER BY h.hook_function
  LOOP
    IF hook.callee IS NULL THEN
      RAISE EXCEPTION 'row hook % on % (owner %) no longer exists', hook.hook_function, p_table, hook.owner
        USING ERRCODE = 'undefined_function',
              HINT = format('Recreate the function or run captain_unregister_row_hook(%L, %L).', p_table, hook.hook_function);
    END IF;
    EXECUTE format('SELECT %s($1, $2, $3, $4, $5, $6)', hook.callee)
      USING p_table, p_op, p_identity[1], p_identity[2], p_identity[3], p_identity[4];
  END LOOP;
END;
$$;

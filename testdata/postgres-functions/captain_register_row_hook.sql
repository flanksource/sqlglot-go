CREATE OR REPLACE FUNCTION public.captain_register_row_hook(
  p_target_table text,
  p_hook regprocedure,
  p_owner text
)
RETURNS void
LANGUAGE plpgsql
SET search_path = pg_catalog, public
AS $$
DECLARE
  hook pg_catalog.pg_proc%ROWTYPE;
BEGIN
  IF p_target_table IS NULL OR NOT p_target_table = ANY (public.captain_row_hook_tables()) THEN
    RAISE EXCEPTION 'unsupported row hook table "%"; supported: %', p_target_table,
      array_to_string(public.captain_row_hook_tables(), ', ')
      USING ERRCODE = 'invalid_parameter_value';
  END IF;
  IF p_owner IS NULL OR btrim(p_owner) = '' THEN
    RAISE EXCEPTION 'row hook owner is required' USING ERRCODE = 'invalid_parameter_value';
  END IF;
  IF p_hook IS NULL THEN
    RAISE EXCEPTION 'row hook function is required' USING ERRCODE = 'invalid_parameter_value';
  END IF;

  SELECT * INTO hook FROM pg_catalog.pg_proc WHERE oid = p_hook;
  IF hook.prokind <> 'f' THEN
    RAISE EXCEPTION 'row hook % is not a function', p_hook USING ERRCODE = 'wrong_object_type';
  END IF;
  IF oidvectortypes(hook.proargtypes) <> 'text, text, uuid, uuid, uuid, uuid' THEN
    RAISE EXCEPTION 'row hook % must take (text, text, uuid, uuid, uuid, uuid)', p_hook
      USING ERRCODE = 'datatype_mismatch';
  END IF;
  IF hook.prorettype <> 'void'::regtype OR hook.proretset THEN
    RAISE EXCEPTION 'row hook % must return void, not %', p_hook, format_type(hook.prorettype, NULL)
      USING ERRCODE = 'datatype_mismatch';
  END IF;

  INSERT INTO public.captain_row_hooks (target_table, hook_function, owner)
  VALUES (p_target_table, public.captain_row_hook_name(p_hook), btrim(p_owner))
  ON CONFLICT (target_table, hook_function) DO UPDATE SET owner = EXCLUDED.owner;
END;
$$;

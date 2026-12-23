CREATE OR REPLACE FUNCTION public.captain_message_tool_call_count(parts jsonb)
RETURNS bigint
LANGUAGE sql
IMMUTABLE
PARALLEL SAFE
SET search_path = pg_catalog
AS $$
  SELECT count(*)
  FROM jsonb_array_elements(CASE WHEN jsonb_typeof(parts) = 'array' THEN parts ELSE '[]'::jsonb END) part
  WHERE (part ->> 'type' = 'dynamic-tool' OR part ->> 'type' LIKE 'tool-%')
    AND COALESCE(part ->> 'toolName', '') <> ''
$$;

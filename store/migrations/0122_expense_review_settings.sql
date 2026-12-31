-- A numeric review policy has its own lifecycle. It cannot retire a
-- requirement for written explanations, even if both have the same title.
ALTER TABLE expense_policies
 ADD COLUMN settings jsonb,
 ADD COLUMN scope_key text,
 ADD CONSTRAINT expense_policy_settings_valid CHECK (
   (settings IS NULL AND scope_key IS NULL) OR
   (settings IS NOT NULL AND scope_key IS NOT NULL AND NOT require_note
    AND (scope_key='')=(category='')
    AND jsonb_typeof(settings)='object'
    AND settings ?& ARRAY['price_rise_pct','quantity_rise_pct','history_months','match_days']
    AND settings = jsonb_build_object(
     'price_rise_pct',(settings->>'price_rise_pct')::integer,
     'quantity_rise_pct',(settings->>'quantity_rise_pct')::integer,
     'history_months',(settings->>'history_months')::integer,
     'match_days',(settings->>'match_days')::integer)
    AND COALESCE((settings->>'price_rise_pct')::integer BETWEEN 1 AND 1000
      AND (settings->>'quantity_rise_pct')::integer BETWEEN 1 AND 1000
      AND (settings->>'history_months')::integer BETWEEN 1 AND 12
      AND (settings->>'match_days')::integer BETWEEN 0 AND 90, false))
 );
DROP INDEX expense_policy_open;
CREATE UNIQUE INDEX expense_policy_open ON expense_policies(category,body)
 WHERE status IN ('draft','active') AND settings IS NULL;
CREATE UNIQUE INDEX expense_review_live ON expense_policies(scope_key)
 WHERE status='active' AND settings IS NOT NULL;
CREATE UNIQUE INDEX expense_review_pending ON expense_policies(scope_key,settings)
 WHERE status='draft' AND settings IS NOT NULL;

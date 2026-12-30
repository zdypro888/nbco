-- Append-only definitions. Publication is always a separate human action.
CREATE TABLE expense_policies (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 category text NOT NULL DEFAULT '',
 body text NOT NULL,
 require_note boolean NOT NULL DEFAULT false,
 status text NOT NULL DEFAULT 'draft' CHECK(status IN ('draft','active','rejected','retired')),
 proposed_by bigint NOT NULL REFERENCES users(id),
 created_at timestamptz NOT NULL DEFAULT now(),
 reviewed_by bigint REFERENCES users(id),
 reviewed_at timestamptz,
 retired_by bigint REFERENCES users(id),
 retired_at timestamptz
);
CREATE UNIQUE INDEX expense_policy_open ON expense_policies(category,body)
 WHERE status IN ('draft','active');

-- An attachment reason is not a replacement for the payment explanation.
ALTER TABLE expense_events ADD COLUMN note text NOT NULL DEFAULT '';

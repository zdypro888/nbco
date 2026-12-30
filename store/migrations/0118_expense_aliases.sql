-- Deliberately personal and reversible. Never use a colleague's vocabulary.
CREATE TABLE expense_aliases (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 owner_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 name text NOT NULL,
 canonical text NOT NULL,
 spec text NOT NULL,
 unit text NOT NULL,
 currency text NOT NULL,
 UNIQUE(owner_id,name,spec,unit,currency)
);

-- One charge per document, with priced lines in the validated JSON snapshot.
-- This is an expense register. No reimbursement or payment is initiated.
CREATE TABLE expenses (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    owner_id bigint NOT NULL REFERENCES users(id),
    spent_on date NOT NULL,
    details jsonb NOT NULL CHECK (jsonb_typeof(details->'items') = 'array'),
    source text NOT NULL CHECK (source IN ('text','receipt','manual')),
    file_id bigint REFERENCES files(id) ON DELETE RESTRICT,
    receipt_hash text,
    invoice_key text,
    request_key text,
    status text NOT NULL CHECK (status IN ('pending','posted','void')),
    checks jsonb NOT NULL DEFAULT '[]',
    explanation text NOT NULL DEFAULT '',
    reviewer_id bigint REFERENCES users(id),
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((file_id IS NULL) = (receipt_hash IS NULL)),
    CHECK (status <> 'pending' OR jsonb_array_length(checks) > 0)
);
CREATE INDEX expenses_owner_date ON expenses (owner_id, spent_on DESC, id DESC);
CREATE INDEX expenses_date ON expenses (spent_on DESC, id DESC);
CREATE UNIQUE INDEX expenses_receipt ON expenses (receipt_hash) WHERE status <> 'void';
CREATE UNIQUE INDEX expenses_invoice ON expenses (invoice_key) WHERE status <> 'void';
CREATE UNIQUE INDEX expenses_invocation ON expenses (owner_id, request_key);

CREATE TABLE expense_events (
    expense_id bigint NOT NULL REFERENCES expenses(id),
    revision integer NOT NULL,
    actor_id bigint NOT NULL REFERENCES users(id),
    action text NOT NULL CHECK (action IN ('record','confirm','correct','void')),
    snapshot jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (expense_id, revision)
);

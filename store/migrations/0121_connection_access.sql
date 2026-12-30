-- Local authorization only. Secrets and provider tokens remain outside the DB.
CREATE TABLE connection_access (
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    service TEXT NOT NULL,
    enabled BOOLEAN NOT NULL,
    definition TEXT NOT NULL,
    revision BIGINT NOT NULL DEFAULT 1 CHECK(revision > 0),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY(user_id,service),
    CHECK((enabled AND definition<>'') OR (NOT enabled AND definition=''))
);

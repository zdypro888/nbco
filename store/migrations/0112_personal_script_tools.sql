-- Preserve existing team definitions and the unique tool registry. Personal
-- scripts cannot be promoted in place or attached to shared learning records.
ALTER TABLE script_tools ADD COLUMN personal BOOLEAN NOT NULL DEFAULT FALSE,
    ADD CONSTRAINT personal_script_isolated CHECK (NOT personal OR (
        required_action = 'use_toolbox' AND runtime IN ('python', 'javascript', 'shell')
        AND candidate_id IS NULL AND starts_with(name, 'my_' || created_by || '_')
    ));
CREATE INDEX script_tools_personal_owner ON script_tools(created_by, id DESC) WHERE personal;

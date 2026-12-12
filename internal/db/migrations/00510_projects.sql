-- +goose Up
-- A project groups repositories (by name pattern) for a team: three roles
-- managed with it (viewer, developer, admin) give its members access, and
-- quota_bytes caps what its repositories store together.
CREATE TABLE projects (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name         text NOT NULL UNIQUE CHECK (name ~ '^[a-z0-9][a-z0-9-]{1,39}$'),
    description  text NOT NULL DEFAULT '',
    repositories text[] NOT NULL DEFAULT '{}',
    quota_bytes  bigint NOT NULL DEFAULT 0 CHECK (quota_bytes >= 0),
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);

-- The roles of a project are changed with it, not as roles.
ALTER TABLE roles ADD COLUMN project_id uuid REFERENCES projects (id) ON DELETE CASCADE;
CREATE INDEX roles_project_idx ON roles (project_id) WHERE project_id IS NOT NULL;

-- +goose Down
DROP INDEX roles_project_idx;
ALTER TABLE roles DROP COLUMN project_id;
DROP TABLE projects;

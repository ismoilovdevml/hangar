-- +goose Up
-- Replication targets: other Hangar servers (an edge site, a disaster
-- recovery copy) that receive the versions published to the hosted
-- repositories whose names match, as offline bundles pushed to their
-- import endpoint.
CREATE TABLE replication_targets (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name            text NOT NULL UNIQUE CHECK (name ~ '^[a-z0-9][a-z0-9-]{1,62}$'),
    url             text NOT NULL,
    kind            text NOT NULL DEFAULT 'edge' CHECK (kind IN ('edge', 'dr')),
    repositories    text[] NOT NULL,
    enabled         boolean NOT NULL DEFAULT true,
    -- A token of the target allowed to write its repositories, sealed.
    token           text NOT NULL,
    failures        integer NOT NULL DEFAULT 0,
    last_error      text,
    last_success_at timestamptz,
    retry_at        timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);

-- What each target holds: a version is sent once.
CREATE TABLE replication_log (
    target_id     uuid NOT NULL REFERENCES replication_targets (id) ON DELETE CASCADE,
    component_id  uuid NOT NULL REFERENCES components (id) ON DELETE CASCADE,
    replicated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (target_id, component_id)
);
CREATE INDEX replication_log_component_idx ON replication_log (component_id);
CREATE INDEX replication_log_time_idx ON replication_log (target_id, replicated_at);

-- +goose Down
DROP TABLE replication_log;
DROP TABLE replication_targets;

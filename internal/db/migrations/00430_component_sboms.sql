-- +goose Up
-- SBOMs generated for container images (by the image scanner), one per
-- tag, format and platform. digest is the platform manifest the document
-- describes: a tag moved to another image is generated again.
CREATE TABLE component_sboms (
    component_id uuid NOT NULL REFERENCES components (id) ON DELETE CASCADE,
    format       text NOT NULL,
    platform     text NOT NULL DEFAULT '',
    digest       text NOT NULL,
    document     bytea NOT NULL,
    generated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (component_id, format, platform)
);

-- +goose Down
DROP TABLE component_sboms;

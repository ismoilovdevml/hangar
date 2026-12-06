-- +goose Up
-- The audit log's actor filter matches ignoring case, exactly or by prefix
-- (lower(actor) = lower($1), lower(actor) LIKE 'j.do%'). text_pattern_ops
-- lets the prefix use the index under any collation. It replaces the plain
-- actor index, which no query uses any more.

CREATE INDEX audit_events_actor_lower_idx ON audit_events (lower(actor) text_pattern_ops, at DESC);
DROP INDEX audit_events_actor_idx;

-- +goose Down
CREATE INDEX audit_events_actor_idx ON audit_events (actor, at DESC);
DROP INDEX audit_events_actor_lower_idx;

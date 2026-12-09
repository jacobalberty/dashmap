-- +goose Up
-- Every clip query filters on car_id and a clip_ts range and orders by
-- (clip_ts, id): the calendar, the clip list and its pagination, map markers,
-- and clip detail's prev/next lookups. The UNIQUE index leads with car_id but
-- continues with kind and event_id, so it cannot serve a clip_ts range, and
-- clips_clip_ts_idx alone makes Postgres filter by car after the fact. This
-- index serves the filter and the ordering, and replaces clips_clip_ts_idx.
CREATE INDEX clips_car_ts_id_idx ON clips (car_id, clip_ts, id);
DROP INDEX clips_clip_ts_idx;

-- +goose Down
CREATE INDEX clips_clip_ts_idx ON clips (clip_ts);
DROP INDEX clips_car_ts_id_idx;

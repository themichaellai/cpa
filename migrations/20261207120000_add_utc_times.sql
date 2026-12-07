-- +goose Up
-- +goose StatementBegin
ALTER TABLE poops ADD COLUMN time_utc TEXT;
ALTER TABLE days ADD COLUMN wake_up_time_utc TEXT;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
ALTER TABLE poops DROP COLUMN time_utc;
ALTER TABLE days DROP COLUMN wake_up_time_utc;
-- +goose StatementEnd

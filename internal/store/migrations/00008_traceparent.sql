-- +goose Up
-- W3C trace context of the span that started the execution (ADR 0020). Node
-- attempt spans use it as parent, so one execution is one trace although its
-- nodes run on different workers and at different times.
ALTER TABLE executions ADD COLUMN traceparent text NULL;

-- +goose Down
ALTER TABLE executions DROP COLUMN traceparent;

-- The table the reference sync writes to (run it in the warehouse database).
CREATE TABLE IF NOT EXISTS github_issues (
    id              bigint PRIMARY KEY,
    number          int NOT NULL,
    title           text NOT NULL,
    state           text NOT NULL,
    is_pull_request boolean NOT NULL,
    labels          jsonb NOT NULL DEFAULT '[]',  -- label names
    html_url        text NOT NULL,
    updated_at      timestamptz NOT NULL
);

-- Only accepted planned answers have retrieval provenance. Legacy keyword
-- answers remain unchanged, and deleting an Ask pair removes its metadata.
CREATE TABLE answer_retrievals (
    answer_message_id TEXT PRIMARY KEY
        REFERENCES ask_requests(answer_message_id) ON DELETE CASCADE,
    plan_id TEXT NOT NULL
        CHECK (length(plan_id) = 32 AND plan_id NOT GLOB '*[^0-9a-f]*'),
    search_query TEXT NOT NULL
        CHECK (length(search_query) >= 3
            AND length(CAST(search_query AS BLOB)) BETWEEN 3 AND 1024),
    planner_provider TEXT NOT NULL
        CHECK (planner_provider IN ('ollama', 'openai-compatible')),
    planner_model TEXT NOT NULL
        CHECK (length(CAST(planner_model AS BLOB)) BETWEEN 1 AND 255),
    planner_config_version INTEGER NOT NULL CHECK (planner_config_version > 0),
    planner_prompt_sha256 TEXT NOT NULL
        CHECK (length(planner_prompt_sha256) = 64
            AND planner_prompt_sha256 NOT GLOB '*[^0-9a-f]*')
) WITHOUT ROWID, STRICT;

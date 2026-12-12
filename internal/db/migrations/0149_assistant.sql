-- +goose Up
-- The Assistant: a chat where the warehouse asks Tensor questions.
--
-- A conversation belongs to the person who started it, and nobody else reads
-- it: every query filters on user_id. brand_slug is the brand they were working
-- in when they started, which is the brand a question about "this week's calls"
-- means unless they name another.
CREATE TABLE IF NOT EXISTS assistant_conversations (
    id          uuid PRIMARY KEY,
    user_id     varchar(64)  NOT NULL,
    brand_slug  varchar(64)  NOT NULL,
    title       varchar(200) NOT NULL DEFAULT 'New chat',
    created_at  timestamptz  NOT NULL DEFAULT now(),
    updated_at  timestamptz  NOT NULL DEFAULT now(),
    deleted_at  timestamptz
);

CREATE INDEX IF NOT EXISTS assistant_conversations_user_idx
    ON assistant_conversations (user_id, updated_at DESC)
    WHERE deleted_at IS NULL;

-- One row per message in the order Claude saw them. content is the message
-- exactly as it went to (or came back from) the API - text, tool calls and
-- tool results - so a conversation replays byte for byte on its next turn.
-- The tool_* columns are a readable copy of one tool call, for the chat's
-- "looked up order 117899" steps and for finding out why an answer was wrong.
CREATE TABLE IF NOT EXISTS assistant_messages (
    id              uuid PRIMARY KEY,
    conversation_id uuid         NOT NULL REFERENCES assistant_conversations (id) ON DELETE CASCADE,
    seq             integer      NOT NULL,
    role            varchar(16)  NOT NULL CHECK (role IN ('user', 'assistant')),
    content         jsonb        NOT NULL,
    tool_calls      jsonb        NOT NULL DEFAULT '[]',
    tokens_in       integer,
    tokens_out      integer,
    created_at      timestamptz  NOT NULL DEFAULT now(),
    UNIQUE (conversation_id, seq)
);

-- +goose Down
DROP TABLE IF EXISTS assistant_messages;
DROP TABLE IF EXISTS assistant_conversations;

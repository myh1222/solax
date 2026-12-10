CREATE TABLE sessions_new (
  id         TEXT PRIMARY KEY,
  agent_id   TEXT NOT NULL REFERENCES agents(id),
  task_id    TEXT NOT NULL DEFAULT '',
  state      TEXT NOT NULL,
  ref        TEXT NOT NULL DEFAULT '',
  live       INTEGER NOT NULL DEFAULT 0,
  last_seq   INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL
);

INSERT INTO sessions_new(id, agent_id, task_id, state, ref, live, last_seq, updated_at)
SELECT id, agent_id, task_id, state, ref, live, last_seq, updated_at FROM sessions;

DROP TABLE sessions;
ALTER TABLE sessions_new RENAME TO sessions;
CREATE UNIQUE INDEX idx_sessions_agent_task ON sessions(agent_id, task_id) WHERE task_id != '';

CREATE TABLE chats (
  id         TEXT PRIMARY KEY,
  owner_id   TEXT NOT NULL REFERENCES owners(id),
  session_id TEXT NOT NULL DEFAULT '',
  title      TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE INDEX idx_chats_owner_updated ON chats(owner_id, updated_at DESC, id DESC);
CREATE INDEX idx_chats_session ON chats(session_id) WHERE session_id != '';

ALTER TABLE messages ADD COLUMN chat_id TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN chat_id TEXT NOT NULL DEFAULT '';
ALTER TABLE workflows ADD COLUMN chat_id TEXT NOT NULL DEFAULT '';

INSERT INTO chats(id, owner_id, session_id, title, created_at, updated_at)
SELECT
  'cht_default_' || o.id,
  o.id,
  COALESCE((
    SELECT s.id
    FROM sessions s
    JOIN agents a ON a.id = s.agent_id
    JOIN machines m ON m.id = a.machine_id
    WHERE m.owner_id = o.id AND a.role = 'super' AND s.task_id = ''
    ORDER BY s.updated_at DESC, s.id DESC
    LIMIT 1
  ), ''),
  '',
  COALESCE((SELECT MIN(created_at) FROM messages WHERE owner_id = o.id), o.created_at),
  COALESCE((SELECT MAX(created_at) FROM messages WHERE owner_id = o.id), o.created_at)
FROM owners o
WHERE EXISTS (SELECT 1 FROM messages WHERE owner_id = o.id)
   OR EXISTS (
     SELECT 1 FROM sessions s
     JOIN agents a ON a.id = s.agent_id
     JOIN machines m ON m.id = a.machine_id
     WHERE m.owner_id = o.id AND a.role = 'super' AND s.task_id = ''
   );

UPDATE messages
SET chat_id = 'cht_default_' || owner_id
WHERE chat_id = ''
  AND EXISTS (SELECT 1 FROM chats WHERE id = 'cht_default_' || messages.owner_id);

CREATE INDEX idx_messages_owner_chat_seq ON messages(owner_id, chat_id, seq);

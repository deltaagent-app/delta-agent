-- Claude Code and Codex offer their own models only until a person switches
-- another subscription's on ([agents] other_models). An install that already
-- holds an OpenCode Go key offered them in both apps, so it starts with both
-- switches on.
INSERT OR IGNORE INTO setting_override (key, value, updated_at)
SELECT 'agents.other_models', '["claude","codex"]', updated_at
FROM agent_login
WHERE agent_kind = 'opencode' AND account = 'opencode-go';

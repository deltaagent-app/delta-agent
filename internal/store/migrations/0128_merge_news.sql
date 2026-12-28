-- An Agent thread hears that the request of a task it started was merged on
-- the Git host (agent_follow_up, event merged:<address>). A merge from before
-- since is no news: without it every request merged in the past would start a
-- turn. One row, written here.
CREATE TABLE agent_merge_news (
    since INTEGER NOT NULL
);
INSERT INTO agent_merge_news(since) VALUES (CAST(strftime('%s', 'now') AS INTEGER) * 1000);

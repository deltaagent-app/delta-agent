-- Turns whose reply rests on text from Work that people or agents wrote, such
-- as the text of an issue, read by themselves or behind an earlier turn they
-- were sent. Unlike agent_untrusted_turn and agent_task_output_turn it makes
-- no ordinary change wait: the card of a sensitive change says it.
CREATE TABLE agent_work_text_turn (
    thread_id TEXT NOT NULL REFERENCES agent_thread(id) ON DELETE CASCADE,
    turn INTEGER NOT NULL,
    PRIMARY KEY (thread_id, turn)
);

-- Nothing recorded which turns before this read such a text, so each of them
-- counts as one that did.
INSERT INTO agent_work_text_turn(thread_id, turn)
SELECT thread_id, seq FROM agent_message WHERE role = 'user';

-- What a person has not seen of an Agent thread, the same on all of
-- their devices. unread_seq is the seq of the newest reply they have not seen,
-- 0 once they saw it. marked_unread is their own mark, kept apart so that a
-- window that already shows the thread cannot take it off: only opening the
-- thread or writing in it does.
--
-- Both default to 0: every thread from before the upgrade is read.
ALTER TABLE agent_thread ADD COLUMN unread_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agent_thread ADD COLUMN marked_unread INTEGER NOT NULL DEFAULT 0;

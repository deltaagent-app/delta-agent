-- Which catalogue entry a connection was set up from.
--
-- Additive: one column whose default keeps every existing connection as it
-- was, a custom connection with no template. The guided setup
-- (POST /api/connections/catalog/{template}) records the template's id, such
-- as github; the UI shows the service's name beside the connection and
-- counts it on that catalogue card. It is provenance only: nothing at launch
-- reads it, and editing the connection keeps it.

ALTER TABLE connection ADD COLUMN template TEXT NOT NULL DEFAULT '';

-- Image artifacts.
--
-- An artifact of type image is a raster picture rather than an HTML document:
-- a screenshot, a downloaded image or one Codex generated. Its bytes live in
-- data and mime is the type sniffed from them (image/png, image/jpeg,
-- image/gif or image/webp); html stays ''. Every other type keeps its HTML in
-- html and leaves both new columns NULL, so existing rows need no backfill.

ALTER TABLE artifact ADD COLUMN mime TEXT;
ALTER TABLE artifact ADD COLUMN data BLOB;

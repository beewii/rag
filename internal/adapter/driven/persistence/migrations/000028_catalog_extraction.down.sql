-- The outcomes are lost: every entry is extracted again once the column
-- comes back.
ALTER TABLE catalog_entries
    DROP COLUMN extraction_ocr,
    DROP COLUMN extraction_reason,
    DROP COLUMN extraction_state,
    DROP COLUMN content_revision;

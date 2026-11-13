-- The outcome of the last extraction of each catalog entry, and the revision
-- of its content it describes. Extracted text itself is never stored. See
-- docs/implementation/04-extraction.md#extraction-outcome.
ALTER TABLE catalog_entries
    ADD COLUMN content_revision bigint NOT NULL DEFAULT 1 CHECK (content_revision >= 1),
    ADD COLUMN extraction_state text NOT NULL DEFAULT 'pending'
        CHECK (extraction_state IN ('pending', 'extracted', 'unsupported', 'failed')),
    ADD COLUMN extraction_reason text
        CHECK (extraction_reason IN ('unsupported_format', 'too_large', 'too_many_pages', 'timeout', 'corrupted', 'ocr_unavailable',
            'unreachable', 'address_refused', 'credential_refused', 'permission_missing', 'location_missing',
            'credential_missing', 'credential_unavailable', 'failed')),
    ADD COLUMN extraction_ocr boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT catalog_entries_extraction_outcome_check
        CHECK ((extraction_state IN ('unsupported', 'failed')) = (extraction_reason IS NOT NULL)),
    ADD CONSTRAINT catalog_entries_extraction_ocr_outcome_check
        CHECK (NOT extraction_ocr OR extraction_state = 'extracted');

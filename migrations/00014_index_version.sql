-- +goose Up
-- Which layout of the search index a document was written with. Version 2 stores a BM25 sparse
-- vector next to the dense one (hybrid search, ADR 0017) in a new Qdrant collection; documents
-- still on version 1 are embedded again by `make rag-reindex`.
ALTER TABLE document_index ADD COLUMN index_version smallint NOT NULL DEFAULT 1;

-- +goose Down
ALTER TABLE document_index DROP COLUMN index_version;

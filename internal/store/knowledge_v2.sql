ALTER TABLE claim ADD COLUMN checkout_path TEXT NOT NULL DEFAULT '';
UPDATE claim SET checkout_path = (SELECT root_path FROM repo WHERE repo_key = claim.repo_key);

ALTER TABLE publication_journal ADD COLUMN checkout_path TEXT NOT NULL DEFAULT '';
-- V1 did not record the approving checkout. Leave it unbound until an operator
-- confirms the checkout or recovery verifies that all intended files are already there.
CREATE INDEX publication_journal_checkout ON publication_journal (checkout_path, claim_id, id);

CREATE TABLE claim_change (
    seq INTEGER PRIMARY KEY AUTOINCREMENT,
    claim_id TEXT NOT NULL UNIQUE REFERENCES claim (id) ON DELETE CASCADE
);
INSERT INTO claim_change (seq, claim_id) SELECT seq, id FROM claim ORDER BY seq;
CREATE TRIGGER claim_change_insert AFTER INSERT ON claim BEGIN
    INSERT INTO claim_change (claim_id) VALUES (new.id);
END;
CREATE TRIGGER claim_change_update AFTER UPDATE OF tier, status ON claim
WHEN old.tier != new.tier OR old.status != new.status BEGIN
    INSERT OR REPLACE INTO claim_change (claim_id) VALUES (new.id);
END;

-- The v1 index mixed worktrees. Rebuild this derived cache on the next search.
DROP TABLE markdown_section;
DROP TABLE markdown_file;
DROP TABLE markdown_fts;

CREATE TABLE markdown_file (
	repo_key VARCHAR NOT NULL,
	checkout_path VARCHAR NOT NULL,
	rel_path VARCHAR NOT NULL,
	file_size INTEGER NOT NULL,
	file_mtime_ns INTEGER NOT NULL,
	content_sha256 VARCHAR NOT NULL,
	updated INTEGER NOT NULL,
	PRIMARY KEY (repo_key, checkout_path, rel_path),
	FOREIGN KEY (repo_key) REFERENCES repo (repo_key)
);

CREATE TABLE markdown_section (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	repo_key VARCHAR NOT NULL,
	checkout_path VARCHAR NOT NULL,
	rel_path VARCHAR NOT NULL,
	heading VARCHAR NOT NULL,
	level INTEGER NOT NULL,
	start_line INTEGER NOT NULL,
	end_line INTEGER NOT NULL,
	summary VARCHAR NOT NULL,
	body VARCHAR NOT NULL,
	FOREIGN KEY (repo_key, checkout_path, rel_path) REFERENCES markdown_file (repo_key, checkout_path, rel_path) ON DELETE CASCADE
);
CREATE INDEX markdown_section_repo_path ON markdown_section (repo_key, checkout_path, rel_path);

CREATE VIRTUAL TABLE markdown_fts USING fts5(
	heading,
	body,
	rel_path UNINDEXED,
	repo_key UNINDEXED
);
CREATE TRIGGER markdown_fts_insert AFTER INSERT ON markdown_section BEGIN
	INSERT INTO markdown_fts (rowid, heading, body, rel_path, repo_key)
	VALUES (new.id, new.heading, new.body, new.rel_path, new.repo_key);
END;
CREATE TRIGGER markdown_fts_delete AFTER DELETE ON markdown_section BEGIN
	DELETE FROM markdown_fts WHERE rowid = old.id;
END;

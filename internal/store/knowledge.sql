CREATE TABLE repo (
	repo_key VARCHAR NOT NULL,
	root_path VARCHAR NOT NULL,
	name VARCHAR NOT NULL,
	group_name VARCHAR NOT NULL DEFAULT '',
	entry_doc VARCHAR NOT NULL,
	enrolled_paths_json VARCHAR NOT NULL,
	updated INTEGER NOT NULL,
	PRIMARY KEY (repo_key)
);
CREATE INDEX repo_group_name ON repo (group_name);
CREATE INDEX repo_name ON repo (name);

CREATE TABLE claim (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	id VARCHAR NOT NULL UNIQUE,
	repo_key VARCHAR NOT NULL,
	group_name VARCHAR NOT NULL DEFAULT '',
	scope VARCHAR NOT NULL,
	kind VARCHAR NOT NULL CHECK (kind IN ('fact', 'contract', 'decision')),
	tier VARCHAR NOT NULL CHECK (tier IN ('live_verified', 'pending_publish', 'published', 'rejected')),
	status VARCHAR NOT NULL CHECK (status IN ('active', 'stale', 'contested')),
	claim_text VARCHAR NOT NULL,
	author_label VARCHAR NOT NULL,
	room_id VARCHAR NOT NULL DEFAULT '',
	submission_key VARCHAR NOT NULL DEFAULT '',
	supersedes_id VARCHAR NOT NULL DEFAULT '',
	contradicts_id VARCHAR NOT NULL DEFAULT '',
	target_path VARCHAR NOT NULL DEFAULT '',
	created INTEGER NOT NULL,
	updated INTEGER NOT NULL,
	FOREIGN KEY (repo_key) REFERENCES repo (repo_key)
);
CREATE UNIQUE INDEX claim_submission_unique ON claim (repo_key, author_label, submission_key) WHERE submission_key != '';
CREATE INDEX claim_repo_seq ON claim (repo_key, seq);
CREATE INDEX claim_group_seq ON claim (group_name, seq);
CREATE INDEX claim_tier_status ON claim (tier, status);

CREATE TABLE claim_evidence (
	claim_id VARCHAR NOT NULL,
	ord INTEGER NOT NULL,
	repo_key VARCHAR NOT NULL,
	rel_path VARCHAR NOT NULL,
	start_line INTEGER NOT NULL,
	end_line INTEGER NOT NULL,
	commit_sha VARCHAR NOT NULL DEFAULT '',
	excerpt VARCHAR NOT NULL,
	excerpt_sha256 VARCHAR NOT NULL,
	file_size INTEGER NOT NULL,
	file_mtime_ns INTEGER NOT NULL,
	PRIMARY KEY (claim_id, ord),
	FOREIGN KEY (claim_id) REFERENCES claim (id) ON DELETE CASCADE
);
CREATE INDEX claim_evidence_repo_path ON claim_evidence (repo_key, rel_path);

CREATE TABLE knowledge_gap (
	seq INTEGER PRIMARY KEY AUTOINCREMENT,
	id VARCHAR NOT NULL UNIQUE,
	target_repo_key VARCHAR NOT NULL,
	group_name VARCHAR NOT NULL DEFAULT '',
	scope VARCHAR NOT NULL DEFAULT '',
	question VARCHAR NOT NULL,
	status VARCHAR NOT NULL CHECK (status IN ('open', 'resolved')),
	resolved_by_claim_id VARCHAR NOT NULL DEFAULT '',
	requester_room VARCHAR NOT NULL DEFAULT '',
	requester_label VARCHAR NOT NULL DEFAULT '',
	submission_key VARCHAR NOT NULL DEFAULT '',
	created INTEGER NOT NULL,
	resolved_at INTEGER NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX knowledge_gap_submission_unique ON knowledge_gap (target_repo_key, requester_label, submission_key) WHERE submission_key != '';
CREATE INDEX knowledge_gap_target_status ON knowledge_gap (target_repo_key, status, seq);
CREATE INDEX knowledge_gap_group_status ON knowledge_gap (group_name, status, seq);

CREATE TABLE publication_journal (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	claim_id VARCHAR NOT NULL,
	repo_key VARCHAR NOT NULL,
	target_path VARCHAR NOT NULL,
	base_sha256 VARCHAR NOT NULL,
	intended_sha256 VARCHAR NOT NULL,
	intended_content VARCHAR NOT NULL,
	state VARCHAR NOT NULL CHECK (state IN ('pending', 'applied', 'conflict')),
	created INTEGER NOT NULL,
	updated INTEGER NOT NULL,
	FOREIGN KEY (claim_id) REFERENCES claim (id)
);
CREATE INDEX publication_journal_repo_state ON publication_journal (repo_key, state, id);
CREATE INDEX publication_journal_claim ON publication_journal (claim_id);

CREATE VIRTUAL TABLE claim_fts USING fts5(
	claim_text,
	scope,
	kind,
	claim_id UNINDEXED,
	repo_key UNINDEXED,
	group_name UNINDEXED
);
CREATE TRIGGER claim_fts_insert AFTER INSERT ON claim BEGIN
	INSERT INTO claim_fts (rowid, claim_text, scope, kind, claim_id, repo_key, group_name)
	VALUES (new.seq, new.claim_text, new.scope, new.kind, new.id, new.repo_key, new.group_name);
END;
CREATE TRIGGER claim_fts_update AFTER UPDATE OF claim_text, scope, kind, group_name ON claim BEGIN
	DELETE FROM claim_fts WHERE rowid = old.seq;
	INSERT INTO claim_fts (rowid, claim_text, scope, kind, claim_id, repo_key, group_name)
	VALUES (new.seq, new.claim_text, new.scope, new.kind, new.id, new.repo_key, new.group_name);
END;
CREATE TRIGGER claim_fts_delete AFTER DELETE ON claim BEGIN
	DELETE FROM claim_fts WHERE rowid = old.seq;
END;

CREATE TABLE markdown_file (
	repo_key VARCHAR NOT NULL,
	rel_path VARCHAR NOT NULL,
	file_size INTEGER NOT NULL,
	file_mtime_ns INTEGER NOT NULL,
	content_sha256 VARCHAR NOT NULL,
	updated INTEGER NOT NULL,
	PRIMARY KEY (repo_key, rel_path),
	FOREIGN KEY (repo_key) REFERENCES repo (repo_key)
);

CREATE TABLE markdown_section (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	repo_key VARCHAR NOT NULL,
	rel_path VARCHAR NOT NULL,
	heading VARCHAR NOT NULL,
	level INTEGER NOT NULL,
	start_line INTEGER NOT NULL,
	end_line INTEGER NOT NULL,
	summary VARCHAR NOT NULL,
	body VARCHAR NOT NULL,
	FOREIGN KEY (repo_key, rel_path) REFERENCES markdown_file (repo_key, rel_path) ON DELETE CASCADE
);
CREATE INDEX markdown_section_repo_path ON markdown_section (repo_key, rel_path);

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

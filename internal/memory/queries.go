package memory

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
)

// claimColumnsSQL lists the claim columns that scanClaim reads. The group comes from the
// owning repo row, and empty claim references read as "".
const claimColumnsSQL = `SELECT c.seq, c.id, c.repo_key, r.name, r.group_name, c.scope, c.kind, c.tier, c.status,
	c.claim_text, c.author_label, c.room_id, c.submission_key, COALESCE(c.supersedes_id, ''),
	COALESCE(c.contradicts_id, ''), c.target_path, c.created, c.updated`

// claimSelectSQL selects claims with their owning repo, ready for a WHERE clause.
const claimSelectSQL = claimColumnsSQL + ` FROM claim c JOIN repo r ON r.repo_key = c.repo_key`

// claimQuery bundles parameters for queryClaimsTx.
type claimQuery struct {
	repoKeys        []string
	ftsExpr         string
	scope           string
	kind            string
	tier            string
	includeRejected bool
	afterSeq        int64
	ascOrder        bool
	limit           int
}

// queryClaimsTx executes a parameterized claim search (with optional FTS5 join).
func queryClaimsTx(ctx context.Context, tx *sql.Tx, q claimQuery) ([]Claim, error) {
	if len(q.repoKeys) == 0 {
		return []Claim{}, nil
	}
	sqlText, args := buildClaimQuerySQL(q)
	rows, err := tx.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	claims := []Claim{}
	for rows.Next() {
		claim, err := scanClaim(rows)
		if err != nil {
			return nil, err
		}
		claims = append(claims, claim)
	}
	return claims, rows.Err()
}

// buildClaimQuerySQL builds the SELECT statement and bound parameters for queryClaimsTx.
func buildClaimQuerySQL(q claimQuery) (string, []any) {
	var args []any
	var sb strings.Builder
	if q.ftsExpr != "" {
		sb.WriteString(claimColumnsSQL + ` FROM claim_fts JOIN claim c ON c.seq = claim_fts.rowid JOIN repo r ON r.repo_key = c.repo_key WHERE claim_fts MATCH ? AND `)
		args = append(args, q.ftsExpr)
	} else {
		sb.WriteString(claimSelectSQL + ` WHERE `)
	}
	placeholders, keyArgs := inPlaceholders(q.repoKeys)
	sb.WriteString(`c.repo_key IN (` + placeholders + `)`)
	args = append(args, keyArgs...)
	if !q.includeRejected {
		sb.WriteString(` AND c.tier != ?`)
		args = append(args, TierRejected)
	}
	if q.tier != "" {
		sb.WriteString(` AND c.tier = ?`)
		args = append(args, q.tier)
	}
	if q.kind != "" {
		sb.WriteString(` AND c.kind = ?`)
		args = append(args, q.kind)
	}
	if q.scope != "" {
		sb.WriteString(` AND c.scope LIKE ? ESCAPE '\'`)
		args = append(args, "%"+escapeLike(q.scope)+"%")
	}
	if q.afterSeq > 0 {
		sb.WriteString(` AND c.seq > ?`)
		args = append(args, q.afterSeq)
	}
	switch {
	case q.ftsExpr != "":
		sb.WriteString(` ORDER BY claim_fts.rank, c.seq DESC`)
	case q.ascOrder:
		sb.WriteString(` ORDER BY c.seq ASC`)
	default:
		sb.WriteString(` ORDER BY c.seq DESC`)
	}
	sb.WriteString(` LIMIT ?`)
	args = append(args, q.limit)
	return sb.String(), args
}

// attachEvidenceTx loads the ordered evidence of every claim in claims with one query.
func attachEvidenceTx(ctx context.Context, tx *sql.Tx, claims []Claim) error {
	if len(claims) == 0 {
		return nil
	}
	indexByID := make(map[string]int, len(claims))
	claimIDs := make([]string, len(claims))
	for i := range claims {
		indexByID[claims[i].ID] = i
		claimIDs[i] = claims[i].ID
		claims[i].Evidence = []Evidence{}
	}
	placeholders, args := inPlaceholders(claimIDs)
	rows, err := tx.QueryContext(ctx,
		`SELECT e.claim_id, e.ord, c.repo_key, e.rel_path, e.start_line, e.end_line, e.commit_sha,
		        e.excerpt, e.excerpt_sha256, e.file_size, e.file_mtime_ns
		 FROM claim_evidence e
		 JOIN claim c ON c.id = e.claim_id
		 WHERE e.claim_id IN (`+placeholders+`)
		 ORDER BY e.claim_id, e.ord ASC`,
		args...,
	)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ev Evidence
		if err := rows.Scan(
			&ev.ClaimID, &ev.Ord, &ev.RepoKey, &ev.RelPath, &ev.StartLine, &ev.EndLine,
			&ev.CommitSHA, &ev.Excerpt, &ev.ExcerptSHA256, &ev.FileSize, &ev.FileMtimeNs,
		); err != nil {
			return err
		}
		owner := indexByID[ev.ClaimID]
		claims[owner].Evidence = append(claims[owner].Evidence, ev)
	}
	return rows.Err()
}

// loadClaimByIDTx fetches one claim and its evidence by claim ID.
func loadClaimByIDTx(ctx context.Context, tx *sql.Tx, claimID string) (Claim, bool, error) {
	row := tx.QueryRowContext(ctx, claimSelectSQL+` WHERE c.id = ?`, claimID)
	claim, err := scanClaim(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Claim{}, false, nil
	}
	if err != nil {
		return Claim{}, false, err
	}
	claims := []Claim{claim}
	if err := attachEvidenceTx(ctx, tx, claims); err != nil {
		return Claim{}, false, err
	}
	return claims[0], true, nil
}

// maxClaimSeqTx returns the highest claim sequence number across repoKeys.
func maxClaimSeqTx(ctx context.Context, tx *sql.Tx, repoKeys []string) (int64, error) {
	if len(repoKeys) == 0 {
		return 0, nil
	}
	placeholders, args := inPlaceholders(repoKeys)
	var latest sql.NullInt64
	err := tx.QueryRowContext(ctx,
		`SELECT MAX(seq) FROM claim WHERE repo_key IN (`+placeholders+`)`,
		args...,
	).Scan(&latest)
	if err != nil || !latest.Valid {
		return 0, err
	}
	return latest.Int64, nil
}

// scanClaim decodes one row selected with claimColumnsSQL.
func scanClaim(scanner repoScanner) (Claim, error) {
	var c Claim
	err := scanner.Scan(
		&c.Seq, &c.ID, &c.RepoKey, &c.RepoName, &c.GroupName, &c.Scope, &c.Kind,
		&c.Tier, &c.Status, &c.ClaimText, &c.AuthorLabel, &c.RoomID, &c.SubmissionKey,
		&c.SupersedesID, &c.ContradictsID, &c.TargetPath, &c.Created, &c.Updated,
	)
	return c, err
}

// generateID creates a cryptographically random prefixed identifier such as "c_<16hex>".
func generateID(prefix string) (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(raw[:]), nil
}

// clampLimit bounds limit to [1, maxVal] using defaultVal when limit <= 0.
func clampLimit(limit, defaultVal, maxVal int) int {
	if limit <= 0 {
		return defaultVal
	}
	if limit > maxVal {
		return maxVal
	}
	return limit
}

// extractRepoKeys collects RepoKey values from repos.
func extractRepoKeys(repos []Repo) []string {
	keys := make([]string, 0, len(repos))
	for _, repo := range repos {
		keys = append(keys, repo.RepoKey)
	}
	return keys
}

// indexReposByKey maps RepoKey to Repo.
func indexReposByKey(repos []Repo) map[string]Repo {
	byKey := make(map[string]Repo, len(repos))
	for _, repo := range repos {
		byKey[repo.RepoKey] = repo
	}
	return byKey
}

// filterOutStale returns the claims whose status is not stale, in their original order.
func filterOutStale(claims []Claim) []Claim {
	kept := make([]Claim, 0, len(claims))
	for _, claim := range claims {
		if claim.Status != StatusStale {
			kept = append(kept, claim)
		}
	}
	return kept
}

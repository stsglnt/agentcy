package memory

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/witseko/agentcy/internal/store"
)

// indexLinksHeading is the managed link-list heading used when linking new topic notes
// into a nearest README.md or index.md.
const indexLinksHeading = "## Knowledge notes"

// plannedWrite describes one journaled Markdown file mutation.
type plannedWrite struct {
	journalID       int64
	claimID         string
	repoKey         string
	targetRel       string
	targetAbs       string
	baseSHA256      string
	intendedSHA256  string
	intendedContent []byte
	mode            os.FileMode
}

// journalRow mirrors one pending row in publication_journal.
type journalRow struct {
	id              int64
	claimID         string
	repoKey         string
	targetPath      string
	baseSHA256      string
	intendedSHA256  string
	intendedContent string
}

// ApproveClaim promotes a verified claim to Tier 2 by journaling the base and intended
// hashes in SQLite, inserting the claim under "## Verified claims" while preserving all
// human-written content byte-for-byte, atomically renaming temp files into place, and
// linking newly created topic files in the nearest enrolled README.md or index.md.
func ApproveClaim(ctx context.Context, kbStore *store.Store, req ApproveClaimRequest) (ApproveClaimResult, error) {
	claimID := strings.TrimSpace(req.ClaimID)
	if claimID == "" {
		return ApproveClaimResult{}, validationErrorf(ErrInvalidInput, "Claim ID must not be empty")
	}
	claim, repo, err := loadClaimAndRepoForPublish(ctx, kbStore, req)
	if err != nil {
		return ApproveClaimResult{}, err
	}
	targetRel, err := resolvePublishTarget(repo, claim, req.TargetPath)
	if err != nil {
		return ApproveClaimResult{}, err
	}
	writes, indexRel, err := planPublicationWrites(repo, claim, targetRel)
	if err != nil {
		return ApproveClaimResult{}, err
	}
	if err := recordJournalRows(ctx, kbStore, writes, req.Now); err != nil {
		return ApproveClaimResult{}, err
	}
	if err := executeJournalWrites(ctx, kbStore, writes, req.Now); err != nil {
		return ApproveClaimResult{}, err
	}
	if err := finalizeClaimPublished(ctx, kbStore, claim.ID, writes[0].targetRel, req.Now); err != nil {
		return ApproveClaimResult{}, err
	}
	_ = RefreshMarkdownIndex(ctx, kbStore, repo, req.Now)
	claim.Tier = TierPublished
	claim.TargetPath = writes[0].targetRel
	claim.Updated = req.Now
	return ApproveClaimResult{
		Claim:      claim,
		TargetPath: writes[0].targetRel,
		IndexPath:  indexRel,
		Published:  true,
	}, nil
}

// RejectClaim transitions a non-published claim to TierRejected without touching any file.
func RejectClaim(ctx context.Context, kbStore *store.Store, claimID string, now int64) (Claim, error) {
	claimID = strings.TrimSpace(claimID)
	if claimID == "" {
		return Claim{}, validationErrorf(ErrInvalidInput, "Claim ID must not be empty")
	}
	var updated Claim
	err := kbStore.Write(ctx, func(tx *sql.Tx) error {
		claim, found, err := loadClaimByIDTx(ctx, tx, claimID)
		if err != nil {
			return err
		}
		if !found {
			return validationErrorf(ErrNotFound, "Claim %q not found", claimID)
		}
		if claim.Tier == TierPublished {
			return validationErrorf(ErrAlreadyPublished, "Claim %q is already published", claimID)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE claim SET tier = ?, updated = ? WHERE id = ?`,
			TierRejected, now, claimID,
		); err != nil {
			return err
		}
		claim.Tier = TierRejected
		claim.Updated = now
		updated = claim
		return nil
	})
	return updated, err
}

// RecoverPublications replays any pending publication_journal rows for repoKey after a
// crash or restart. Files whose current hash matches base_sha256 are atomically updated;
// files already matching intended_sha256 are marked applied; files that diverged are
// left untouched and returned as conflicts.
func RecoverPublications(ctx context.Context, kbStore *store.Store, repoKey, rootPath string, now int64) (RecoveryReport, error) {
	report := RecoveryReport{Applied: []string{}, Conflicts: []RecoveryConflict{}}
	repo, err := resolveRepoForRecovery(ctx, kbStore, repoKey, rootPath, now)
	if err != nil || repo.RepoKey == "" {
		return report, err
	}
	pending, err := loadPendingJournalRows(ctx, kbStore, repo.RepoKey)
	if err != nil || len(pending) == 0 {
		return report, err
	}
	touchedClaims := map[string]bool{}
	for _, row := range pending {
		touchedClaims[row.claimID] = true
		conflict, err := recoverOneJournalRow(ctx, kbStore, repo, row, now)
		if err != nil {
			return report, err
		}
		if conflict != nil {
			report.Conflicts = append(report.Conflicts, *conflict)
		}
	}
	applied, err := finalizeRecoveredClaims(ctx, kbStore, touchedClaims, now)
	if err != nil {
		return report, err
	}
	report.Applied = applied
	if len(report.Applied) > 0 {
		_ = RefreshMarkdownIndex(ctx, kbStore, repo, now)
	}
	return report, nil
}

// loadClaimAndRepoForPublish loads the claim and ensures its repository is enrolled.
func loadClaimAndRepoForPublish(ctx context.Context, kbStore *store.Store, req ApproveClaimRequest) (Claim, Repo, error) {
	claim, repo, foundClaim, foundRepo, err := readClaimAndRepo(ctx, kbStore, strings.TrimSpace(req.ClaimID))
	if err != nil {
		return Claim{}, Repo{}, err
	}
	if !foundClaim {
		return Claim{}, Repo{}, validationErrorf(ErrNotFound, "Claim %q not found", req.ClaimID)
	}
	if claim.Tier == TierPublished {
		return Claim{}, Repo{}, validationErrorf(ErrAlreadyPublished, "Claim %q is already published", claim.ID)
	}
	rootPath, err := selectPublishRoot(claim, repo, foundRepo, req)
	if err != nil {
		return Claim{}, Repo{}, err
	}
	enrolled, err := EnrollRepo(ctx, kbStore, claim.RepoKey, rootPath, req.Now)
	if err != nil {
		return Claim{}, Repo{}, err
	}
	return claim, enrolled, nil
}

// readClaimAndRepo fetches a claim and its owning repo inside one read snapshot.
func readClaimAndRepo(ctx context.Context, kbStore *store.Store, claimID string) (Claim, Repo, bool, bool, error) {
	var claim Claim
	var repo Repo
	var foundClaim, foundRepo bool
	err := kbStore.Read(ctx, func(tx *sql.Tx) error {
		var err error
		claim, foundClaim, err = loadClaimByIDTx(ctx, tx, claimID)
		if err != nil || !foundClaim {
			return err
		}
		repo, foundRepo, err = loadRepoTx(ctx, tx, claim.RepoKey)
		return err
	})
	return claim, repo, foundClaim, foundRepo, err
}

// selectPublishRoot determines the checkout directory to write claim's Markdown note into.
func selectPublishRoot(claim Claim, repo Repo, foundRepo bool, req ApproveClaimRequest) (string, error) {
	rootPath := repo.RootPath
	if req.RootPath != "" && (!foundRepo || req.RepoKey == claim.RepoKey) {
		rootPath = req.RootPath
	}
	if rootPath == "" {
		return "", validationErrorf(ErrNotFound, "Repository for claim %q is not enrolled", claim.ID)
	}
	return rootPath, nil
}

// resolvePublishTarget selects and validates the target enrolled Markdown path.
func resolvePublishTarget(repo Repo, claim Claim, explicitTarget string) (string, error) {
	candidate := strings.TrimSpace(explicitTarget)
	if candidate == "" {
		candidate = strings.TrimSpace(claim.TargetPath)
	}
	if candidate == "" {
		candidate = defaultTargetPath(repo, claim.Scope)
	}
	_, cleanRel, err := IsEnrolledPath(repo.RootPath, repo.EnrolledPaths, candidate)
	if err != nil {
		return "", err
	}
	if !isMarkdownPath(cleanRel) {
		return "", validationErrorf(ErrInvalidInput, "Publication target %q must be a Markdown (.md) file", candidate)
	}
	return cleanRel, nil
}

// defaultTargetPath chooses a sensible enrolled Markdown file from repo's enrolled paths.
func defaultTargetPath(repo Repo, scope string) string {
	slug := slugifyScope(scope)
	for _, enrolled := range repo.EnrolledPaths {
		if !isMarkdownPath(enrolled) {
			return filepath.ToSlash(filepath.Join(enrolled, slug+".md"))
		}
	}
	if isMarkdownPath(repo.EntryDoc) {
		return repo.EntryDoc
	}
	return DefaultEntryDoc
}

// slugifyScope turns a claim scope into a safe lowercase filename stem.
func slugifyScope(scope string) string {
	var sb strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(scope) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			sb.WriteRune(r)
			prevDash = false
			continue
		}
		if !prevDash && sb.Len() > 0 {
			sb.WriteByte('-')
			prevDash = true
		}
	}
	slug := strings.Trim(sb.String(), "-")
	if slug == "" {
		return "notes"
	}
	if len(slug) > 48 {
		return slug[:48]
	}
	return slug
}

// planPublicationWrites prepares the topic file write and optional nearest-index link write.
func planPublicationWrites(repo Repo, claim Claim, targetRel string) ([]plannedWrite, string, error) {
	targetAbs, cleanRel, err := IsEnrolledPath(repo.RootPath, repo.EnrolledPaths, targetRel)
	if err != nil {
		return nil, "", err
	}
	existing, baseHash, mode, isNew, err := readTargetForPublish(targetAbs)
	if err != nil {
		return nil, "", err
	}
	title := noteTitle(cleanRel, claim.Scope)
	entry := formatClaimMarkdownEntry(claim)
	intended := insertClaimMarkdown(existing, isNew, title, entry, claim.ID)
	writes := []plannedWrite{{
		claimID:         claim.ID,
		repoKey:         repo.RepoKey,
		targetRel:       cleanRel,
		targetAbs:       targetAbs,
		baseSHA256:      baseHash,
		intendedSHA256:  sha256Hex(intended),
		intendedContent: intended,
		mode:            mode,
	}}
	if !isNew {
		return writes, "", nil
	}
	indexWrite, ok, err := planIndexLinkWrite(repo, claim.ID, targetAbs, title)
	if err != nil || !ok {
		return writes, "", err
	}
	writes = append(writes, indexWrite)
	return writes, indexWrite.targetRel, nil
}

// readTargetForPublish reads an existing Markdown file or reports it as new.
func readTargetForPublish(targetAbs string) ([]byte, string, os.FileMode, bool, error) {
	info, err := os.Stat(targetAbs)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", 0o644, true, nil
	}
	if err != nil {
		return nil, "", 0, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, "", 0, false, validationErrorf(ErrInvalidInput, "Publication target is not a regular file")
	}
	data, err := readBoundedFile(targetAbs, maxMarkdownBytes)
	if err != nil {
		return nil, "", 0, false, err
	}
	return data, sha256Hex(data), info.Mode().Perm(), false, nil
}

// planIndexLinkWrite builds a journaled update linking a new topic file into the nearest
// enrolled README.md or index.md.
func planIndexLinkWrite(repo Repo, claimID, targetAbs, title string) (plannedWrite, bool, error) {
	indexAbs, indexRel, found := findNearestEnrolledIndex(repo, targetAbs)
	if !found {
		return plannedWrite{}, false, nil
	}
	existing, baseHash, mode, isNew, err := readTargetForPublish(indexAbs)
	if err != nil || isNew {
		return plannedWrite{}, false, err
	}
	relLink, err := filepath.Rel(filepath.Dir(indexAbs), targetAbs)
	if err != nil {
		return plannedWrite{}, false, nil
	}
	linkSlash := filepath.ToSlash(relLink)
	if bytes.Contains(existing, []byte("]("+linkSlash+")")) {
		return plannedWrite{}, false, nil
	}
	bullet := fmt.Sprintf("- [%s](%s)", title, linkSlash)
	intended := insertUnderHeading(existing, indexLinksHeading, bullet)
	return plannedWrite{
		claimID:         claimID,
		repoKey:         repo.RepoKey,
		targetRel:       indexRel,
		targetAbs:       indexAbs,
		baseSHA256:      baseHash,
		intendedSHA256:  sha256Hex(intended),
		intendedContent: intended,
		mode:            mode,
	}, true, nil
}

// findNearestEnrolledIndex searches from targetAbs's directory up to repo.RootPath for an
// existing enrolled README.md, index.md, or repo.EntryDoc distinct from targetAbs.
func findNearestEnrolledIndex(repo Repo, targetAbs string) (string, string, bool) {
	dir := filepath.Dir(targetAbs)
	for isWithinRoot(repo.RootPath, dir) {
		for _, name := range []string{"README.md", "index.md"} {
			if abs, rel, ok := checkIndexCandidate(repo, filepath.Join(dir, name), targetAbs); ok {
				return abs, rel, true
			}
		}
		if dir == repo.RootPath {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	if repo.EntryDoc != "" {
		if abs, rel, ok := checkIndexCandidate(repo, filepath.Join(repo.RootPath, repo.EntryDoc), targetAbs); ok {
			return abs, rel, true
		}
	}
	return "", "", false
}

// checkIndexCandidate verifies candidate exists, is distinct from targetAbs, and is enrolled.
func checkIndexCandidate(repo Repo, candidateAbs, targetAbs string) (string, string, bool) {
	rel, err := filepath.Rel(repo.RootPath, candidateAbs)
	if err != nil {
		return "", "", false
	}
	resolvedAbs, cleanRel, err := IsEnrolledPath(repo.RootPath, repo.EnrolledPaths, filepath.ToSlash(rel))
	if err != nil || resolvedAbs == targetAbs {
		return "", "", false
	}
	info, err := os.Stat(resolvedAbs)
	if err != nil || !info.Mode().IsRegular() {
		return "", "", false
	}
	return resolvedAbs, cleanRel, true
}

// formatClaimMarkdownEntry formats one claim bullet and its indented evidence bullets.
func formatClaimMarkdownEntry(claim Claim) string {
	cleanText := sanitizeMarkdownInline(claim.ClaimText)
	var sb strings.Builder
	fmt.Fprintf(&sb, "- %s <!-- agentcy-claim: %s -->", cleanText, claim.ID)
	for _, ev := range claim.Evidence {
		sb.WriteString("\n  - Evidence: `")
		sb.WriteString(ev.RelPath)
		fmt.Fprintf(&sb, ":%d-%d`", ev.StartLine, ev.EndLine)
		meta := formatEvidenceMeta(ev.CommitSHA, claim.RoomID)
		if meta != "" {
			sb.WriteString(" (")
			sb.WriteString(meta)
			sb.WriteByte(')')
		}
	}
	return sb.String()
}

// formatEvidenceMeta formats optional commit and room metadata for an evidence bullet.
func formatEvidenceMeta(commitSHA, roomID string) string {
	var parts []string
	if commitSHA != "" {
		short := commitSHA
		if len(short) > 12 {
			short = short[:12]
		}
		parts = append(parts, "commit `"+short+"`")
	}
	if roomID != "" {
		parts = append(parts, "room `"+sanitizeMarkdownInline(roomID)+"`")
	}
	return strings.Join(parts, ", ")
}

// sanitizeMarkdownInline collapses newlines and control characters to single spaces so
// claim text stays inside its Markdown list item without injecting headings.
func sanitizeMarkdownInline(text string) string {
	var sb strings.Builder
	prevSpace := false
	for _, r := range strings.TrimSpace(text) {
		if r == '\r' || r == '\n' || r == '\t' || r < 0x20 || r == 0x7f {
			if !prevSpace {
				sb.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		sb.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(sb.String())
}

// noteTitle produces a clean H1 title for a newly created topic note.
func noteTitle(relPath, scope string) string {
	if clean := sanitizeMarkdownInline(scope); clean != "" {
		return clean
	}
	stem := strings.TrimSuffix(filepath.Base(relPath), filepath.Ext(relPath))
	return strings.ReplaceAll(stem, "-", " ")
}

// insertClaimMarkdown splices entry under "## Verified claims" while preserving every
// human-written byte of existing untouched.
func insertClaimMarkdown(existing []byte, isNew bool, title, entry, claimID string) []byte {
	marker := "<!-- agentcy-claim: " + claimID + " -->"
	if bytes.Contains(existing, []byte(marker)) {
		return existing
	}
	if isNew {
		return []byte("# " + title + "\n\n" + ManagedSectionHeading + "\n\n" + entry + "\n")
	}
	return insertUnderHeading(existing, ManagedSectionHeading, entry)
}

// rawLine records exact byte boundaries of one line inside a byte slice.
type rawLine struct {
	start int
	end   int
	text  string
}

// scanRawLines splits data into lines preserving exact byte offsets without altering EOLs.
func scanRawLines(data []byte) []rawLine {
	var lines []rawLine
	pos := 0
	for pos < len(data) {
		idx := bytes.IndexByte(data[pos:], '\n')
		end := len(data)
		textEnd := end
		if idx >= 0 {
			end = pos + idx + 1
			textEnd = pos + idx
		}
		if textEnd > pos && data[textEnd-1] == '\r' {
			textEnd--
		}
		lines = append(lines, rawLine{start: pos, end: end, text: string(data[pos:textEnd])})
		pos = end
	}
	return lines
}

// insertUnderHeading inserts entry into the section headed by heading without altering
// any byte outside the insertion point.
func insertUnderHeading(existing []byte, heading, entry string) []byte {
	lines := scanRawLines(existing)
	headingIdx := findSectionHeading(lines, heading)
	if headingIdx < 0 {
		return appendNewSection(existing, heading, entry)
	}
	insertPos, hasBody := findSectionInsertOffset(lines, headingIdx)
	return spliceBytes(existing, insertPos, hasBody, entry)
}

// findSectionHeading returns the line index matching heading outside fenced code blocks.
func findSectionHeading(lines []rawLine, heading string) int {
	inFence := false
	for i, line := range lines {
		if isFenceToggle(line.text) {
			inFence = !inFence
			continue
		}
		if !inFence && strings.TrimSpace(line.text) == heading {
			return i
		}
	}
	return -1
}

// findSectionInsertOffset finds the exact byte offset after the last non-blank line in
// the managed section before the next level-1 or level-2 heading.
func findSectionInsertOffset(lines []rawLine, headingIdx int) (int, bool) {
	inFence := false
	lastContentEnd := lines[headingIdx].end
	hasBody := false
	for i := headingIdx + 1; i < len(lines); i++ {
		text := lines[i].text
		if isFenceToggle(text) {
			inFence = !inFence
			lastContentEnd = lines[i].end
			hasBody = true
			continue
		}
		if !inFence {
			if level, _, ok := parseATXHeading(text); ok && level <= 2 {
				break
			}
		}
		if strings.TrimSpace(text) != "" {
			lastContentEnd = lines[i].end
			hasBody = true
		}
	}
	return lastContentEnd, hasBody
}

// spliceBytes inserts entry at insertPos while preserving existing[:insertPos] and
// existing[insertPos:] byte-for-byte.
func spliceBytes(existing []byte, insertPos int, hasBody bool, entry string) []byte {
	var prefix string
	if insertPos > 0 && existing[insertPos-1] != '\n' {
		prefix = "\n"
	}
	if !hasBody {
		prefix += "\n"
	}
	insertion := []byte(prefix + entry + "\n")
	out := make([]byte, 0, len(existing)+len(insertion))
	out = append(out, existing[:insertPos]...)
	out = append(out, insertion...)
	out = append(out, existing[insertPos:]...)
	return out
}

// appendNewSection appends a brand-new managed heading and entry to the end of existing.
func appendNewSection(existing []byte, heading, entry string) []byte {
	if len(existing) == 0 {
		return []byte(heading + "\n\n" + entry + "\n")
	}
	sep := "\n\n"
	if bytes.HasSuffix(existing, []byte("\n\n")) {
		sep = ""
	} else if bytes.HasSuffix(existing, []byte("\n")) {
		sep = "\n"
	}
	suffix := []byte(sep + heading + "\n\n" + entry + "\n")
	out := make([]byte, 0, len(existing)+len(suffix))
	out = append(out, existing...)
	out = append(out, suffix...)
	return out
}

// recordJournalRows persists all planned writes as pending journal rows before disk I/O.
func recordJournalRows(ctx context.Context, kbStore *store.Store, writes []plannedWrite, now int64) error {
	return kbStore.Write(ctx, func(tx *sql.Tx) error {
		for i := range writes {
			res, err := tx.ExecContext(ctx,
				`INSERT INTO publication_journal (
					claim_id, repo_key, target_path, base_sha256, intended_sha256,
					intended_content, state, created, updated
				 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				writes[i].claimID, writes[i].repoKey, writes[i].targetRel,
				writes[i].baseSHA256, writes[i].intendedSHA256, string(writes[i].intendedContent),
				JournalPending, now, now,
			)
			if err != nil {
				return err
			}
			id, err := res.LastInsertId()
			if err != nil {
				return err
			}
			writes[i].journalID = id
		}
		return nil
	})
}

// executeJournalWrites checks base hashes, atomically writes files, and marks journal rows applied.
func executeJournalWrites(ctx context.Context, kbStore *store.Store, writes []plannedWrite, now int64) error {
	for _, w := range writes {
		currentHash, err := currentDiskSHA256(w.targetAbs)
		if err != nil {
			return err
		}
		if currentHash != w.baseSHA256 && currentHash != w.intendedSHA256 {
			_ = updateJournalState(ctx, kbStore, w.journalID, JournalConflict, now)
			return validationErrorf(ErrPublicationConflict, "Publication conflict: %s changed on disk", w.targetRel)
		}
		if currentHash != w.intendedSHA256 {
			if err := atomicWriteFile(w.targetAbs, w.intendedContent, w.mode); err != nil {
				return err
			}
		}
		if err := updateJournalState(ctx, kbStore, w.journalID, JournalApplied, now); err != nil {
			return err
		}
	}
	return nil
}

// currentDiskSHA256 returns the SHA-256 hex digest of path, or "" if the file does not exist.
func currentDiskSHA256(path string) (string, error) {
	data, err := readBoundedFile(path, maxMarkdownBytes)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return sha256Hex(data), nil
}

// atomicWriteFile writes data to a temp file in the target directory, syncs, sets mode,
// and atomically renames it over targetAbs.
func atomicWriteFile(targetAbs string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(targetAbs)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if mode == 0 {
		mode = 0o644
	}
	tmp, err := os.CreateTemp(dir, ".agentcy-pub-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetAbs); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// updateJournalState updates one publication_journal row's state.
func updateJournalState(ctx context.Context, kbStore *store.Store, journalID int64, state string, now int64) error {
	return kbStore.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`UPDATE publication_journal SET state = ?, updated = ? WHERE id = ?`,
			state, now, journalID,
		)
		return err
	})
}

// finalizeClaimPublished marks a claim as TierPublished with its published target_path.
func finalizeClaimPublished(ctx context.Context, kbStore *store.Store, claimID, targetRel string, now int64) error {
	return kbStore.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`UPDATE claim SET tier = ?, target_path = ?, updated = ? WHERE id = ?`,
			TierPublished, targetRel, now, claimID,
		)
		return err
	})
}

// resolveRepoForRecovery loads or enrolls repo for publication recovery.
func resolveRepoForRecovery(ctx context.Context, kbStore *store.Store, repoKey, rootPath string, now int64) (Repo, error) {
	if rootPath != "" {
		return EnrollRepo(ctx, kbStore, repoKey, rootPath, now)
	}
	var repo Repo
	var found bool
	err := kbStore.Read(ctx, func(tx *sql.Tx) error {
		var err error
		repo, found, err = loadRepoTx(ctx, tx, repoKey)
		return err
	})
	if err != nil || !found {
		return Repo{}, err
	}
	return repo, nil
}

// loadPendingJournalRows reads pending journal entries for repoKey in insertion order.
func loadPendingJournalRows(ctx context.Context, kbStore *store.Store, repoKey string) ([]journalRow, error) {
	var rowsList []journalRow
	err := kbStore.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx,
			`SELECT id, claim_id, repo_key, target_path, base_sha256, intended_sha256, intended_content
			 FROM publication_journal
			 WHERE repo_key = ? AND state = ?
			 ORDER BY id ASC`,
			repoKey, JournalPending,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r journalRow
			if err := rows.Scan(
				&r.id, &r.claimID, &r.repoKey, &r.targetPath,
				&r.baseSHA256, &r.intendedSHA256, &r.intendedContent,
			); err != nil {
				return err
			}
			rowsList = append(rowsList, r)
		}
		return rows.Err()
	})
	return rowsList, err
}

// recoverOneJournalRow reconciles one pending journal entry against disk.
func recoverOneJournalRow(ctx context.Context, kbStore *store.Store, repo Repo, row journalRow, now int64) (*RecoveryConflict, error) {
	targetAbs, _, err := IsEnrolledPath(repo.RootPath, repo.EnrolledPaths, row.targetPath)
	if err != nil || !isMarkdownPath(row.targetPath) {
		_ = updateJournalState(ctx, kbStore, row.id, JournalConflict, now)
		return &RecoveryConflict{
			JournalID:  row.id,
			ClaimID:    row.claimID,
			RepoKey:    row.repoKey,
			TargetPath: row.targetPath,
			Reason:     "target path is no longer inside enrolled knowledge locations",
		}, nil
	}
	currentHash, err := currentDiskSHA256(targetAbs)
	if err != nil {
		return nil, err
	}
	if currentHash == row.intendedSHA256 {
		return nil, updateJournalState(ctx, kbStore, row.id, JournalApplied, now)
	}
	if currentHash != row.baseSHA256 {
		if err := updateJournalState(ctx, kbStore, row.id, JournalConflict, now); err != nil {
			return nil, err
		}
		return &RecoveryConflict{
			JournalID:  row.id,
			ClaimID:    row.claimID,
			RepoKey:    row.repoKey,
			TargetPath: row.targetPath,
			Reason:     "file content diverged on disk before recovery",
		}, nil
	}
	mode := existingModeOrDefault(targetAbs)
	if err := atomicWriteFile(targetAbs, []byte(row.intendedContent), mode); err != nil {
		return nil, err
	}
	return nil, updateJournalState(ctx, kbStore, row.id, JournalApplied, now)
}

// existingModeOrDefault returns the file's permission bits or 0644 when absent.
func existingModeOrDefault(path string) os.FileMode {
	info, err := os.Stat(path)
	if err != nil {
		return 0o644
	}
	return info.Mode().Perm()
}

// finalizeRecoveredClaims marks claims published when all their journal rows are applied.
func finalizeRecoveredClaims(ctx context.Context, kbStore *store.Store, claimIDs map[string]bool, now int64) ([]string, error) {
	applied := []string{}
	err := kbStore.Write(ctx, func(tx *sql.Tx) error {
		for claimID := range claimIDs {
			var unresolved int
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM publication_journal WHERE claim_id = ? AND state != ?`,
				claimID, JournalApplied,
			).Scan(&unresolved); err != nil {
				return err
			}
			if unresolved > 0 {
				continue
			}
			var firstTarget string
			_ = tx.QueryRowContext(ctx,
				`SELECT target_path FROM publication_journal WHERE claim_id = ? ORDER BY id ASC LIMIT 1`,
				claimID,
			).Scan(&firstTarget)
			if _, err := tx.ExecContext(ctx,
				`UPDATE claim SET tier = ?, target_path = ?, updated = ? WHERE id = ?`,
				TierPublished, firstTarget, now, claimID,
			); err != nil {
				return err
			}
			applied = append(applied, claimID)
		}
		return nil
	})
	sort.Strings(applied)
	return applied, err
}

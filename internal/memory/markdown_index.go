package memory

import (
	"context"
	"database/sql"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"github.com/witseko/agentcy/internal/store"
)

// ftsMaxTerms caps the number of tokens included in one FTS5 MATCH expression.
const ftsMaxTerms = 8

// markdownSectionRow holds one parsed Markdown heading section ready for indexing.
type markdownSectionRow struct {
	heading   string
	level     int
	startLine int
	endLine   int
	summary   string
	body      string
}

// indexedFileMeta stores the cached stat and hash metadata for one Markdown file.
type indexedFileMeta struct {
	size    int64
	mtimeNs int64
	sha256  string
}

// discoveredMarkdownFile describes one enrolled Markdown file found on disk.
type discoveredMarkdownFile struct {
	relPath string
	absPath string
	size    int64
	mtimeNs int64
}

// markdownUpdate holds a file whose index rows need to be inserted or refreshed.
type markdownUpdate struct {
	relPath  string
	size     int64
	mtimeNs  int64
	sha256   string
	metaOnly bool
	sections []markdownSectionRow
}

// refreshMarkdownIndex refreshes the SQLite FTS5 Markdown section index for repo on
// demand. Files with unchanged size and mtime are skipped; changed files are hashed with
// SHA-256 and re-parsed only when content differs; deleted files are pruned.
func refreshMarkdownIndex(ctx context.Context, kbStore *store.Store, repo Repo, now int64) error {
	if repo.RootPath == "" || len(repo.EnrolledPaths) == 0 {
		return nil
	}
	discovered := discoverEnrolledMarkdown(repo.RootPath, repo.EnrolledPaths)
	existing, err := loadIndexedFiles(ctx, kbStore, repo)
	if err != nil {
		return err
	}
	updates, deleted := planMarkdownUpdates(discovered, existing)
	if len(updates) == 0 && len(deleted) == 0 {
		return nil
	}
	return applyMarkdownUpdates(ctx, kbStore, repo, updates, deleted, now)
}

// discoverEnrolledMarkdown walks every enrolled path inside rootReal and returns all
// regular .md files strictly contained within rootReal.
func discoverEnrolledMarkdown(rootReal string, enrolledPaths []string) []discoveredMarkdownFile {
	seen := map[string]bool{}
	var found []discoveredMarkdownFile
	for _, enrolled := range enrolledPaths {
		absPath, cleanRel, err := ResolveContainedPath(rootReal, enrolled, true)
		if err != nil {
			continue
		}
		found = appendEnrolledMarkdown(found, seen, rootReal, absPath, cleanRel)
	}
	sort.Slice(found, func(i, j int) bool {
		return found[i].relPath < found[j].relPath
	})
	return found
}

// appendEnrolledMarkdown adds one enrolled file or walks one enrolled directory.
func appendEnrolledMarkdown(found []discoveredMarkdownFile, seen map[string]bool, rootReal, absPath, cleanRel string) []discoveredMarkdownFile {
	info, err := os.Stat(absPath)
	if err != nil {
		return found
	}
	if !info.IsDir() {
		return maybeAddMarkdownFile(found, seen, absPath, cleanRel, info)
	}
	_ = filepath.WalkDir(absPath, func(walkPath string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if entry.IsDir() {
			return skipHiddenOrVendorDir(entry.Name(), walkPath, absPath)
		}
		rel, err := filepath.Rel(rootReal, walkPath)
		if err != nil {
			return nil
		}
		resolvedAbs, safeRel, err := ResolveContainedPath(rootReal, filepath.ToSlash(rel), true)
		if err != nil {
			return nil
		}
		stat, err := os.Stat(resolvedAbs)
		if err != nil {
			return nil
		}
		found = maybeAddMarkdownFile(found, seen, resolvedAbs, safeRel, stat)
		return nil
	})
	return found
}

// skipHiddenOrVendorDir skips .git and hidden directories below the walk root.
func skipHiddenOrVendorDir(name, walkPath, rootWalk string) error {
	if walkPath == rootWalk {
		return nil
	}
	if strings.HasPrefix(name, ".") || name == "node_modules" {
		return filepath.SkipDir
	}
	return nil
}

// maybeAddMarkdownFile appends a regular .md file if not already seen.
func maybeAddMarkdownFile(found []discoveredMarkdownFile, seen map[string]bool, absPath, relPath string, info os.FileInfo) []discoveredMarkdownFile {
	if !info.Mode().IsRegular() || !isMarkdownPath(relPath) || seen[relPath] {
		return found
	}
	if info.Size() > maxMarkdownBytes {
		return found
	}
	seen[relPath] = true
	return append(found, discoveredMarkdownFile{
		relPath: relPath,
		absPath: absPath,
		size:    info.Size(),
		mtimeNs: info.ModTime().UnixNano(),
	})
}

// isMarkdownPath reports whether path has a .md extension.
func isMarkdownPath(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".md")
}

// loadIndexedFiles reads the cached markdown_file metadata for repoKey.
func loadIndexedFiles(ctx context.Context, kbStore *store.Store, repo Repo) (map[string]indexedFileMeta, error) {
	result := map[string]indexedFileMeta{}
	err := kbStore.Read(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx,
			`SELECT rel_path, file_size, file_mtime_ns, content_sha256
			 FROM markdown_file WHERE repo_key = ? AND checkout_path = ?`,
			repo.RepoKey, repo.RootPath,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var relPath string
			var meta indexedFileMeta
			if err := rows.Scan(&relPath, &meta.size, &meta.mtimeNs, &meta.sha256); err != nil {
				return err
			}
			result[relPath] = meta
		}
		return rows.Err()
	})
	return result, err
}

// planMarkdownUpdates compares discovered disk files against cached SQLite metadata.
func planMarkdownUpdates(discovered []discoveredMarkdownFile, existing map[string]indexedFileMeta) ([]markdownUpdate, []string) {
	present := make(map[string]bool, len(discovered))
	var updates []markdownUpdate
	for _, file := range discovered {
		present[file.relPath] = true
		prev, ok := existing[file.relPath]
		if ok && prev.size == file.size && prev.mtimeNs == file.mtimeNs {
			continue
		}
		update, valid := buildMarkdownUpdate(file, prev, ok)
		if valid {
			updates = append(updates, update)
		}
	}
	var deleted []string
	for relPath := range existing {
		if !present[relPath] {
			deleted = append(deleted, relPath)
		}
	}
	sort.Strings(deleted)
	return updates, deleted
}

// buildMarkdownUpdate hashes a modified file and parses its sections only if SHA-256 changed.
func buildMarkdownUpdate(file discoveredMarkdownFile, prev indexedFileMeta, hadPrev bool) (markdownUpdate, bool) {
	data, err := readBoundedFile(file.absPath, maxMarkdownBytes)
	if err != nil {
		return markdownUpdate{}, false
	}
	digest := sha256Hex(data)
	if hadPrev && prev.sha256 == digest {
		return markdownUpdate{
			relPath:  file.relPath,
			size:     file.size,
			mtimeNs:  file.mtimeNs,
			sha256:   digest,
			metaOnly: true,
		}, true
	}
	return markdownUpdate{
		relPath:  file.relPath,
		size:     file.size,
		mtimeNs:  file.mtimeNs,
		sha256:   digest,
		sections: parseMarkdownSections(file.relPath, string(data)),
	}, true
}

// applyMarkdownUpdates writes planned Markdown index changes in one write transaction.
// Sections are deleted explicitly before markdown_file deletion so markdown_fts triggers fire.
func applyMarkdownUpdates(ctx context.Context, kbStore *store.Store, repo Repo, updates []markdownUpdate, deleted []string, now int64) error {
	return kbStore.Write(ctx, func(tx *sql.Tx) error {
		for _, relPath := range deleted {
			if err := deleteMarkdownFileTx(ctx, tx, repo, relPath); err != nil {
				return err
			}
		}
		for _, upd := range updates {
			if err := upsertMarkdownUpdateTx(ctx, tx, repo, upd, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// deleteMarkdownFileTx removes one Markdown file's sections (firing FTS triggers) and metadata.
func deleteMarkdownFileTx(ctx context.Context, tx *sql.Tx, repo Repo, relPath string) error {
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM markdown_section WHERE repo_key = ? AND checkout_path = ? AND rel_path = ?`,
		repo.RepoKey, repo.RootPath, relPath,
	); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx,
		`DELETE FROM markdown_file WHERE repo_key = ? AND checkout_path = ? AND rel_path = ?`,
		repo.RepoKey, repo.RootPath, relPath,
	)
	return err
}

// upsertMarkdownUpdateTx writes one refreshed Markdown file and its sections.
func upsertMarkdownUpdateTx(ctx context.Context, tx *sql.Tx, repo Repo, upd markdownUpdate, now int64) error {
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO markdown_file (repo_key, checkout_path, rel_path, file_size, file_mtime_ns, content_sha256, updated)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(repo_key, checkout_path, rel_path) DO UPDATE SET
			file_size = excluded.file_size,
			file_mtime_ns = excluded.file_mtime_ns,
			content_sha256 = excluded.content_sha256,
			updated = excluded.updated`,
		repo.RepoKey, repo.RootPath, upd.relPath, upd.size, upd.mtimeNs, upd.sha256, now,
	); err != nil {
		return err
	}
	if upd.metaOnly {
		return nil
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM markdown_section WHERE repo_key = ? AND checkout_path = ? AND rel_path = ?`,
		repo.RepoKey, repo.RootPath, upd.relPath,
	); err != nil {
		return err
	}
	for _, sec := range upd.sections {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO markdown_section (repo_key, checkout_path, rel_path, heading, level, start_line, end_line, summary, body)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			repo.RepoKey, repo.RootPath, upd.relPath, sec.heading, sec.level, sec.startLine, sec.endLine, sec.summary, sec.body,
		); err != nil {
			return err
		}
	}
	return nil
}

// sectionParser tracks state while splitting a Markdown document into heading sections.
type sectionParser struct {
	sections  []markdownSectionRow
	heading   string
	level     int
	startLine int
	bodyLines []string
	inFence   bool
}

// parseMarkdownSections splits a Markdown document into ATX heading sections while
// ignoring lines inside fenced code blocks.
func parseMarkdownSections(relPath, content string) []markdownSectionRow {
	lines := splitNormalizedLines(content)
	if len(lines) == 0 {
		return nil
	}
	parser := sectionParser{
		heading:   filepath.Base(relPath),
		startLine: 1,
	}
	for idx, line := range lines {
		parser.consumeLine(idx+1, line)
	}
	parser.flush(len(lines))
	return parser.sections
}

// consumeLine processes one Markdown line, updating fence state or starting a new section.
func (p *sectionParser) consumeLine(lineNum int, line string) {
	if isFenceToggle(line) {
		p.inFence = !p.inFence
		p.bodyLines = append(p.bodyLines, line)
		return
	}
	level, title, isHeading := parseATXHeading(line)
	if p.inFence || !isHeading {
		p.bodyLines = append(p.bodyLines, line)
		return
	}
	if lineNum > p.startLine {
		p.flush(lineNum - 1)
	}
	p.heading = title
	p.level = level
	p.startLine = lineNum
	p.bodyLines = nil
}

// flush finalizes the current section into p.sections when non-empty.
func (p *sectionParser) flush(endLine int) {
	body := strings.TrimSpace(strings.Join(p.bodyLines, "\n"))
	if p.level == 0 && body == "" {
		return
	}
	p.sections = append(p.sections, markdownSectionRow{
		heading:   p.heading,
		level:     p.level,
		startLine: p.startLine,
		endLine:   endLine,
		summary:   summarizeSectionBody(body),
		body:      body,
	})
}

// isFenceToggle reports whether line starts a Markdown fenced code block delimiter.
func isFenceToggle(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")
}

// parseATXHeading parses an ATX heading (# through ######) into level and title.
func parseATXHeading(line string) (int, string, bool) {
	level := 0
	for level < len(line) && line[level] == '#' {
		level++
	}
	if level == 0 || level > 6 || level >= len(line) || line[level] != ' ' {
		return 0, "", false
	}
	title := strings.TrimSpace(line[level+1:])
	title = strings.TrimRight(title, " #")
	if title == "" {
		return 0, "", false
	}
	return level, title, true
}

// summarizeSectionBody builds a short single-line preview from a section body.
func summarizeSectionBody(body string) string {
	const maxSummaryRunes = 180
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || isFenceToggle(trimmed) {
			continue
		}
		runes := []rune(trimmed)
		if len(runes) <= maxSummaryRunes {
			return trimmed
		}
		return string(runes[:maxSummaryRunes]) + "..."
	}
	return ""
}

// ftsMatchExpression converts free-text query words into a safe quoted FTS5 prefix
// query ("word1"* "word2"*) so query punctuation and operators cannot affect FTS5 syntax.
func ftsMatchExpression(query string) string {
	terms := strings.FieldsFunc(query, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
	})
	if len(terms) == 0 {
		return ""
	}
	if len(terms) > ftsMaxTerms {
		terms = terms[:ftsMaxTerms]
	}
	quoted := make([]string, 0, len(terms))
	for _, term := range terms {
		quoted = append(quoted, `"`+term+`"*`)
	}
	return strings.Join(quoted, " ")
}

// searchMarkdownFTSTx searches only the selected checkout of each repository.
func searchMarkdownFTSTx(ctx context.Context, tx *sql.Tx, expression string, repos []Repo, scope string, limit int) ([]MarkdownHit, error) {
	if expression == "" || len(repos) == 0 {
		return []MarkdownHit{}, nil
	}
	checkouts := make([]string, 0, len(repos))
	queryArgs := []any{expression}
	for _, repo := range repos {
		checkouts = append(checkouts, "(?, ?)")
		queryArgs = append(queryArgs, repo.RepoKey, repo.RootPath)
	}
	query := `SELECT ms.repo_key, r.name, ms.rel_path, ms.heading, ms.level, ms.start_line, ms.end_line, ms.summary
		 FROM markdown_fts
		 JOIN markdown_section ms ON ms.id = markdown_fts.rowid
		 JOIN repo r ON r.repo_key = ms.repo_key
		 WHERE markdown_fts MATCH ? AND (ms.repo_key, ms.checkout_path) IN (VALUES ` + strings.Join(checkouts, ", ") + `)`
	if scope != "" {
		query += ` AND (ms.rel_path LIKE ? ESCAPE '\' OR ms.heading LIKE ? ESCAPE '\')`
		like := "%" + escapeLike(scope) + "%"
		queryArgs = append(queryArgs, like, like)
	}
	query += ` ORDER BY markdown_fts.rank LIMIT ?`
	queryArgs = append(queryArgs, limit)
	rows, err := tx.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	hits := []MarkdownHit{}
	for rows.Next() {
		var hit MarkdownHit
		if err := rows.Scan(
			&hit.RepoKey, &hit.RepoName, &hit.RelPath, &hit.Heading,
			&hit.Level, &hit.StartLine, &hit.EndLine, &hit.Summary,
		); err != nil {
			return nil, err
		}
		hits = append(hits, hit)
	}
	return hits, rows.Err()
}

// inPlaceholders builds a parameterized "?, ?, ..." SQL list and matching argument slice.
func inPlaceholders(values []string) (string, []any) {
	parts := make([]string, len(values))
	args := make([]any, len(values))
	for i, val := range values {
		parts[i] = "?"
		args[i] = val
	}
	return strings.Join(parts, ", "), args
}

// escapeLike escapes SQLite LIKE wildcards using backslash as the ESCAPE character.
func escapeLike(text string) string {
	text = strings.ReplaceAll(text, `\`, `\\`)
	text = strings.ReplaceAll(text, `%`, `\%`)
	text = strings.ReplaceAll(text, `_`, `\_`)
	return text
}

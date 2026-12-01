package memory

import "github.com/witseko/agentcy/internal/wire"

// Allowed claim kinds.
const (
	KindFact     = "fact"
	KindContract = "contract"
	KindDecision = "decision"
)

// Allowed claim publication tiers.
const (
	TierLiveVerified   = "live_verified"
	TierPendingPublish = "pending_publish"
	TierPublished      = "published"
	TierRejected       = "rejected"
)

// Allowed claim freshness and conflict statuses.
const (
	StatusActive    = "active"
	StatusStale     = "stale"
	StatusContested = "contested"
)

// Allowed knowledge gap statuses.
const (
	GapOpen     = "open"
	GapResolved = "resolved"
)

// Publication journal states.
const (
	JournalPending  = "pending"
	JournalApplied  = "applied"
	JournalConflict = "conflict"
)

// Default enrollment paths when .agentcy.json is absent.
const (
	DefaultEntryDoc = "README.md"
	DefaultDocsDir  = "docs"
)

// ManagedSectionHeading is the Markdown heading managed by Tier 2 publication.
const ManagedSectionHeading = "## Verified claims"

// Input size and count limits.
const (
	maxClaimRunes      = 1000
	maxScopeRunes      = 200
	maxQuestionRunes   = 1000
	maxGroupRunes      = 80
	maxPathRunes       = 500
	maxEvidenceItems   = 8
	maxEvidenceBytes   = 10 * 1024 * 1024
	maxMarkdownBytes   = 2 * 1024 * 1024
	maxConfigBytes     = 64 * 1024
	defaultSearchLimit = 25
	maxSearchLimit     = 100
	maxDeltaClaims     = 50
	maxDeltaGaps       = 20
)

// Repo describes one enrolled repository checkout registered in knowledge.sqlite3.
type Repo struct {
	RepoKey       string
	RootPath      string
	Name          string
	GroupName     string
	EntryDoc      string
	EnrolledPaths []string
	Updated       int64
}

// ToWire serializes Repo as an ordered JSON object.
func (repo Repo) ToWire() wire.Value {
	value := wire.NewObject()
	value.Set("repo", wire.TextValue(repo.Name))
	value.Set("repo_key", wire.TextValue(repo.RepoKey))
	value.Set("root_path", wire.TextValue(repo.RootPath))
	value.Set("name", wire.TextValue(repo.Name))
	value.Set("group", wire.TextValue(repo.GroupName))
	value.Set("entry_doc", wire.TextValue(repo.EntryDoc))
	value.Set("enrolled_paths", wire.TextList(repo.EnrolledPaths))
	value.Set("updated", wire.IntValue(repo.Updated))
	return value
}

// EvidenceInput is one caller-supplied file citation to verify against disk.
type EvidenceInput struct {
	Path      string
	StartLine int
	EndLine   int
	Excerpt   string
	Commit    string
}

// Evidence is one verified, persisted file citation attached to a Claim.
type Evidence struct {
	ClaimID       string
	Ord           int
	RepoKey       string
	RelPath       string
	StartLine     int
	EndLine       int
	CommitSHA     string
	Excerpt       string
	ExcerptSHA256 string
	FileSize      int64
	FileMtimeNs   int64
}

// ToWire serializes Evidence as an ordered JSON object.
func (ev Evidence) ToWire() wire.Value {
	value := wire.NewObject()
	value.Set("repo", wire.TextValue(ev.RepoKey))
	value.Set("repo_key", wire.TextValue(ev.RepoKey))
	value.Set("path", wire.TextValue(ev.RelPath))
	value.Set("start_line", wire.IntValue(int64(ev.StartLine)))
	value.Set("end_line", wire.IntValue(int64(ev.EndLine)))
	value.Set("commit", wire.TextValue(ev.CommitSHA))
	value.Set("excerpt", wire.TextValue(ev.Excerpt))
	value.Set("excerpt_sha256", wire.TextValue(ev.ExcerptSHA256))
	return value
}

// Claim is one verified knowledge base entry across Tier 1 and Tier 2.
type Claim struct {
	Seq           int64
	ID            string
	RepoKey       string
	RepoName      string
	GroupName     string
	Scope         string
	Kind          string
	Tier          string
	Status        string
	ClaimText     string
	AuthorLabel   string
	RoomID        string
	SubmissionKey string
	SupersedesID  string
	ContradictsID string
	TargetPath    string
	Created       int64
	Updated       int64
	Evidence      []Evidence
}

// ToWire serializes Claim as an ordered JSON object.
func (claim Claim) ToWire() wire.Value {
	evList := make([]wire.Value, 0, len(claim.Evidence))
	for _, ev := range claim.Evidence {
		evList = append(evList, ev.ToWire())
	}
	value := wire.NewObject()
	value.Set("seq", wire.IntValue(claim.Seq))
	value.Set("id", wire.TextValue(claim.ID))
	value.Set("repo", wire.TextValue(claim.RepoName))
	value.Set("repo_key", wire.TextValue(claim.RepoKey))
	value.Set("repo_name", wire.TextValue(claim.RepoName))
	value.Set("group", wire.TextValue(claim.GroupName))
	value.Set("scope", wire.TextValue(claim.Scope))
	value.Set("kind", wire.TextValue(claim.Kind))
	value.Set("tier", wire.TextValue(claim.Tier))
	value.Set("status", wire.TextValue(claim.Status))
	value.Set("claim", wire.TextValue(claim.ClaimText))
	value.Set("author", wire.TextValue(claim.AuthorLabel))
	value.Set("room", wire.TextValue(claim.RoomID))
	value.Set("supersedes", wire.TextValue(claim.SupersedesID))
	value.Set("contradicts", wire.TextValue(claim.ContradictsID))
	value.Set("target_path", wire.TextValue(claim.TargetPath))
	value.Set("created", wire.IntValue(claim.Created))
	value.Set("updated", wire.IntValue(claim.Updated))
	value.Set("evidence", wire.ListValue(evList))
	return value
}

// ToRejectWire serializes a rejected Claim into the operator_kb_reject wire shape.
func (claim Claim) ToRejectWire() wire.Value {
	value := wire.NewObject()
	value.Set("claim_id", wire.TextValue(claim.ID))
	value.Set("rejected", wire.BoolValue(claim.Tier == TierRejected))
	value.Set("tier", wire.TextValue(claim.Tier))
	value.Set("claim", claim.ToWire())
	return value
}

// KnowledgeGap is a cross-repository question opened via RequestKB and resolved when a
// verified claim cites its ID.
type KnowledgeGap struct {
	Seq               int64
	ID                string
	TargetRepoKey     string
	TargetRepoName    string
	GroupName         string
	Scope             string
	Question          string
	Status            string
	ResolvedByClaimID string
	RequesterRoom     string
	RequesterLabel    string
	SubmissionKey     string
	Created           int64
	ResolvedAt        int64
}

// ToWire serializes KnowledgeGap as an ordered JSON object.
func (gap KnowledgeGap) ToWire() wire.Value {
	targetName := gap.TargetRepoName
	if targetName == "" {
		targetName = gap.TargetRepoKey
	}
	value := wire.NewObject()
	value.Set("seq", wire.IntValue(gap.Seq))
	value.Set("id", wire.TextValue(gap.ID))
	value.Set("target_repo", wire.TextValue(targetName))
	value.Set("target_repo_key", wire.TextValue(gap.TargetRepoKey))
	value.Set("group", wire.TextValue(gap.GroupName))
	value.Set("scope", wire.TextValue(gap.Scope))
	value.Set("question", wire.TextValue(gap.Question))
	value.Set("status", wire.TextValue(gap.Status))
	value.Set("resolved_by_claim_id", wire.TextValue(gap.ResolvedByClaimID))
	value.Set("requester_room", wire.TextValue(gap.RequesterRoom))
	value.Set("requester", wire.TextValue(gap.RequesterLabel))
	value.Set("created", wire.IntValue(gap.Created))
	value.Set("resolved_at", wire.IntValue(gap.ResolvedAt))
	return value
}

// MarkdownHit is one indexed Markdown section matching a knowledge search query.
type MarkdownHit struct {
	RepoKey   string
	RepoName  string
	RelPath   string
	Heading   string
	Level     int
	StartLine int
	EndLine   int
	Summary   string
}

// ToWire serializes MarkdownHit as an ordered JSON object.
func (hit MarkdownHit) ToWire() wire.Value {
	value := wire.NewObject()
	value.Set("repo_key", wire.TextValue(hit.RepoKey))
	value.Set("repo_name", wire.TextValue(hit.RepoName))
	value.Set("path", wire.TextValue(hit.RelPath))
	value.Set("heading", wire.TextValue(hit.Heading))
	value.Set("level", wire.IntValue(int64(hit.Level)))
	value.Set("start_line", wire.IntValue(int64(hit.StartLine)))
	value.Set("end_line", wire.IntValue(int64(hit.EndLine)))
	value.Set("summary", wire.TextValue(hit.Summary))
	return value
}

// RecordFindingRequest holds all inputs for RecordFinding.
type RecordFindingRequest struct {
	RepoKey         string
	RootPath        string
	GroupName       string
	Scope           string
	Kind            string
	ClaimText       string
	AuthorLabel     string
	RoomID          string
	SubmissionKey   string
	Evidence        []EvidenceInput
	ProposeMarkdown bool
	TargetPath      string
	SupersedesID    string
	ContradictsID   string
	ResolvesGapID   string
	Env             []string
	Now             int64
}

// RecordFindingResult is returned by RecordFinding.
type RecordFindingResult struct {
	Claim      Claim
	Idempotent bool
}

// ToWire serializes RecordFindingResult as an ordered JSON object.
func (res RecordFindingResult) ToWire() wire.Value {
	value := wire.NewObject()
	value.Set("id", wire.TextValue(res.Claim.ID))
	value.Set("seq", wire.IntValue(res.Claim.Seq))
	value.Set("tier", wire.TextValue(res.Claim.Tier))
	value.Set("status", wire.TextValue(res.Claim.Status))
	value.Set("idempotent", wire.BoolValue(res.Idempotent))
	value.Set("claim", res.Claim.ToWire())
	return value
}

// SearchKBRequest holds all inputs for SearchKB.
type SearchKBRequest struct {
	RepoKey  string
	RootPath string
	Query    string
	Repo     string
	Group    string
	Scope    string
	Kind     string
	AfterSeq int64
	Limit    int
	Now      int64
}

// SearchKBResult is returned by SearchKB.
type SearchKBResult struct {
	Claims       []Claim
	MarkdownHits []MarkdownHit
	OpenGaps     []KnowledgeGap
	LatestSeq    int64
}

// ToWire serializes SearchKBResult as an ordered JSON object.
func (res SearchKBResult) ToWire() wire.Value {
	value := wire.NewObject()
	value.Set("claims", claimsToWire(res.Claims))
	value.Set("markdown_hits", markdownHitsToWire(res.MarkdownHits))
	value.Set("open_gaps", gapsToWire(res.OpenGaps))
	value.Set("latest_seq", wire.IntValue(res.LatestSeq))
	return value
}

// RequestKBRequest holds all inputs for RequestKB.
type RequestKBRequest struct {
	CallerRepoKey  string
	CallerRootPath string
	TargetRepo     string
	Scope          string
	Question       string
	RequesterRoom  string
	RequesterLabel string
	SubmissionKey  string
	Now            int64
}

// RequestKBResult is returned by RequestKB.
type RequestKBResult struct {
	Gap            KnowledgeGap
	Idempotent     bool
	ExistingClaims []Claim
	MarkdownHits   []MarkdownHit
}

// ToWire serializes RequestKBResult as an ordered JSON object.
func (res RequestKBResult) ToWire() wire.Value {
	value := wire.NewObject()
	value.Set("gap", res.Gap.ToWire())
	value.Set("idempotent", wire.BoolValue(res.Idempotent))
	value.Set("existing_claims", claimsToWire(res.ExistingClaims))
	value.Set("markdown_hits", markdownHitsToWire(res.MarkdownHits))
	return value
}

// KBDelta carries incremental knowledge updates for piggybacking onto isolated reads.
type KBDelta struct {
	Claims    []Claim
	OpenGaps  []KnowledgeGap
	LatestSeq int64
}

// IsEmpty reports whether the delta contains neither new claims nor open gaps.
func (delta KBDelta) IsEmpty() bool {
	return len(delta.Claims) == 0 && len(delta.OpenGaps) == 0
}

// ToWire serializes KBDelta as an ordered JSON object.
func (delta KBDelta) ToWire() wire.Value {
	value := wire.NewObject()
	value.Set("claims", claimsToWire(delta.Claims))
	value.Set("open_gaps", gapsToWire(delta.OpenGaps))
	value.Set("latest_seq", wire.IntValue(delta.LatestSeq))
	return value
}

// ListKBRequest holds all inputs for operator-facing KB listing.
type ListKBRequest struct {
	RepoKey      string
	RootPath     string
	Group        string
	Tier         string
	IncludeStale bool
	Now          int64
}

// ListKBResult holds the operator-facing view of a repository's federated knowledge base.
type ListKBResult struct {
	Repo      Repo
	GroupName string
	Repos     []Repo
	Claims    []Claim
	Gaps      []KnowledgeGap
	LatestSeq int64
}

// ToWire serializes ListKBResult as an ordered JSON object matching operator_kb_list.
func (res ListKBResult) ToWire() wire.Value {
	repoItems := make([]wire.Value, 0, len(res.Repos))
	for _, repo := range res.Repos {
		repoItems = append(repoItems, repo.ToWire())
	}
	value := wire.NewObject()
	value.Set("repo", wire.TextValue(res.Repo.Name))
	value.Set("repo_key", wire.TextValue(res.Repo.RepoKey))
	value.Set("group", wire.TextValue(res.GroupName))
	value.Set("repos", wire.ListValue(repoItems))
	value.Set("claims", claimsToWire(res.Claims))
	value.Set("gaps", gapsToWire(res.Gaps))
	value.Set("latest_seq", wire.IntValue(res.LatestSeq))
	return value
}

// ApproveClaimRequest holds all inputs for Tier 2 Markdown publication.
type ApproveClaimRequest struct {
	RepoKey    string
	RootPath   string
	ClaimID    string
	TargetPath string
	Now        int64
}

// ApproveClaimResult reports the published claim and modified Markdown files.
type ApproveClaimResult struct {
	Claim      Claim
	TargetPath string
	IndexPath  string
	Published  bool
}

// ToWire serializes ApproveClaimResult as an ordered JSON object matching operator_kb_approve.
func (res ApproveClaimResult) ToWire() wire.Value {
	value := wire.NewObject()
	value.Set("claim_id", wire.TextValue(res.Claim.ID))
	value.Set("published", wire.BoolValue(res.Published))
	value.Set("tier", wire.TextValue(res.Claim.Tier))
	value.Set("target_path", wire.TextValue(res.TargetPath))
	value.Set("index_path", wire.TextValue(res.IndexPath))
	value.Set("claim", res.Claim.ToWire())
	return value
}

// RecoveryConflict records a journaled publication whose Markdown file diverged on disk.
type RecoveryConflict struct {
	JournalID  int64
	ClaimID    string
	RepoKey    string
	TargetPath string
	Reason     string
}

// ToWire serializes RecoveryConflict as an ordered JSON object.
func (conflict RecoveryConflict) ToWire() wire.Value {
	value := wire.NewObject()
	value.Set("journal_id", wire.IntValue(conflict.JournalID))
	value.Set("claim_id", wire.TextValue(conflict.ClaimID))
	value.Set("repo_key", wire.TextValue(conflict.RepoKey))
	value.Set("target_path", wire.TextValue(conflict.TargetPath))
	value.Set("reason", wire.TextValue(conflict.Reason))
	return value
}

// RecoveryReport summarizes the outcome of RecoverPublications.
type RecoveryReport struct {
	Applied   []string
	Conflicts []RecoveryConflict
}

// ToWire serializes RecoveryReport as an ordered JSON object.
func (report RecoveryReport) ToWire() wire.Value {
	conflictItems := make([]wire.Value, 0, len(report.Conflicts))
	for _, conflict := range report.Conflicts {
		conflictItems = append(conflictItems, conflict.ToWire())
	}
	value := wire.NewObject()
	value.Set("applied", wire.TextList(report.Applied))
	value.Set("conflicts", wire.ListValue(conflictItems))
	return value
}

// claimsToWire converts a slice of Claim values to an ordered wire list.
func claimsToWire(claims []Claim) wire.Value {
	items := make([]wire.Value, 0, len(claims))
	for _, claim := range claims {
		items = append(items, claim.ToWire())
	}
	return wire.ListValue(items)
}

// gapsToWire converts a slice of KnowledgeGap values to an ordered wire list.
func gapsToWire(gaps []KnowledgeGap) wire.Value {
	items := make([]wire.Value, 0, len(gaps))
	for _, gap := range gaps {
		items = append(items, gap.ToWire())
	}
	return wire.ListValue(items)
}

// markdownHitsToWire converts a slice of MarkdownHit values to an ordered wire list.
func markdownHitsToWire(hits []MarkdownHit) wire.Value {
	items := make([]wire.Value, 0, len(hits))
	for _, hit := range hits {
		items = append(items, hit.ToWire())
	}
	return wire.ListValue(items)
}

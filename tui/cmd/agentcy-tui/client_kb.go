package main

// KBListRequest lists verified claims and open knowledge gaps for a checkout and its repo group.
type KBListRequest struct {
	Directory    string `json:"directory"`
	Group        string `json:"group,omitempty"`
	Tier         string `json:"tier,omitempty"`
	IncludeStale bool   `json:"include_stale,omitempty"`
}

// KBEvidence cites one verified file span supporting a knowledge base claim.
type KBEvidence struct {
	Repo      string `json:"repo,omitempty"`
	Path      string `json:"path"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Commit    string `json:"commit,omitempty"`
	Excerpt   string `json:"excerpt,omitempty"`
}

// KBClaim holds one verified, pending, published, contested, or stale knowledge base claim.
type KBClaim struct {
	ID            string       `json:"id"`
	Seq           int64        `json:"seq,omitempty"`
	Repo          string       `json:"repo,omitempty"`
	RepoKey       string       `json:"repo_key,omitempty"`
	Group         string       `json:"group,omitempty"`
	Scope         string       `json:"scope"`
	Kind          string       `json:"kind"`
	Tier          string       `json:"tier"`
	Status        string       `json:"status"`
	Claim         string       `json:"claim"`
	Author        string       `json:"author,omitempty"`
	TargetPath    string       `json:"target_path,omitempty"`
	SupersedesID  string       `json:"supersedes,omitempty"`
	ContradictsID string       `json:"contradicts,omitempty"`
	Evidence      []KBEvidence `json:"evidence,omitempty"`
	Created       int64        `json:"created,omitempty"`
	Updated       int64        `json:"updated,omitempty"`
}

// KBGap holds one open cross-repo knowledge gap awaiting a verified finding.
type KBGap struct {
	ID              string `json:"id"`
	Seq             int64  `json:"seq,omitempty"`
	TargetRepo      string `json:"target_repo"`
	TargetRepoKey   string `json:"target_repo_key,omitempty"`
	Group           string `json:"group,omitempty"`
	Scope           string `json:"scope,omitempty"`
	Question        string `json:"question"`
	Status          string `json:"status,omitempty"`
	ResolvedByClaim string `json:"resolved_by_claim_id,omitempty"`
	Requester       string `json:"requester,omitempty"`
	Created         int64  `json:"created,omitempty"`
}

// KBListResult holds the current repository metadata, claims, and open knowledge gaps.
type KBListResult struct {
	Repo    string    `json:"repo,omitempty"`
	RepoKey string    `json:"repo_key,omitempty"`
	Group   string    `json:"group,omitempty"`
	Claims  []KBClaim `json:"claims"`
	Gaps    []KBGap   `json:"gaps"`
}

// KBApproveRequest publishes one claim into its repository's enrolled Markdown note.
type KBApproveRequest struct {
	Directory  string `json:"directory"`
	ClaimID    string `json:"claim_id"`
	TargetPath string `json:"target_path,omitempty"`
}

// KBApproveResult confirms that a claim was approved and published to Markdown.
type KBApproveResult struct {
	ClaimID    string `json:"claim_id"`
	Published  bool   `json:"published,omitempty"`
	Tier       string `json:"tier,omitempty"`
	TargetPath string `json:"target_path,omitempty"`
}

// KBRejectRequest rejects a claim from Markdown publication.
type KBRejectRequest struct {
	Directory string `json:"directory"`
	ClaimID   string `json:"claim_id"`
}

// KBRejectResult confirms that a claim was rejected.
type KBRejectResult struct {
	ClaimID  string `json:"claim_id"`
	Rejected bool   `json:"rejected,omitempty"`
	Tier     string `json:"tier,omitempty"`
}

// RepoGroupRequest sets or clears the cross-repo federation group for a checkout.
type RepoGroupRequest struct {
	Directory string `json:"directory"`
	Group     string `json:"group"`
}

// RepoGroupResult reports the repository's updated federation group.
type RepoGroupResult struct {
	Repo  string `json:"repo,omitempty"`
	Group string `json:"group"`
}

// KBList lists claims and open knowledge gaps for the checkout's repository and group.
func (c *Client) KBList(request KBListRequest) (KBListResult, error) {
	var result KBListResult
	err := c.call("operator_kb_list", request, &result)
	return result, err
}

// KBApprove approves a claim for publication into the repository's enrolled Markdown note.
func (c *Client) KBApprove(request KBApproveRequest) (KBApproveResult, error) {
	var result KBApproveResult
	err := c.call("operator_kb_approve", request, &result)
	return result, err
}

// KBReject rejects a pending claim so it is not published to Markdown.
func (c *Client) KBReject(request KBRejectRequest) (KBRejectResult, error) {
	var result KBRejectResult
	err := c.call("operator_kb_reject", request, &result)
	return result, err
}

// RepoGroup sets or clears the cross-repo federation group for the checkout.
func (c *Client) RepoGroup(request RepoGroupRequest) (RepoGroupResult, error) {
	var result RepoGroupResult
	err := c.call("operator_repo_group", request, &result)
	return result, err
}

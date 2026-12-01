package wire

// OperatorKBList lists knowledge-base claims and open gaps for a checkout or repo group.
type OperatorKBList struct {
	CheckoutHeader
	Group        *string
	Tier         *string
	IncludeStale bool
}

// OperatorKBApprove approves a pending claim for publication into an enrolled Markdown note.
type OperatorKBApprove struct {
	CheckoutHeader
	ClaimID    string
	TargetPath *string
}

// OperatorKBReject rejects a pending claim without modifying Markdown files.
type OperatorKBReject struct {
	CheckoutHeader
	ClaimID string
}

// OperatorRepoGroup assigns a checkout to a federation group, or clears it when empty.
type OperatorRepoGroup struct {
	CheckoutHeader
	Group string
}

// Action returns "operator_kb_list".
func (*OperatorKBList) Action() string { return "operator_kb_list" }

// Action returns "operator_kb_approve".
func (*OperatorKBApprove) Action() string { return "operator_kb_approve" }

// Action returns "operator_kb_reject".
func (*OperatorKBReject) Action() string { return "operator_kb_reject" }

// Action returns "operator_repo_group".
func (*OperatorRepoGroup) Action() string { return "operator_repo_group" }

func (request *OperatorKBList) schema() requestSchema {
	return requestSchema{title: "ListKB", fields: withAction(checkoutFields(&request.CheckoutHeader), request.Action(),
		&optionalTextField{key: "group", target: &request.Group, rule: checkRepoGroup},
		&optionalLiteralField{key: "tier", target: &request.Tier, allowed: KBTiers},
		&boolField{key: "include_stale", target: &request.IncludeStale},
	)}
}

func (request *OperatorKBApprove) schema() requestSchema {
	return requestSchema{title: "ApproveKBClaim", fields: withAction(checkoutFields(&request.CheckoutHeader), request.Action(),
		&textField{key: "claim_id", target: &request.ClaimID, rule: checkKBID},
		&optionalTextField{key: "target_path", target: &request.TargetPath, rule: checkEvidencePath},
	)}
}

func (request *OperatorKBReject) schema() requestSchema {
	return requestSchema{title: "RejectKBClaim", fields: withAction(checkoutFields(&request.CheckoutHeader), request.Action(),
		&textField{key: "claim_id", target: &request.ClaimID, rule: checkKBID},
	)}
}

func (request *OperatorRepoGroup) schema() requestSchema {
	return requestSchema{title: "SetRepoGroup", fields: withAction(checkoutFields(&request.CheckoutHeader), request.Action(),
		&textField{key: "group", target: &request.Group, rule: checkClearableRepoGroup},
	)}
}

// operatorKBRequests maps the additive Go-core knowledge-base operator actions. Kept
// separate from operatorRequests so v1 example-coverage tests remain pinned to v1.
var operatorKBRequests = map[string]func() OperatorRequest{
	"operator_kb_list":    func() OperatorRequest { return &OperatorKBList{} },
	"operator_kb_approve": func() OperatorRequest { return &OperatorKBApprove{} },
	"operator_kb_reject":  func() OperatorRequest { return &OperatorKBReject{} },
	"operator_repo_group": func() OperatorRequest { return &OperatorRepoGroup{} },
}

// lookupOperatorRequest resolves either a v1 or additive KB operator action.
func lookupOperatorRequest(action string) (func() OperatorRequest, bool) {
	if newRequest, known := operatorRequests[action]; known {
		return newRequest, true
	}
	newRequest, known := operatorKBRequests[action]
	return newRequest, known
}

package requests

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

var (
	ErrMemberRequestsOff = errors.New("Requests are turned off for household accounts right now. Ask the owner if you would like something added.")
	ErrNotOnAllowlist    = errors.New("this title is not on your approved allowlist")
	ErrGloballyBlocked   = errors.New("this title is on the global blacklist and cannot be requested")
	ErrBlockCheckFailed  = errors.New("could not verify the global blacklist; request refused, try again")
	ErrOptionsUnreadable = errors.New("could not read the household request options; request refused, try again")
)

// PolicyError is a request refused by an owner-configured scope rule.
type PolicyError struct{ Err error }

func (e *PolicyError) Error() string { return e.Err.Error() }
func (e *PolicyError) Unwrap() error { return e.Err }

// Requester is the account a request is submitted for, as every interface sees it.
type Requester struct {
	UserID      int64
	Username    string
	Role        string // owner | member | kid
	IsOwner     bool   // active owner privilege, not just the owner role
	AutoApprove bool   // per-account auto-approve switch
	WeeklyQuota int
	QuotaPeriod string // daily | weekly
}

// Gates are the household checks that live outside this package. A nil MemberRequestsEnabled or
// GlobalBlock skips that check; a nil KidAllowlist refuses every kid request.
type Gates struct {
	MemberRequestsEnabled func(ctx context.Context) bool
	KidAllowlist          func(ctx context.Context, kidUserID int64) map[string]bool
	GlobalBlock           func(ctx context.Context, tmdbID int64, title, mediaType string) (bool, error)
}

// SubmissionDecision is the policy outcome for one request.
type SubmissionDecision struct {
	MediaType         string `json:"media_type"`
	AutoApprove       bool   `json:"auto_approve"`
	ProfileID         string `json:"profile_id"`
	ProfileOverridden bool   `json:"-"`
	MatchedRuleName   string `json:"matched_rule_name,omitempty"`
	WeeklyQuota       int    `json:"weekly_quota"`
	QuotaPeriod       string `json:"quota_period"`
}

// SubmitResult is what a submission produced.
type SubmitResult struct {
	Request      MediaRequest
	Decision     SubmissionDecision
	AutoApproved bool
}

func normalizeMediaType(mt string) string {
	if strings.ToLower(strings.TrimSpace(mt)) == "tv" {
		return "tv"
	}
	return "movie"
}

func normalizeQuotaPeriod(p string) string {
	if strings.EqualFold(strings.TrimSpace(p), "daily") {
		return "daily"
	}
	return "weekly"
}

// EvaluateRequestSubmission decides approval, profile and quota for a request from who.
// Owners always auto-approve and have no quota; kids never auto-approve.
func EvaluateRequestSubmission(opts Options, who Requester, mediaType string) SubmissionDecision {
	mt := normalizeMediaType(mediaType)
	ov := EvaluateOverrides(opts, who.Role, who.IsOwner, who.AutoApprove, mt)
	dec := SubmissionDecision{
		MediaType:         mt,
		AutoApprove:       ov.AutoApprove,
		ProfileID:         ov.ProfileID,
		ProfileOverridden: ov.ProfileOverridden,
		MatchedRuleName:   ov.MatchedRuleName,
		QuotaPeriod:       normalizeQuotaPeriod(who.QuotaPeriod),
	}
	if !who.IsOwner && who.WeeklyQuota > 0 {
		dec.WeeklyQuota = who.WeeklyQuota
	}
	return dec
}

// checkGates applies the member switch, kid allowlist and global blacklist, failing closed.
func checkGates(ctx context.Context, g Gates, who Requester, mt string, tmdbID int64, title string) error {
	if !who.IsOwner && g.MemberRequestsEnabled != nil && !g.MemberRequestsEnabled(ctx) {
		return ErrMemberRequestsOff
	}
	if strings.EqualFold(strings.TrimSpace(who.Role), "kid") {
		if g.KidAllowlist == nil || tmdbID <= 0 || !g.KidAllowlist(ctx, who.UserID)[fmt.Sprintf("%s:%d", mt, tmdbID)] {
			return ErrNotOnAllowlist
		}
	}
	if g.GlobalBlock != nil {
		blocked, err := g.GlobalBlock(ctx, tmdbID, title, mt)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrBlockCheckFailed, err)
		}
		if blocked {
			return ErrGloballyBlocked
		}
	}
	return nil
}

// SubmitWorkflow is the one path every interface uses to create a request: household gates, TV scope
// rules, duplicate and quota checks, then the auto-approval decision with its target profile.
func (s *Service) SubmitWorkflow(ctx context.Context, who Requester, in CreateInput, gates Gates) (SubmitResult, error) {
	mt := normalizeMediaType(in.MediaType)
	if err := checkGates(ctx, gates, who, mt, in.TMDBID, in.Title); err != nil {
		return SubmitResult{}, err
	}
	// Resolve the canonical title: searches need the name releases use, not a translated one, and a
	// member's spoofed title must not bypass the global blacklist or be auto-approved.
	lookupFailed := false
	if in.TMDBID > 0 && s.LookupTitle != nil {
		lookedTitle, lookedYear, ok, err := s.LookupTitle(ctx, mt, in.TMDBID)
		lookedTitle = strings.TrimSpace(lookedTitle)
		if err != nil || !ok || lookedTitle == "" {
			lookupFailed = true
		} else {
			in.Title = lookedTitle
			if lookedYear > 0 {
				in.Year = lookedYear
			}
			if err := checkGates(ctx, gates, who, mt, in.TMDBID, in.Title); err != nil {
				return SubmitResult{}, err
			}
		}
	}
	opts, err := s.Options(ctx)
	if err != nil {
		return SubmitResult{}, fmt.Errorf("%w: %v", ErrOptionsUnreadable, err)
	}
	targets, err := NormalizeTargets(mt, in.Targets)
	if err != nil {
		return SubmitResult{}, err
	}
	if err := ValidateTargetsAgainstOptions(opts, who.IsOwner, mt, targets); err != nil {
		return SubmitResult{}, &PolicyError{Err: err}
	}
	dec := EvaluateRequestSubmission(opts, who, mt)
	// Require owner review whenever a non-owner submits a manual title without a TMDB ID,
	// or when the submitted TMDB ID could not be verified.
	if !who.IsOwner && (in.TMDBID <= 0 || lookupFailed) {
		dec.AutoApprove = false
	}
	in.MediaType = mt
	in.Targets = targets
	in.UserID = who.UserID
	in.WeeklyQuota = dec.WeeklyQuota
	in.QuotaPeriod = dec.QuotaPeriod
	created, err := s.Create(ctx, who.Username, in)
	if err != nil {
		return SubmitResult{}, err
	}
	// Requests may have been switched off while this one was stored: leave it for the owner.
	if dec.AutoApprove && !who.IsOwner && gates.MemberRequestsEnabled != nil && !gates.MemberRequestsEnabled(ctx) {
		dec.AutoApprove = false
	}
	return s.applyDecision(ctx, opts, dec, created), nil
}

// ApplySubmissionDecision runs the approval step of SubmitWorkflow for a request that was
// already created through Create.
func (s *Service) ApplySubmissionDecision(ctx context.Context, who Requester, created MediaRequest) (SubmitResult, error) {
	opts, err := s.Options(ctx)
	if err != nil {
		return SubmitResult{Request: created}, fmt.Errorf("%w: %v", ErrOptionsUnreadable, err)
	}
	return s.applyDecision(ctx, opts, EvaluateRequestSubmission(opts, who, created.MediaType), created), nil
}

func (s *Service) applyDecision(ctx context.Context, opts Options, dec SubmissionDecision, created MediaRequest) SubmitResult {
	res := SubmitResult{Request: created, Decision: dec}
	if !dec.AutoApprove {
		return res
	}
	approveOpts := opts
	if dec.ProfileID != "" {
		approveOpts.DefaultMovieProfile = dec.ProfileID
	}
	if dec.ProfileOverridden && dec.ProfileID != "" {
		approveOpts.OverrideProfile = dec.ProfileID
	}
	approved, err := s.ApproveWith(ctx, created.ID, approveOpts)
	if err != nil {
		slog.Warn("request auto-approve failed; it stays pending", "request_id", created.ID, "error", err)
		return res
	}
	res.Request = approved
	res.AutoApproved = approved.Status == "approved"
	return res
}

package domain

import (
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/shared/brancherr"
)

const (
	MaxSelectorKeys                    = 16
	MaxPolicyNameLen                   = 128
	DefaultMaxConsecutiveDriftFailures = 3
	DefaultDriftSweepInterval          = 30 * time.Second
	DefaultDriftRetryBackoff           = 5 * time.Second
)

var (
	ErrPolicyNotFound     = errors.New("rollout policy not found")
	ErrPolicyNameConflict = errors.New("rollout policy name already exists")
	ErrPolicyConflict     = errors.New("multiple enabled policies match agent with conflicting revisions")
)

// BRANCH[G07-P01-PolicyPriorityAndMergeEngine] rejects numeric priority ordering or multi-policy YAML merge.
func ErrPolicyPriorityAndMerge() error {
	return brancherr.NewDeferred(
		"POLICY_PRIORITY_MERGE_DEFERRED",
		"BRANCH[G07-P01-PolicyPriorityAndMergeEngine]",
		"policy priority weights and YAML merge engine are deferred; conflicting policies fail safe to CONFLICT",
	)
}

// BRANCH[G07-P01-ComplexCELSelector] rejects CEL expression selectors in favor of exact-match key-value selectors.
func ErrComplexCELSelector() error {
	return brancherr.NewDeferred(
		"COMPLEX_CEL_SELECTOR_DEFERRED",
		"BRANCH[G07-P01-ComplexCELSelector]",
		"CEL policy selectors are deferred; supply an exact-match key-value selector",
	)
}

// BRANCH[G07-P02-CustomRemediationScripts] rejects arbitrary remediation scripts during drift recovery.
func ErrCustomRemediationScripts() error {
	return brancherr.NewDeferred(
		"CUSTOM_REMEDIATION_SCRIPTS_DEFERRED",
		"BRANCH[G07-P02-CustomRemediationScripts]",
		"custom remediation scripts are deferred; drift recovery uses native OpAMP RemoteConfig",
	)
}

// Policy maps exact-match Agent selector labels (os/env/host_tags) to one validated Configuration Revision.
type Policy struct {
	PolicyID          string
	Name              string
	Selector          map[string]string
	DesiredRevisionID string
	Enabled           bool
	CreatedBy         string
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// AgentLabels carries normalized selector attributes for exact-match Policy matching.
type AgentLabels struct {
	AgentID  string
	OS       string
	Env      string
	HostTags map[string]string
}

// Matches returns true iff every exact-match selector pair matches the Agent's labels.
func (p Policy) Matches(labels AgentLabels) bool {
	if !p.Enabled || len(p.Selector) == 0 {
		return false
	}
	for k, expected := range p.Selector {
		var actual string
		switch k {
		case "os":
			actual = labels.OS
		case "env":
			actual = labels.Env
		default:
			actual = labels.HostTags[k]
		}
		if actual == "" || actual != expected {
			return false
		}
	}
	return true
}

// ValidateSelector validates exact-match selector constraints (1..16 keys, non-empty ASCII keys & values).
func ValidateSelector(selector map[string]string) (map[string]string, error) {
	if len(selector) == 0 || len(selector) > MaxSelectorKeys {
		return nil, fmt.Errorf("%w: selector must contain 1..%d exact-match pairs", ErrInvalidRequest, MaxSelectorKeys)
	}
	cleaned := make(map[string]string, len(selector))
	for rawK, rawV := range selector {
		k := strings.TrimSpace(rawK)
		v := strings.TrimSpace(rawV)
		if k == "" || v == "" || len(k) > 64 || len(v) > 256 {
			return nil, fmt.Errorf("%w: invalid selector entry %q=%q", ErrInvalidRequest, rawK, rawV)
		}
		cleaned[k] = v
	}
	return cleaned, nil
}

// NewPolicy validates inputs and constructs a new Policy entity.
func NewPolicy(policyID, name string, selector map[string]string, desiredRevisionID string, enabled bool, actorID string, now time.Time) (Policy, error) {
	if !IsValidUUID(policyID) {
		return Policy{}, fmt.Errorf("%w: policy_id must be a canonical lowercase UUID", ErrInvalidRequest)
	}
	trimmedName := strings.TrimSpace(name)
	if trimmedName == "" || len(trimmedName) > MaxPolicyNameLen {
		return Policy{}, fmt.Errorf("%w: policy name must be 1..%d characters", ErrInvalidRequest, MaxPolicyNameLen)
	}
	cleanSelector, err := ValidateSelector(selector)
	if err != nil {
		return Policy{}, err
	}
	if !IsValidUUID(desiredRevisionID) {
		return Policy{}, fmt.Errorf("%w: desired_revision_id must be a canonical lowercase UUID", ErrInvalidRequest)
	}
	if err := ValidateActorID(actorID); err != nil {
		return Policy{}, err
	}
	ts := now.UTC()
	return Policy{
		PolicyID:          policyID,
		Name:              trimmedName,
		Selector:          cleanSelector,
		DesiredRevisionID: desiredRevisionID,
		Enabled:           enabled,
		CreatedBy:         actorID,
		CreatedAt:         ts,
		UpdatedAt:         ts,
	}, nil
}

// Clone returns a copy of Policy with an isolated Selector map.
func (p Policy) Clone() Policy {
	p.Selector = maps.Clone(p.Selector)
	return p
}

// PolicyEvaluationKind classifies how enabled policies resolve for one Agent.
type PolicyEvaluationKind string

const (
	PolicyEvalNone     PolicyEvaluationKind = "NONE"
	PolicyEvalMatched  PolicyEvaluationKind = "MATCHED"
	PolicyEvalConflict PolicyEvaluationKind = "CONFLICT"
)

// PolicyEvaluation summarizes all matching enabled Policies for a single Agent.
type PolicyEvaluation struct {
	Kind            PolicyEvaluationKind
	WinningPolicyID string
	RevisionID      string
	MatchedPolicies []Policy
	DistinctRevs    []string
}

// EvaluateAgentPolicies evaluates all enabled Policies against one Agent.
// Two or more matching policies with distinct DesiredRevisionIDs fail safe to CONFLICT.
func EvaluateAgentPolicies(labels AgentLabels, policies []Policy) PolicyEvaluation {
	var matched []Policy
	revSet := make(map[string]struct{})
	for _, p := range policies {
		if p.Matches(labels) {
			matched = append(matched, p)
			revSet[p.DesiredRevisionID] = struct{}{}
		}
	}
	if len(matched) == 0 {
		return PolicyEvaluation{Kind: PolicyEvalNone}
	}
	sort.Slice(matched, func(i, j int) bool {
		return matched[i].PolicyID < matched[j].PolicyID
	})
	revs := make([]string, 0, len(revSet))
	for r := range revSet {
		revs = append(revs, r)
	}
	sort.Strings(revs)
	if len(revs) > 1 {
		return PolicyEvaluation{
			Kind:            PolicyEvalConflict,
			MatchedPolicies: matched,
			DistinctRevs:    revs,
		}
	}
	return PolicyEvaluation{
		Kind:            PolicyEvalMatched,
		WinningPolicyID: matched[0].PolicyID,
		RevisionID:      revs[0],
		MatchedPolicies: matched,
		DistinctRevs:    revs,
	}
}

// NewUUIDv4 generates a canonical lowercase UUID v4 using crypto/rand.
func NewUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate uuid: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

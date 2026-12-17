package port

import "context"

// PerAgentDesiredPackage describes a targeted per-agent upgrade directive returned on GET /v1/agents/self/desired-package.
type PerAgentDesiredPackage struct {
	OperationID string
	PackageName string
	Version     string
	DownloadURL string
	SHA256      string
	SizeBytes   int64
}

// PerAgentDesiredPackageReader resolves active per-agent binary upgrade targets before falling back to static catalog config.
type PerAgentDesiredPackageReader interface {
	GetActiveDesiredPackage(ctx context.Context, agentID string) (PerAgentDesiredPackage, bool, error)
}

// AgentPackageStatusReport captures a Mode B agent upgrade phase update sent to POST /v1/agents/self/package-status.
type AgentPackageStatusReport struct {
	AgentID         string
	OperationID     string
	PackageName     string
	Status          string
	AgentHasVersion string
	AgentHasHash    string
	ErrorMessage    string
	RolledBack      bool
}

// PackageStatusRecorder reconciles agent-reported upgrade phases into Operations tracking.
type PackageStatusRecorder interface {
	RecordPackageStatus(ctx context.Context, report AgentPackageStatusReport) error
}

package usecase

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
)

// ReportPackageStatusUseCase records Mode B agent upgrade phase updates into FleetOperation and AgentDesiredPackage.
type ReportPackageStatusUseCase struct {
	Store   port.RestartOperationStore
	Desired port.AgentDesiredPackageStore
	Audit   port.AuditEmitter
	Now     func() time.Time
}

// Execute validates and applies an agent's reported package status to the matching pending upgrade operation.
func (uc ReportPackageStatusUseCase) Execute(ctx context.Context, report domain.PackageStatusReport) error {
	if ctx == nil {
		return fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.Store == nil {
		return fmt.Errorf("%w: restart store unavailable", domain.ErrPreviewUnavailable)
	}
	if !domain.IsValidUUID(strings.TrimSpace(report.AgentID)) {
		return fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	if !domain.IsValidUUID(strings.TrimSpace(report.OperationID)) {
		return fmt.Errorf("%w: operation_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	pkgName := strings.TrimSpace(report.PackageName)
	if pkgName != "" && pkgName != domain.CollectorPackageName {
		return domain.ErrUnsupportedUpgradePackage
	}
	parsedStatus, err := domain.ParsePackageStatus(string(report.Status))
	if err != nil {
		return err
	}
	report.Status = parsedStatus

	op, err := uc.Store.GetByID(ctx, strings.TrimSpace(report.OperationID))
	if err != nil {
		return err
	}
	if op.AgentID != strings.TrimSpace(report.AgentID) {
		return fmt.Errorf("%w: operation belongs to another agent", domain.ErrInvalidRequest)
	}
	if op.EffectiveType() != domain.OperationTypeBinaryUpgrade || op.Status != domain.RestartStatusPending {
		return nil
	}

	now := time.Now().UTC()
	if uc.Now != nil {
		now = uc.Now().UTC()
	}
	if op.ApplyPackageStatus(report, now) {
		if err := uc.Store.UpdateVerification(ctx, op); err != nil {
			return err
		}
		if op.Status == domain.RestartStatusFailed {
			reconcileTerminalUpgrade(ctx, uc.Desired, uc.Audit, op, now)
		}
	}
	return nil
}

func reconcileTerminalUpgrade(
	ctx context.Context,
	desired port.AgentDesiredPackageStore,
	audit port.AuditEmitter,
	op domain.RestartOperation,
	now time.Time,
) {
	if op.EffectiveType() != domain.OperationTypeBinaryUpgrade {
		return
	}
	if desired != nil {
		state := domain.DesiredPackageStateCompleted
		if op.Status == domain.RestartStatusFailed {
			state = domain.DesiredPackageStateFailed
		}
		_ = desired.MarkTerminal(ctx, op.AgentID, op.OperationID, state, now)
	}
	if audit == nil {
		return
	}
	action := "fleet.binary_upgrade.completed"
	meta := map[string]string{
		"operation_id":   op.OperationID,
		"package_name":   op.PackageName,
		"target_version": op.TargetVersion,
		"new_version":    op.NewVersion,
	}
	if op.Status == domain.RestartStatusFailed {
		action = "fleet.binary_upgrade.failed"
		meta["rolled_back"] = fmt.Sprintf("%t", op.RolledBack)
		meta["last_error"] = op.LastError
	}
	audit(ctx, action, "agent", op.AgentID, meta)
}

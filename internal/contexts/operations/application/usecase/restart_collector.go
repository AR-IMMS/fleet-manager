package usecase

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/port"
	"github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
)

// RestartCollectorRequest commands an authenticated native OpAMP Collector restart.
type RestartCollectorRequest struct {
	AgentID        string
	IdempotencyKey string
	HostReboot     bool
	UpgradeBinary  bool
	TargetVersion  string
	ActorID        string
}

// RestartCollectorUseCase dispatches native OpAMP CommandType_Restart or Mode B binary upgrades.
type RestartCollectorUseCase struct {
	Control       port.AgentControlClient
	Store         port.RestartOperationStore
	Releases      port.PackageReleaseStore
	Desired       port.AgentDesiredPackageStore
	Presigner     port.ArtifactPresigner
	Audit         port.AuditEmitter
	OnUpdated     func(ctx context.Context, op domain.RestartOperation)
	Cooldown      time.Duration
	VerifyTimeout time.Duration
	Now           func() time.Time
}

// Execute validates guards, checks idempotency/cooldown, persists PENDING, and dispatches restart or upgrade.
func (uc RestartCollectorUseCase) Execute(ctx context.Context, req RestartCollectorRequest) (domain.RestartOperation, error) {
	if ctx == nil {
		return domain.RestartOperation{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if req.HostReboot {
		return domain.RestartOperation{}, domain.ErrHostOSReboot()
	}
	targetVersion := strings.TrimSpace(req.TargetVersion)
	isUpgrade := req.UpgradeBinary || targetVersion != ""
	if isUpgrade {
		if !req.UpgradeBinary {
			return domain.RestartOperation{}, fmt.Errorf("%w: target_version requires upgrade_binary=true", domain.ErrInvalidRequest)
		}
		if targetVersion == "" || len(targetVersion) > 64 || strings.ContainsAny(targetVersion, `/\`) {
			return domain.RestartOperation{}, fmt.Errorf("%w: target_version must be 1..64 characters without slashes", domain.ErrInvalidRequest)
		}
	}
	if uc.Control == nil || uc.Store == nil {
		return domain.RestartOperation{}, fmt.Errorf("%w: restart dependencies unavailable", domain.ErrPreviewUnavailable)
	}
	if err := domain.ValidateActorID(req.ActorID); err != nil {
		return domain.RestartOperation{}, err
	}
	if !domain.IsValidUUID(req.AgentID) {
		return domain.RestartOperation{}, fmt.Errorf("%w: agent_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}
	idemKey := strings.TrimSpace(req.IdempotencyKey)
	if idemKey == "" || len(idemKey) > 128 {
		return domain.RestartOperation{}, fmt.Errorf("%w: Idempotency-Key (1..128 chars) is required", domain.ErrInvalidRequest)
	}

	existing, found, err := uc.Store.GetByIdempotencyKey(ctx, idemKey)
	if err != nil {
		return domain.RestartOperation{}, err
	}
	if found {
		if existing.AgentID != req.AgentID {
			return domain.RestartOperation{}, fmt.Errorf("%w: idempotency key already bound to another agent", domain.ErrIdempotencyConflict)
		}
		return existing, nil
	}

	now := uc.now()
	cooldown := uc.Cooldown
	if cooldown <= 0 {
		if isUpgrade {
			cooldown = domain.DefaultUpgradeCooldown
		} else {
			cooldown = domain.DefaultRestartCooldown
		}
	}
	latest, hasLatest, err := uc.Store.LatestForAgent(ctx, req.AgentID)
	if err != nil {
		return domain.RestartOperation{}, err
	}
	if hasLatest && !latest.RequestedAt.IsZero() {
		elapsed := now.Sub(latest.RequestedAt)
		if elapsed < cooldown {
			return domain.RestartOperation{}, domain.ErrRestartCooldownBranch(cooldown - elapsed)
		}
	}

	snap, live := uc.Control.LiveHealth(req.AgentID)
	if !live {
		return domain.RestartOperation{}, domain.ErrAgentOffline
	}
	if isUpgrade {
		return uc.executeBinaryUpgrade(ctx, req, targetVersion, idemKey, snap, now)
	}
	if !snap.RestartSupported {
		return domain.RestartOperation{}, domain.ErrRestartUnsupported
	}

	verifyTimeout := uc.VerifyTimeout
	if verifyTimeout <= 0 {
		verifyTimeout = domain.DefaultRestartVerifyTimeout
	}
	opID, err := domain.NewSnapshotID()
	if err != nil {
		return domain.RestartOperation{}, err
	}
	op := domain.RestartOperation{
		OperationID:               opID,
		OperationType:             domain.OperationTypeCollectorRestart,
		AgentID:                   req.AgentID,
		IdempotencyKey:            idemKey,
		ActorID:                   strings.TrimSpace(req.ActorID),
		Status:                    domain.RestartStatusPending,
		PreviousStartTimeUnixNano: snap.StartTimeUnixNano,
		RequestedAt:               now,
		VerifyDeadline:            now.Add(verifyTimeout),
	}

	if err := uc.Store.CreatePending(ctx, op); err != nil {
		if errors.Is(err, domain.ErrIdempotencyConflict) {
			replay, replayFound, replayErr := uc.Store.GetByIdempotencyKey(ctx, idemKey)
			if replayErr == nil && replayFound && replay.AgentID == req.AgentID {
				return replay, nil
			}
		}
		return domain.RestartOperation{}, err
	}

	prevStart, sendErr := uc.Control.SendRestartCommand(ctx, req.AgentID)
	if sendErr != nil {
		op.Status = domain.RestartStatusFailed
		op.LastError = domain.RedactText(sendErr.Error())
		_ = uc.Store.UpdateVerification(ctx, op)
		return domain.RestartOperation{}, sendErr
	}
	if prevStart != 0 && op.PreviousStartTimeUnixNano == 0 {
		op.PreviousStartTimeUnixNano = prevStart
		_ = uc.Store.UpdateVerification(ctx, op)
	}
	return op, nil
}

func (uc RestartCollectorUseCase) executeBinaryUpgrade(
	ctx context.Context,
	req RestartCollectorRequest,
	targetVersion, idemKey string,
	snap port.AgentLiveHealth,
	now time.Time,
) (domain.RestartOperation, error) {
	if uc.Releases == nil || uc.Desired == nil {
		return domain.RestartOperation{}, fmt.Errorf("%w: binary upgrade stores unavailable", domain.ErrPreviewUnavailable)
	}
	osName := strings.ToLower(strings.TrimSpace(snap.OS))
	arch := strings.ToLower(strings.TrimSpace(snap.Architecture))
	if osName == "" || arch == "" {
		return domain.RestartOperation{}, fmt.Errorf("%w: agent runtime os/arch unavailable for upgrade resolution", domain.ErrInvalidRequest)
	}
	rel, err := uc.Releases.Resolve(ctx, domain.CollectorPackageName, targetVersion, osName, arch)
	if err != nil {
		return domain.RestartOperation{}, err
	}
	downloadURL := rel.DownloadURL
	if rel.ObjectKey != "" && uc.Presigner != nil {
		signed, signErr := uc.Presigner.PresignGetObject(rel.ObjectKey, now)
		if signErr != nil {
			return domain.RestartOperation{}, fmt.Errorf("%w: presign artifact download: %v", domain.ErrPreviewUnavailable, signErr)
		}
		downloadURL = signed
	}
	if strings.TrimSpace(downloadURL) == "" {
		return domain.RestartOperation{}, fmt.Errorf("%w: package release has no download_url or object_key presigner", domain.ErrPreviewUnavailable)
	}

	verifyTimeout := uc.VerifyTimeout
	if verifyTimeout <= 0 {
		verifyTimeout = domain.DefaultUpgradeVerifyTimeout
	}
	opID, err := domain.NewSnapshotID()
	if err != nil {
		return domain.RestartOperation{}, err
	}
	op := domain.RestartOperation{
		OperationID:               opID,
		OperationType:             domain.OperationTypeBinaryUpgrade,
		AgentID:                   req.AgentID,
		IdempotencyKey:            idemKey,
		ActorID:                   strings.TrimSpace(req.ActorID),
		Status:                    domain.RestartStatusPending,
		PreviousStartTimeUnixNano: snap.StartTimeUnixNano,
		RequestedAt:               now,
		VerifyDeadline:            now.Add(verifyTimeout),
		PackageName:               domain.CollectorPackageName,
		PreviousVersion:           strings.TrimSpace(snap.ServiceVersion),
		TargetVersion:             rel.Version,
		TargetSHA256:              rel.SHA256,
		PackageStatus:             domain.PackageStatusInstallPending,
	}
	if err := uc.Store.CreatePending(ctx, op); err != nil {
		if errors.Is(err, domain.ErrIdempotencyConflict) {
			replay, replayFound, replayErr := uc.Store.GetByIdempotencyKey(ctx, idemKey)
			if replayErr == nil && replayFound && replay.AgentID == req.AgentID {
				return replay, nil
			}
		}
		return domain.RestartOperation{}, err
	}
	if err := uc.Desired.UpsertActive(ctx, domain.AgentDesiredPackage{
		AgentID:     req.AgentID,
		OperationID: op.OperationID,
		PackageName: domain.CollectorPackageName,
		Version:     rel.Version,
		DownloadURL: downloadURL,
		SHA256:      rel.SHA256,
		SizeBytes:   rel.SizeBytes,
		State:       domain.DesiredPackageStateActive,
		UpdatedAt:   now,
	}); err != nil {
		op.Status = domain.RestartStatusFailed
		op.PackageStatus = domain.PackageStatusInstallFailed
		op.LastError = domain.RedactText(err.Error())
		_ = uc.Store.UpdateVerification(ctx, op)
		if uc.OnUpdated != nil {
			uc.OnUpdated(ctx, op)
		}
		return domain.RestartOperation{}, err
	}
	if uc.OnUpdated != nil {
		uc.OnUpdated(ctx, op)
	}
	if uc.Audit != nil {
		uc.Audit(ctx, "fleet.binary_upgrade.requested", "agent", req.AgentID, map[string]string{
			"operation_id":   op.OperationID,
			"package_name":   op.PackageName,
			"target_version": op.TargetVersion,
			"actor_id":       op.ActorID,
		})
	}
	return op, nil
}

func (uc RestartCollectorUseCase) now() time.Time {
	if uc.Now != nil {
		return uc.Now().UTC()
	}
	return time.Now().UTC()
}

// GetRestartOperationUseCase polls restart operation status and reconciles against live OpAMP Health if pending.
type GetRestartOperationUseCase struct {
	Control   port.AgentControlClient
	Store     port.RestartOperationStore
	Desired   port.AgentDesiredPackageStore
	Audit     port.AuditEmitter
	OnUpdated func(ctx context.Context, op domain.RestartOperation)
	Now       func() time.Time
}

// Execute fetches a restart operation and verifies pending transitions against live OpAMP Health.
func (uc GetRestartOperationUseCase) Execute(ctx context.Context, operationID string) (domain.RestartOperation, error) {
	if ctx == nil {
		return domain.RestartOperation{}, fmt.Errorf("%w: context is required", domain.ErrInvalidRequest)
	}
	if uc.Store == nil {
		return domain.RestartOperation{}, fmt.Errorf("%w: restart store unavailable", domain.ErrPreviewUnavailable)
	}
	if !domain.IsValidUUID(strings.TrimSpace(operationID)) {
		return domain.RestartOperation{}, fmt.Errorf("%w: operation_id must be a canonical lowercase UUID", domain.ErrInvalidRequest)
	}

	op, err := uc.Store.GetByID(ctx, strings.TrimSpace(operationID))
	if err != nil {
		return domain.RestartOperation{}, err
	}
	if op.Status != domain.RestartStatusPending {
		return op, nil
	}

	nowFn := uc.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	now := nowFn().UTC()

	var reportedStart uint64
	var healthy bool
	var observedVersion string
	if uc.Control != nil {
		if snap, live := uc.Control.LiveHealth(op.AgentID); live {
			reportedStart = snap.StartTimeUnixNano
			healthy = snap.Healthy
			observedVersion = snap.ServiceVersion
		}
	}
	if op.EvaluateUpgradeHealth(healthy, reportedStart, observedVersion, now) {
		_ = uc.Store.UpdateVerification(ctx, op)
		reconcileTerminalUpgrade(ctx, uc.Desired, uc.Audit, op, now)
		if uc.OnUpdated != nil {
			uc.OnUpdated(ctx, op)
		}
	}
	return op, nil
}

// RestartHealthReconciler advances pending RestartOperations from incoming OpAMP Health notifications.
type RestartHealthReconciler struct {
	Store     port.RestartOperationStore
	Desired   port.AgentDesiredPackageStore
	Audit     port.AuditEmitter
	OnUpdated func(ctx context.Context, op domain.RestartOperation)
	Now       func() time.Time
}

// OnHealthReported advances matching PENDING restart operations when healthy post-restart StartTimeUnixNano appears.
func (r RestartHealthReconciler) OnHealthReported(ctx context.Context, agentID string, healthy bool, startTimeUnixNano uint64, reportedAt time.Time) error {
	return r.OnHealthReportedWithVersion(ctx, agentID, healthy, startTimeUnixNano, "", reportedAt)
}

// OnHealthReportedWithVersion advances matching PENDING restart or upgrade operations.
func (r RestartHealthReconciler) OnHealthReportedWithVersion(ctx context.Context, agentID string, healthy bool, startTimeUnixNano uint64, serviceVersion string, reportedAt time.Time) error {
	if r.Store == nil || strings.TrimSpace(agentID) == "" {
		return nil
	}
	pending, err := r.Store.FindPendingByAgent(ctx, agentID)
	if err != nil || len(pending) == 0 {
		return err
	}
	obsAt := reportedAt.UTC()
	if obsAt.IsZero() {
		if r.Now != nil {
			obsAt = r.Now().UTC()
		} else {
			obsAt = time.Now().UTC()
		}
	}
	for _, op := range pending {
		if op.EvaluateUpgradeHealth(healthy, startTimeUnixNano, serviceVersion, obsAt) {
			if err := r.Store.UpdateVerification(ctx, op); err != nil {
				return err
			}
			reconcileTerminalUpgrade(ctx, r.Desired, r.Audit, op, obsAt)
			if r.OnUpdated != nil {
				r.OnUpdated(ctx, op)
			}
		}
	}
	return nil
}

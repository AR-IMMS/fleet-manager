package app

import (
	"context"

	identityport "github.com/AR-IMMS/fleet-manager/internal/contexts/identity/application/port"
	opsport "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/port"
	opsusecase "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/application/usecase"
	opsdomain "github.com/AR-IMMS/fleet-manager/internal/contexts/operations/domain"
)

type desiredPackageBridge struct {
	store opsport.AgentDesiredPackageStore
}

func (b desiredPackageBridge) GetActiveDesiredPackage(ctx context.Context, agentID string) (identityport.PerAgentDesiredPackage, bool, error) {
	if b.store == nil {
		return identityport.PerAgentDesiredPackage{}, false, nil
	}
	pkg, found, err := b.store.GetActive(ctx, agentID)
	if err != nil || !found {
		return identityport.PerAgentDesiredPackage{}, false, err
	}
	return identityport.PerAgentDesiredPackage{
		OperationID: pkg.OperationID,
		PackageName: pkg.PackageName,
		Version:     pkg.Version,
		DownloadURL: pkg.DownloadURL,
		SHA256:      pkg.SHA256,
		SizeBytes:   pkg.SizeBytes,
	}, true, nil
}

type packageStatusBridge struct {
	uc opsusecase.ReportPackageStatusUseCase
}

func (b packageStatusBridge) RecordPackageStatus(ctx context.Context, report identityport.AgentPackageStatusReport) error {
	return b.uc.Execute(ctx, opsdomain.PackageStatusReport{
		AgentID:         report.AgentID,
		OperationID:     report.OperationID,
		PackageName:     report.PackageName,
		Status:          opsdomain.PackageStatus(report.Status),
		AgentHasVersion: report.AgentHasVersion,
		AgentHasHash:    report.AgentHasHash,
		ErrorMessage:    report.ErrorMessage,
		RolledBack:      report.RolledBack,
	})
}

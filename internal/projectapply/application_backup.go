package projectapply

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"time"

	"loom.local/loom/internal/backupcoverage"
	"loom.local/loom/internal/config"
	"loom.local/loom/internal/maintenance"
	pc "loom.local/loom/internal/projectcontracts"
	sr "loom.local/loom/internal/serviceregistry"
)

type applicationBackupReading struct {
	data     map[string]sr.ApplicationDataRequest
	hostname string
	manifest []byte
}

func applicationBackupReadings(analysis pc.Analysis) map[pc.ResourceKey]applicationBackupReading {
	readings := make(map[pc.ResourceKey]applicationBackupReading)
	for resourceKey, resource := range analysis.Loaded.Declaration.Resources {
		app := resource.Application
		if app == nil {
			continue
		}
		reading := applicationBackupReading{data: map[string]sr.ApplicationDataRequest{}}
		for key, value := range app.Data {
			if value.Backup == "cloud_history" {
				binding := value.BindingRef
				if app.Source != nil && binding == "" {
					binding = "application." + string(resourceKey) + "." + string(key)
				}
				reading.data[string(key)] = sr.ApplicationDataRequest{BindingRef: binding, Backup: value.Backup}
			}
		}
		if len(reading.data) == 0 {
			continue
		}
		if app.Endpoint != nil && app.Endpoint.Exposure == pc.ApplicationPublicHTTPS {
			reading.hostname = app.Endpoint.Hostname
			for _, source := range analysis.Plan.Declaration.Sources {
				if source.Ref == app.Manifest {
					reading.manifest = source.Raw
					break
				}
			}
		}
		readings[resourceKey] = reading
	}
	return readings
}

// Protection for a retained installation comes from a read of its existing
// allocation and maintenance receipts. It is independent of plans and builds.
func (r *LocalResolver) applicationProtection(ctx context.Context, target pc.DeclarationTarget, key pc.ResourceKey, reading applicationBackupReading) (pc.DeclarationFact, error) {
	pending := pc.DeclarationFact{State: pc.DeclarationPending}
	inspector, ok := r.Applications.(interface {
		Execute(context.Context, sr.ApplicationRuntimeRequest) (sr.ApplicationRuntimeReceipt, error)
	})
	if !ok || nilInterface(inspector) {
		return pending, nil
	}
	owner := sr.ApplicationOwner{ProjectID: target.ProjectID, NodeID: target.OwnerNodeID, Resource: string(key)}
	facts, err := r.Applications.QueryPrerequisites(ctx, sr.ApplicationPrerequisiteQuery{SchemaVersion: sr.ApplicationPrerequisiteSchema, Owner: owner})
	if err != nil {
		return pending, applicationFailure(err)
	}
	if facts.Owner != owner || facts.SchemaVersion != sr.ApplicationPrerequisiteSchema || facts.LocationRevision != target.LocationRevision ||
		!facts.Publication.Present || !facts.Installation.Present || facts.Installation.Revision == "" {
		return pending, nil
	}
	for key, data := range reading.data {
		if actual, exists := facts.Data[key]; !exists || actual.BindingRef != data.BindingRef {
			return pending, nil
		}
	}
	q := sr.ApplicationRuntimeRequest{
		SchemaVersion: sr.ApplicationRuntimeSchema, Operation: "inspect", OperationToken: "project-backup-status",
		Owner: owner, ExpectedRevision: facts.Publication.Revision, PolicyRevision: facts.Publication.PolicyRevision,
		ExpectedInstallationRevision: facts.Installation.Revision, LocationRevision: target.LocationRevision,
		Data: reading.data, CredentialRevisions: make(map[string]string, len(facts.Credentials)),
	}
	for ref, value := range facts.Credentials {
		q.CredentialRevisions[ref] = value.Revision
	}
	if facts.ApprovedEdgeRef != nil {
		manifest, err := sr.ParseApplicationManifest(reading.manifest)
		if err != nil || manifest.Listener == nil || reading.hostname == "" {
			return pending, nil
		}
		q.Manifest = &manifest
		q.Endpoint = &sr.ApplicationEndpointRequest{Hostname: reading.hostname, BackendPort: manifest.Listener.Port}
	}
	receipt, err := inspector.Execute(ctx, q)
	if err != nil {
		return pending, applicationFailure(err)
	}
	if receipt.SchemaVersion != sr.ApplicationRuntimeSchema || receipt.InputDigest != q.Digest() || !receipt.Applied || receipt.Retired ||
		receipt.InstallationRevision != facts.Installation.Revision {
		return pending, nil
	}
	reader := CloudApplicationBackupStatus{Operations: maintenance.NewService(r.DB), Config: r.Config}
	return reader.ApplicationProtection(ctx, q, receipt)
}

type ApplicationBackupOperations interface {
	ListBackups(context.Context, maintenance.OperationFilter) ([]maintenance.BackupOperation, error)
}

type CloudApplicationBackupStatus struct {
	Operations ApplicationBackupOperations
	Config     func() (config.Config, error)
	Now        func() time.Time
}

func (s CloudApplicationBackupStatus) ApplicationProtection(ctx context.Context, q sr.ApplicationRuntimeRequest, receipt sr.ApplicationRuntimeReceipt) (pc.DeclarationFact, error) {
	out := pc.DeclarationFact{State: pc.DeclarationPending}
	if s.Operations == nil || s.Config == nil {
		return out, nil
	}
	cfg, err := s.Config()
	if err != nil {
		return out, err
	}
	root := cfg.ApplicationDataBackupRoot
	if root == "" || !filepath.IsAbs(root) || filepath.Clean(root) != root || root == "/" || receipt.Owner != q.Owner || receipt.AppliedAt == nil || receipt.AppliedAt.IsZero() || receipt.Current == nil || receipt.Current.State != "observed" || receipt.Current.ErrorCode != "" {
		return out, nil
	}
	requested := false
	for key, data := range q.Data {
		if data.Backup != "cloud_history" {
			continue
		}
		requested = true
		actual := receipt.Data[key]
		if actual.Path != filepath.Join(root, q.Owner.Instance()+"-"+key) || actual.Mount != root || actual.Inode == 0 || actual.PoolInode == 0 {
			return out, nil
		}
	}
	if !requested {
		return pc.DeclarationFact{State: pc.DeclarationUnknown}, nil
	}
	rows, err := s.Operations.ListBackups(ctx, maintenance.OperationFilter{Kind: maintenance.OperationKindCloudSnapshotUpload, SubjectKind: "node", SubjectID: q.Owner.NodeID, Limit: 1})
	if err != nil {
		return out, err
	}
	if len(rows) != 1 {
		return out, nil
	}
	return applicationCloudBackupFact(q, receipt.AppliedAt.UTC(), root, cfg.NodeID, rows[0], s.now()), nil
}

func (s CloudApplicationBackupStatus) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func applicationCloudBackupFact(q sr.ApplicationRuntimeRequest, installed time.Time, root, archiveNode string, row maintenance.BackupOperation, now time.Time) pc.DeclarationFact {
	out := pc.DeclarationFact{State: pc.DeclarationPending}
	op := row.Operation
	if op.OperationKind != maintenance.OperationKindCloudSnapshotUpload || op.SubjectKind != "node" || op.SubjectID != q.Owner.NodeID {
		return out
	}
	if op.Status == maintenance.OperationFailed {
		out.State = pc.DeclarationFailed
		return out
	}
	if op.Status != maintenance.OperationSucceeded || op.FinishedAt == nil || op.FinishedAt.After(now) || !strings.HasPrefix(op.MaintenanceOperationID, "maintenance_operation_") {
		return out
	}
	var result struct {
		Status         string                             `json:"status"`
		Committed      bool                               `json:"committed"`
		Retryable      bool                               `json:"retryable"`
		ManifestSHA256 string                             `json:"manifest_sha256"`
		Roots          []backupcoverage.CloudRootEvidence `json:"root_coverage"`
	}
	if json.Unmarshal(op.ResultJSON, &result) != nil || result.Status != "succeeded" || !result.Committed || result.Retryable || len(result.ManifestSHA256) != 64 {
		return out
	}
	for _, entry := range result.Roots {
		// Archive naming uses the configured node key; the maintenance operation
		// independently binds the registered owner node ID.
		if archiveNode == "" || entry.Name != "application_data" || entry.PathSHA256 != backupcoverage.CloudRootPathSHA256(root) || entry.NodeID != archiveNode || entry.SnapshotAt.IsZero() || entry.SnapshotAt.Before(installed) || entry.SnapshotAt.After(*op.FinishedAt) || now.Sub(entry.SnapshotAt) > 36*time.Hour {
			continue
		}
		for _, artifact := range row.Artifacts {
			var metadata struct {
				Roots []backupcoverage.CloudRootEvidence `json:"root_coverage"`
			}
			if artifact.ArtifactKind != maintenance.ArtifactKindCloudSnapshot || artifact.MaintenanceOperationID != op.MaintenanceOperationID || artifact.SHA256 == nil || *artifact.SHA256 != result.ManifestSHA256 || json.Unmarshal(artifact.Metadata, &metadata) != nil {
				continue
			}
			for _, recorded := range metadata.Roots {
				if recorded == entry {
					return pc.DeclarationFact{State: pc.DeclarationSatisfied, Revision: result.ManifestSHA256, EvidenceRef: op.MaintenanceOperationID}
				}
			}
		}
	}
	return out
}

package nodeagent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	noderuntime "loom.local/loom/internal/nodeagent/runtime"
	"loom.local/loom/internal/projectquiescence"
	"loom.local/loom/internal/routing"
	"loom.local/loom/internal/serviceregistry"
)

func applicationDispatchOperation(config Config, d routing.RemoteDispatchPayload) string {
	provider := nodeSystemProviderAddress(config.NodeKey)
	for _, op := range []string{"inspect", "apply", "retire", "prerequisites", "browse", "action"} {
		address := provider + ".project.application." + op
		if d.CapabilityAddress == address && (d.Operation == address || d.Operation == "capability:"+address) && d.ProviderAddress == provider && d.RuntimeBinding == nil {
			return op
		}
	}
	return ""
}
func executeApplicationDispatch(ctx context.Context, config Config, state State, store Store, d routing.RemoteDispatchPayload) (json.RawMessage, error) {
	op := applicationDispatchOperation(config, d)
	if op == "" {
		return nil, errors.New("application.dispatch.endpoint")
	}
	if op == "apply" || op == "browse" || op == "action" {
		// Previously delivered addresses still use the durable result path,
		// including exact replay of receipts already recorded in the outbox.
		return nil, errors.New("application.provisioning.retired")
	}
	if op == "prerequisites" {
		q, err := serviceregistry.DecodeApplicationPrerequisiteQuery(d.Input)
		if err != nil {
			return nil, err
		}
		if d.TargetNodeID != state.NodeID || q.Owner.NodeID != state.NodeID || d.ProviderID == "" || d.CapabilityEndpointID == "" {
			return nil, errors.New("application.prerequisites.scope")
		}
		snapshot, err := (serviceregistry.ApplicationHelperClient{SocketPath: config.ServiceManager.ApplicationSocketPath}).QueryPrerequisites(ctx, q)
		if err != nil {
			return nil, err
		}
		return json.Marshal(snapshot)
	}
	q, e := serviceregistry.DecodeApplicationRuntimeRequest(d.Input)
	if e != nil {
		return nil, e
	}
	if q.Operation != op || q.Owner.NodeID != state.NodeID {
		return nil, errors.New("application.dispatch.scope")
	}
	runtimeStore := noderuntime.NewStore(store.DataDir)
	release, e := runtimeStore.AcquireServiceExecutionLock(ctx, q.Owner.AllowlistKey())
	if e != nil {
		return nil, errors.New("application.dispatch.lock")
	}
	defer release()
	receipt, e := (serviceregistry.ApplicationHelperClient{SocketPath: config.ServiceManager.ApplicationSocketPath}).Execute(ctx, q)
	raw, marshalErr := json.Marshal(receipt)
	if marshalErr != nil {
		return nil, errors.New("application.dispatch.receipt")
	}
	return raw, e
}
func applicationDispatchFailure(e error) (string, string) {
	if strings.HasPrefix(e.Error(), "application.") && !strings.ContainsAny(e.Error(), " \n/") {
		return e.Error(), "application operation did not complete"
	}
	return "application.dispatch.failed", "application operation did not complete"
}

// The existing archive path still owns the node-local service lock and fence.
// Its application branch adds the root fence for a helper surviving caller loss.
type applicationArchiveManager struct {
	client serviceregistry.ApplicationHelperClient
	target projectquiescence.Target
}

func (m applicationArchiveManager) Execute(ctx context.Context, q serviceregistry.ManagerRequest) (serviceregistry.ManagerResult, error) {
	if q.AllowlistKey != m.target.AllowlistKey {
		return serviceregistry.ManagerResult{}, errors.New("application.archive.identity")
	}
	return m.client.Archive(ctx, serviceregistry.ApplicationArchiveControl{Target: m.target, Operation: q.Operation})
}

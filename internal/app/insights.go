package app

import (
	"context"
	"fmt"

	"github.com/r3n3r0/nexo/internal/domain"
	"github.com/r3n3r0/nexo/internal/service/cluster"
	"github.com/r3n3r0/nexo/internal/service/ilm"
	"github.com/r3n3r0/nexo/internal/service/insights"
	"github.com/r3n3r0/nexo/internal/service/scanner"
	"github.com/r3n3r0/nexo/internal/service/sysstore"
)

// newInsights builds the insights of the deployment
// (docs/proposals/insights.md): nil when NEXO_INSIGHTS disables them.
func newInsights(d composeDeps, stores sharedStores, usage scanner.Service, lifecycle ilm.Service, tiers insights.TierLister) (insights.Service, error) {
	if d.cfg.InsightsOff {
		return nil, nil
	}
	docs := stores.docs
	if docs == nil {
		// SNSD: the documents of the single drive, as the cache does.
		if len(d.f.local) == 0 {
			return nil, fmt.Errorf("%w: no local drive", domain.ErrInvalidArgument)
		}
		var err error
		if docs, err = sysstore.New(sysstore.Deps{Drives: d.f.local[:1], Locks: d.f.locks, Clock: d.clock, Logger: d.logger}); err != nil {
			return nil, err
		}
	}
	deps := insights.Deps{
		Docs: docs, NodeID: d.f.nodeID, Leader: d.f.leader,
		Capacity: driveCapacity{info: d.f.info}, Buckets: stores.buckets, Lifecycle: lifecycle, Tiers: tiers,
		Clock: d.clock, Logger: d.logger.With("component", "insights"),
	}
	if usage != nil {
		deps.Usage = usage
	}
	return insights.New(deps)
}

// insightsRecorder is the recorder of the object decorators: nil (no
// decorator) when the insights are disabled.
func insightsRecorder(svc insights.Service) insights.Recorder {
	if svc == nil {
		return nil
	}
	return svc
}

// driveCapacity sums the raw space of the drives of every node. A drive
// that does not answer leaves the capacity unknown (zero), so that an
// outage is not mistaken for a shrink of the deployment.
type driveCapacity struct{ info cluster.Info }

var _ insights.CapacitySource = driveCapacity{}

// Capacity implements insights.CapacitySource.
func (c driveCapacity) Capacity(ctx context.Context) (used, total uint64, err error) {
	nodes, err := c.info.Nodes(ctx)
	if err != nil {
		return 0, 0, err
	}
	for _, n := range nodes {
		for _, d := range n.Disks {
			if d.Error != "" || d.State == domain.StateOffline || d.Total == 0 {
				return 0, 0, nil
			}
			used += d.Used
			total += d.Total
		}
	}
	return used, total, nil
}

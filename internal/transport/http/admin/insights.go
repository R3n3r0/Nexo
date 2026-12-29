package admin

import (
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/r3n3r0/nexo/internal/domain"
	adminsvc "github.com/r3n3r0/nexo/internal/service/admin"
	"github.com/r3n3r0/nexo/internal/service/insights"
	"github.com/r3n3r0/nexo/internal/service/policy"
	"github.com/r3n3r0/nexo/internal/transport/http/httpx"
)

// InsightsRoutes exposes the insights of the deployment (D-MON-04,
// docs/proposals/insights.md): GET /insights returns the tiering
// suggestions and the space forecasts (admin:DataUsageInfo, the permission of
// the data usage: the report names the same buckets and prefixes). A
// deployment with the insights disabled (NEXO_INSIGHTS=false) answers 501
// not_implemented.
type InsightsRoutes interface{ Routes }

// InsightsDeps are the dependencies of the insights routes.
type InsightsDeps struct {
	// Insights computes the report; nil when disabled.
	Insights insights.Service
	// Authz authorizes the routes (required).
	Authz adminsvc.Authorizer
	Enc   httpx.Codec
}

type insightsRoutes struct {
	deps  InsightsDeps
	guard guard
}

var _ InsightsRoutes = (*insightsRoutes)(nil)

// NewInsightsRoutes returns the insights routes.
func NewInsightsRoutes(deps InsightsDeps) (InsightsRoutes, error) {
	if deps.Authz == nil {
		return nil, fmt.Errorf("%w: insights routes require the authorizer", domain.ErrInvalidArgument)
	}
	if deps.Enc == nil {
		deps.Enc = httpx.New()
	}
	return &insightsRoutes{deps: deps, guard: guard{authz: deps.Authz, enc: deps.Enc}}, nil
}

// Register implements Routes.
func (h *insightsRoutes) Register(r chi.Router) { h.guard.register(r, h.routes()) }

func (h *insightsRoutes) routes() []route {
	report := h.report
	if h.deps.Insights == nil {
		report = notImplemented(h.deps.Enc)
	}
	return []route{
		{http.MethodGet, "/insights", global(policy.ActionAdminDataUsage), report},
	}
}

// InsightsResponse is the body of GET /insights.
type InsightsResponse = insights.Report

func (h *insightsRoutes) report(w http.ResponseWriter, r *http.Request) {
	report, err := h.deps.Insights.Report(r.Context())
	if err != nil {
		writeError(h.deps.Enc, w, r, err)
		return
	}
	h.deps.Enc.WriteJSON(w, http.StatusOK, InsightsResponse(report))
}

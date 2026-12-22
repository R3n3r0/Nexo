package integration_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/r3n3r0/nexo/internal/config"
	"github.com/r3n3r0/nexo/internal/testutil"
	"github.com/r3n3r0/nexo/pkg/nexoadmin"
)

// TestInsights: the reads and writes of the S3 API, served by every node,
// are counted per top-level prefix and summed over the nodes in the
// report of the Admin API; the scanner cycle and the sampling of the
// leader start the usage history; a deployment watched for less than 30
// days suggests nothing (docs/proposals/insights.md).
//
// covers: D-MON-04
func TestInsights(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.mkBucket("habits")
	e.put("habits", "docs/a.txt", []byte("12345"))
	e.put("habits", "docs/b.txt", []byte("12"))
	for _, k := range []string{"logs/1", "logs/2", "logs/3"} {
		e.put("habits", k, []byte("x"))
	}
	// Every node serves one read of docs/a.txt.
	for _, n := range e.srv.Nodes {
		getWith(t, e.ctx, nodeS3Client(e, n.S3URL), "habits", "docs/a.txt")
	}
	e.get("habits", "docs/b.txt")

	for _, n := range e.srv.Nodes {
		require.NotNil(t, n.App.Insights())
		require.NoError(t, n.App.Insights().Flush(e.ctx))
	}
	_, err := e.srv.App.Scanner().Scan(e.ctx)
	require.NoError(t, err)
	for _, n := range e.srv.Nodes {
		if n.App.IsLeader() {
			require.NoError(t, n.App.Insights().Sample(e.ctx))
		}
	}

	report, err := nodeAdmin(t, e).Insights(e.ctx)
	require.NoError(t, err)
	assert.False(t, report.Since.IsZero(), "the telemetry started")
	assert.Equal(t, 30, report.ColdAfterDays)
	assert.Empty(t, report.Suggestions, "watched for less than 30 days")
	assert.Empty(t, report.Forecasts, "a single day of history")
	activity := map[string]nexoadmin.InsightActivity{}
	for _, a := range report.Activity {
		if a.Bucket == "habits" {
			activity[a.Prefix] = a
		}
	}
	require.Len(t, activity, 2)
	docs := activity["docs/"]
	assert.Equal(t, uint64(len(e.srv.Nodes)+1), docs.Reads)
	assert.Equal(t, uint64(5*len(e.srv.Nodes)+2), docs.ReadBytes)
	assert.Equal(t, uint64(2), docs.Writes)
	assert.Equal(t, uint64(7), docs.Size)
	assert.False(t, docs.LastRead.IsZero())
	logs := activity["logs/"]
	assert.Zero(t, logs.Reads)
	assert.Equal(t, uint64(3), logs.Writes)
	assert.True(t, logs.LastRead.IsZero())
	assert.Equal(t, "docs/", report.Activity[0].Prefix, "the most read first")
}

// TestInsightsDisabled: NEXO_INSIGHTS=false leaves the objects
// undecorated and answers 501 on the report.
//
// covers: D-MON-04
func TestInsightsDisabled(t *testing.T) {
	t.Parallel()
	e := newEnv(t, testutil.WithConfig(func(c *config.Static) { c.InsightsOff = true }))
	for _, n := range e.srv.Nodes {
		assert.Nil(t, n.App.Insights())
	}
	_, err := nodeAdmin(t, e).Insights(e.ctx)
	var apiErr *nexoadmin.APIError
	require.True(t, errors.As(err, &apiErr), "%v", err)
	assert.Equal(t, http.StatusNotImplemented, apiErr.Status)
}

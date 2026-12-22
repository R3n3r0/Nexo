package nexoadmin_test

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestInsights: the report of a fresh deployment, its body checked against
// the OpenAPI document by the contract transport.
//
// covers: D-MON-04
func TestInsights(t *testing.T) {
	h := newHarness(t)
	_, err := h.s3.CreateBucket(h.ctx, &s3.CreateBucketInput{Bucket: aws.String("watched")})
	require.NoError(t, err)
	h.put("watched", "docs/a.txt", "hello")
	require.NoError(t, h.srv.App.Insights().Flush(h.ctx))

	report, err := h.root.Insights(h.ctx)
	require.NoError(t, err)
	assert.False(t, report.Since.IsZero())
	assert.Equal(t, 30, report.ColdAfterDays)
	assert.NotNil(t, report.Tiers)
	assert.Empty(t, report.Suggestions)
	assert.Empty(t, report.Forecasts)
}

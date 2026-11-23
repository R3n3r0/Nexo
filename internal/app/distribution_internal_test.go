package app

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/r3n3r0/nexo/internal/service/certs"
	"github.com/r3n3r0/nexo/internal/service/distribution"
	distmock "github.com/r3n3r0/nexo/internal/service/distribution/mock"
)

// TestACMEDomainsKeepsDisabled: a disabled distribution with
// tls.certificate "auto" still names its certificate, marked disabled, so
// that the reconciliation keeps it (regression: it was left out and its
// certificate deleted).
func TestACMEDomainsKeepsDisabled(t *testing.T) {
	dists := distmock.NewService(t)
	dists.EXPECT().List(mock.Anything).Return([]distribution.Distribution{
		{ID: "on", Enabled: true, Aliases: []string{"on.example.com"}, TLS: distribution.TLS{Certificate: distribution.CertificateAuto}},
		{ID: "off", Aliases: []string{"off.example.com"}, TLS: distribution.TLS{Certificate: distribution.CertificateAuto}},
		{ID: "plain", Enabled: true, Aliases: []string{"plain.example.com"}},
	}, nil)
	got, err := acmeDomains{dists: dists}.ACMEDomains(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []certs.ManagedDomains{
		{ID: "acme-on", Domains: []string{"on.example.com"}},
		{ID: "acme-off", Domains: []string{"off.example.com"}, Disabled: true},
	}, got)
}

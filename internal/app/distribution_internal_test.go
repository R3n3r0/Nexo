package app

import (
	"context"
	"strings"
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

// TestACMECertificateID: distinct distributions get distinct certificate
// ids, valid ones, unchanged when the earlier id lost nothing
// (regression: "shop", "shop-" and "shop." shared acme-shop, as did two
// long ids with the same start).
func TestACMECertificateID(t *testing.T) {
	long := strings.Repeat("a", 59)
	ids := []string{"shop", "shop-", "shop.", "shop_", long, long + "b", long + "c", strings.Repeat("x", 64)}
	seen := map[string]string{}
	for _, d := range ids {
		id := acmeCertificateID(d)
		assert.LessOrEqual(t, len(id), 64, d)
		assert.Equal(t, strings.TrimRight(id, "-._"), id, d)
		if prev, dup := seen[id]; dup {
			t.Errorf("%q and %q share the certificate id %s", prev, d, id)
		}
		seen[id] = d
	}
	assert.Equal(t, "acme-shop", acmeCertificateID("shop"))
	assert.Equal(t, "acme-"+long, acmeCertificateID(long), "fits as it is")
	assert.Equal(t, acmeCertificateID("shop-"), acmeCertificateID("shop-"), "stable")

	dists := distmock.NewService(t)
	dists.EXPECT().List(mock.Anything).Return([]distribution.Distribution{
		{ID: "shop", Enabled: true, Aliases: []string{"shop.example.com"}, TLS: distribution.TLS{Certificate: distribution.CertificateAuto}},
		{ID: "shop-", Enabled: true, Aliases: []string{"dash.example.com"}, TLS: distribution.TLS{Certificate: distribution.CertificateAuto}},
	}, nil)
	got, err := acmeDomains{dists: dists}.ACMEDomains(context.Background())
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Empty(t, got[0].LegacyID, "the id did not change")
	assert.Equal(t, acmeCertificateID("shop-"), got[1].ID)
	assert.Equal(t, "acme-shop", got[1].LegacyID, "the stored certificate is moved, not ordered again")
}

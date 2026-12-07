package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/r3n3r0/nexo/operator/internal/controller"
)

// TestCacheOptions: the operator caches no Secret and, of the pods, only
// those of the clusters; WATCH_NAMESPACE limits the cache to its namespaces.
func TestCacheOptions(t *testing.T) {
	c, cl := cacheOptions("")
	assert.Empty(t, c.DefaultNamespaces, "every namespace")
	require.NotNil(t, cl.Cache)
	require.Len(t, cl.Cache.DisableFor, 1)
	assert.IsType(t, &corev1.Secret{}, cl.Cache.DisableFor[0], "Secrets are read from the API server")
	require.Len(t, c.ByObject, 1)
	for obj, by := range c.ByObject {
		assert.IsType(t, &corev1.Pod{}, obj)
		require.NotNil(t, by.Label)
		assert.True(t, by.Label.Matches(labels.Set{controller.LabelCluster: "lake"}))
		assert.False(t, by.Label.Matches(labels.Set{"app": "other"}), "pods of other workloads")
	}

	c, _ = cacheOptions("storage, lake")
	assert.Len(t, c.DefaultNamespaces, 2)
	assert.Contains(t, c.DefaultNamespaces, "storage")
	assert.Contains(t, c.DefaultNamespaces, "lake")
}

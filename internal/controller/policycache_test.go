package controller

import (
	"fmt"
	"sync"
	"testing"

	kyvernov1 "github.com/kyverno/kyverno/api/kyverno/v1"
	"github.com/stretchr/testify/assert"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPolicyCache(t *testing.T) {
	// arrange
	c := NewPolicyCache()
	policy := kyvernov1.ClusterPolicy{ObjectMeta: metav1.ObjectMeta{Name: "restrict"}}

	// act and assert
	_, ok := c.Get("restrict")
	assert.False(t, ok)
	c.Set(policy)
	got, ok := c.Get("restrict")
	assert.True(t, ok)
	assert.Equal(t, policy, got)
	c.Delete("restrict")
	_, ok = c.Get("restrict")
	assert.False(t, ok)
}

// Run with -race: the ClusterPolicy controller writes while the PolicyManifest controller reads.
func TestPolicyCacheConcurrentAccess(t *testing.T) {
	c := NewPolicyCache()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := range 100 {
				name := fmt.Sprintf("p-%d-%d", i, j%5)
				c.Set(kyvernov1.ClusterPolicy{ObjectMeta: metav1.ObjectMeta{Name: name}})
				c.Delete(name)
			}
		}()
		go func() {
			defer wg.Done()
			for j := range 100 {
				c.Get(fmt.Sprintf("p-%d-%d", i, j%5))
			}
		}()
	}
	wg.Wait()
}

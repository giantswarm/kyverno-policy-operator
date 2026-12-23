package controller

import (
	"sync"

	kyvernov1 "github.com/kyverno/kyverno/api/kyverno/v1"
)

// PolicyCache holds the ClusterPolicies the ClusterPolicy controller has seen, for the
// PolicyManifest controller. The two controllers run concurrently, so every access is locked.
type PolicyCache struct {
	mu       sync.RWMutex
	policies map[string]kyvernov1.ClusterPolicy
}

func NewPolicyCache() *PolicyCache {
	return &PolicyCache{policies: map[string]kyvernov1.ClusterPolicy{}}
}

// Get returns the cached ClusterPolicy with the given name.
func (c *PolicyCache) Get(name string) (kyvernov1.ClusterPolicy, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	policy, ok := c.policies[name]
	return policy, ok
}

// Set caches a ClusterPolicy under its name.
func (c *PolicyCache) Set(policy kyvernov1.ClusterPolicy) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.policies[policy.Name] = policy
}

// Delete removes the ClusterPolicy with the given name.
func (c *PolicyCache) Delete(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.policies, name)
}

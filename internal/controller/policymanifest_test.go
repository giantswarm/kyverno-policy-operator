package controller

import (
	"context"
	"testing"

	policyAPI "github.com/giantswarm/policy-api/api/v1alpha1"
	"github.com/go-logr/logr"
	kyvernov1 "github.com/kyverno/kyverno/api/kyverno/v1"
	kyvernov2 "github.com/kyverno/kyverno/api/kyverno/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// PolicyManifests ignore nameMatch: an Exact target still matches by prefix and derives kinds.
func TestPolicyManifestIgnoresNameMatch(t *testing.T) {
	// arrange
	s := newScheme(t, policyAPI.AddToScheme, kyvernov1.Install, kyvernov2.Install)
	polman := &policyAPI.PolicyManifest{
		ObjectMeta: metav1.ObjectMeta{Name: "restrict"},
		Spec: policyAPI.PolicyManifestSpec{
			Exceptions: []policyAPI.Target{{Kind: "Deployment", Namespaces: []string{"x"}, Names: []string{"web"}, NameMatch: policyAPI.NameMatchExact}},
		},
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(polman).Build()
	r := &PolicyManifestReconciler{
		Client:               c,
		Scheme:               s,
		Log:                  logr.Discard(),
		DestinationNamespace: "policy-exceptions",
		PolicyCache:          NewPolicyCache(),
		MaxJitterPercent:     10,
	}

	r.PolicyCache.Set(kyvernov1.ClusterPolicy{ObjectMeta: metav1.ObjectMeta{Name: "restrict"}})

	// act
	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "restrict"}})

	// assert
	require.NoError(t, err)
	var legacy kyvernov2.PolicyException
	require.NoError(t, c.Get(context.Background(), types.NamespacedName{Namespace: "policy-exceptions", Name: "gs-kpo-restrict-exceptions"}, &legacy))
	require.Len(t, legacy.Spec.Match.Any, 1)
	assert.Equal(t, []string{"web*"}, legacy.Spec.Match.Any[0].Names)
	assert.Equal(t, []string{"Deployment", "ReplicaSet", "Pod"}, legacy.Spec.Match.Any[0].Kinds)
}

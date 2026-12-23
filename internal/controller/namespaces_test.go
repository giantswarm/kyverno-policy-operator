package controller

import (
	"context"
	"testing"

	policyAPI "github.com/giantswarm/policy-api/api/v1alpha1"
	"github.com/go-logr/logr"
	policiesv1 "github.com/kyverno/api/api/policies.kyverno.io/v1"
	kyvernov1 "github.com/kyverno/kyverno/api/kyverno/v1"
	kyvernov2 "github.com/kyverno/kyverno/api/kyverno/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const bridgeNamespace = "policy-exceptions-migrated"

func gspolexIn(namespace string) *policyAPI.PolicyException {
	g := testGSPolex()
	g.Namespace = namespace
	return g
}

func found(t *testing.T, c client.Client, key types.NamespacedName, obj client.Object) bool {
	t.Helper()
	err := c.Get(context.Background(), key, obj)
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	return err == nil
}

// Every listed destination namespace is reconciled, and the exceptions are written next to their
// gspolex. A gspolex in a namespace that is not listed gets nothing.
func TestReconcileSeveralDestinationNamespaces(t *testing.T) {
	tests := []struct {
		namespace string
		want      bool
	}{
		{"policy-exceptions", true},
		{bridgeNamespace, true},
		{"team-b", false},
	}
	for _, tt := range tests {
		t.Run(tt.namespace, func(t *testing.T) {
			s := newScheme(t, policyAPI.AddToScheme, policiesv1.Install, kyvernov1.Install, kyvernov2.Install)
			gspolex := gspolexIn(tt.namespace)
			c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&policyAPI.PolicyException{}).
				WithObjects(gspolex, &kyvernov1.ClusterPolicy{ObjectMeta: metav1.ObjectMeta{Name: "disallow-privileged"}}).Build()
			r := &PolicyExceptionReconciler{Client: c, Scheme: s, Log: logr.Discard(),
				DestinationNamespaces: []string{"policy-exceptions", bridgeNamespace}, MaxJitterPercent: 10, LegacyMode: LegacyWrite}

			_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(gspolex)})

			require.NoError(t, err)
			key := client.ObjectKeyFromObject(gspolex)
			assert.Equal(t, tt.want, found(t, c, key, &policiesv1.PolicyException{}), "CEL exception next to the gspolex")
			assert.Equal(t, tt.want, found(t, c, key, &kyvernov2.PolicyException{}), "legacy exception next to the gspolex")
		})
	}
}

// A gspolex in a CEL-only namespace gets its CEL exception and status, but no legacy exception,
// and a legacy exception KPO wrote for it before is deleted. Other namespaces keep both.
func TestReconcileCELOnlyNamespace(t *testing.T) {
	tests := []struct {
		name       string
		namespace  string
		wantLegacy bool
	}{
		{"CEL-only namespace", bridgeNamespace, false},
		{"other namespace", "policy-exceptions", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newScheme(t, policyAPI.AddToScheme, policiesv1.Install, kyvernov1.Install, kyvernov2.Install)
			gspolex := gspolexIn(tt.namespace)
			previous := managedLegacyException()
			previous.Namespace = tt.namespace
			c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&policyAPI.PolicyException{}).
				WithObjects(gspolex, previous, disallowPrivileged()).Build()
			r := &PolicyExceptionReconciler{Client: c, Scheme: s, Log: logr.Discard(),
				DestinationNamespaces: []string{"policy-exceptions", bridgeNamespace},
				CELOnlyNamespaces:     []string{bridgeNamespace},
				MaxJitterPercent:      10, LegacyMode: LegacyWrite}

			_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(gspolex)})

			require.NoError(t, err)
			key := client.ObjectKeyFromObject(gspolex)
			assert.True(t, found(t, c, key, &policiesv1.PolicyException{}), "CEL exception")
			assert.Equal(t, tt.wantLegacy, found(t, c, key, &kyvernov2.PolicyException{}), "legacy exception")
			var got policyAPI.PolicyException
			require.NoError(t, c.Get(context.Background(), key, &got))
			assert.Equal(t, []string{"disallow-privileged"}, got.Status.UnresolvedPolicies, "status is written as usual")
		})
	}
}

// A CEL-only namespace never deletes a legacy exception KPO does not manage.
func TestReconcileCELOnlyNamespaceKeepsUnmanagedLegacy(t *testing.T) {
	s := newScheme(t, policyAPI.AddToScheme, policiesv1.Install, kyvernov1.Install, kyvernov2.Install)
	gspolex := gspolexIn(bridgeNamespace)
	unmanaged := &kyvernov2.PolicyException{ObjectMeta: metav1.ObjectMeta{Name: gspolex.Name, Namespace: bridgeNamespace}}
	c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&policyAPI.PolicyException{}).
		WithObjects(gspolex, unmanaged, disallowPrivileged()).Build()
	r := &PolicyExceptionReconciler{Client: c, Scheme: s, Log: logr.Discard(),
		DestinationNamespaces: []string{bridgeNamespace}, CELOnlyNamespaces: []string{bridgeNamespace},
		MaxJitterPercent: 10, LegacyMode: LegacyWrite}

	_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(gspolex)})

	require.NoError(t, err)
	assert.True(t, found(t, c, client.ObjectKeyFromObject(gspolex), &kyvernov2.PolicyException{}))
}

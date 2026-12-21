package controller

import (
	"context"
	"errors"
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
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

func TestPoliciesResolvedCondition(t *testing.T) {
	tests := []struct {
		name        string
		notFound    []string
		notMigrated []string
		status      metav1.ConditionStatus
		reason      string
		message     string
	}{
		{"all resolved", nil, nil, metav1.ConditionTrue, policyAPI.ReasonResolved, "Every policy matches a CEL policy."},
		{"only legacy", nil, []string{"a", "b"}, metav1.ConditionFalse, policyAPI.ReasonNotMigrated, "Only a legacy ClusterPolicy matches a, b."},
		{"not found", []string{"c"}, nil, metav1.ConditionFalse, policyAPI.ReasonPolicyNotFound, "No policy matches c."},
		{"not found wins", []string{"c"}, []string{"a"}, metav1.ConditionFalse, policyAPI.ReasonPolicyNotFound, "No policy matches c. Only a legacy ClusterPolicy matches a."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// act
			got := policiesResolvedCondition(tt.notFound, tt.notMigrated, 3)

			// assert
			assert.Equal(t, policyAPI.PolicyExceptionPoliciesResolved, got.Type)
			assert.Equal(t, tt.status, got.Status)
			assert.Equal(t, tt.reason, got.Reason)
			assert.Equal(t, tt.message, got.Message)
			assert.Equal(t, int64(3), got.ObservedGeneration)
		})
	}
}

func TestTargetsTranslatedCondition(t *testing.T) {
	tests := []struct {
		name        string
		unsupported []string
		tooLarge    int
		status      metav1.ConditionStatus
		reason      string
	}{
		{"translated", nil, 0, metav1.ConditionTrue, policyAPI.ReasonTranslated},
		{"unsupported kind", []string{"Pod/exec"}, 0, metav1.ConditionFalse, policyAPI.ReasonUnsupportedKind},
		{"too large wins", []string{"Pod/exec"}, MaxExpressionSize + 1, metav1.ConditionFalse, ReasonExpressionTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// act
			got := targetsTranslatedCondition(tt.unsupported, tt.tooLarge, 3)

			// assert
			assert.Equal(t, policyAPI.PolicyExceptionTargetsTranslated, got.Type)
			assert.Equal(t, tt.status, got.Status)
			assert.Equal(t, tt.reason, got.Reason)
			assert.Equal(t, int64(3), got.ObservedGeneration)
		})
	}
}

// failStatusApply makes every status apply fail with err.
func failStatusApply(err error) interceptor.Funcs {
	return interceptor.Funcs{SubResourceApply: func(ctx context.Context, c client.Client, subResourceName string, obj runtime.ApplyConfiguration, opts ...client.SubResourceApplyOption) error {
		return err
	}}
}

// A failed status write never holds up the exceptions. A missing status subresource, as with an
// older CRD, is not an error; any other failure is returned, so the reconcile is retried.
func TestReconcileStatusWriteFails(t *testing.T) {
	gr := schema.GroupResource{Group: policyAPI.GroupVersion.Group, Resource: "policyexceptions"}
	tests := []struct {
		name    string
		err     error
		wantErr bool
	}{
		{"no status subresource", apierrors.NewNotFound(gr, "app"), false},
		{"API server unavailable", errors.New("API server unavailable"), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// arrange
			ctx := context.Background()
			s := newScheme(t, policyAPI.AddToScheme, policiesv1.Install, kyvernov1.Install, kyvernov2.Install)
			gspolex := testGSPolex()
			c := fake.NewClientBuilder().WithScheme(s).
				WithObjects(gspolex, disallowPrivileged()).
				WithInterceptorFuncs(failStatusApply(tt.err)).Build()
			r := &PolicyExceptionReconciler{Client: c, Scheme: s, Log: logr.Discard(), DestinationNamespaces: []string{gspolex.Namespace}, MaxJitterPercent: 10, LegacyMode: LegacyWrite}

			// act
			_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(gspolex)})

			// assert
			if tt.wantErr {
				require.ErrorIs(t, err, tt.err)
			} else {
				require.NoError(t, err)
			}
			require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(gspolex), &policiesv1.PolicyException{}))
			require.NoError(t, c.Get(ctx, client.ObjectKeyFromObject(gspolex), &kyvernov2.PolicyException{}))
		})
	}
}

// Without the legacy CRDs no ClusterPolicy is looked up: every unresolved name is PolicyNotFound.
func TestIsClusterPolicyLegacyAbsent(t *testing.T) {
	// arrange
	c := fake.NewClientBuilder().WithScheme(newScheme(t, kyvernov1.Install)).
		WithInterceptorFuncs(failGet[*kyvernov1.ClusterPolicy](errors.New("must not be called"))).Build()
	r := &PolicyExceptionReconciler{Client: c, LegacyMode: LegacyAbsent}

	// act
	got, err := r.isClusterPolicy(context.Background(), "disallow-privileged")

	// assert
	require.NoError(t, err)
	assert.False(t, got)
}

func TestIsClusterPolicy(t *testing.T) {
	errAPI := errors.New("API server unavailable")
	tests := []struct {
		name    string
		objects []client.Object
		funcs   interceptor.Funcs
		want    bool
		wantErr error
	}{
		{"exists", []client.Object{disallowPrivileged()}, interceptor.Funcs{}, true, nil},
		{"missing", nil, interceptor.Funcs{}, false, nil},
		{"lookup fails", nil, failGet[*kyvernov1.ClusterPolicy](errAPI), false, errAPI},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// arrange
			c := fake.NewClientBuilder().WithScheme(newScheme(t, kyvernov1.Install)).WithObjects(tt.objects...).WithInterceptorFuncs(tt.funcs).Build()
			r := &PolicyExceptionReconciler{Client: c, LegacyMode: LegacyWrite}

			// act
			got, err := r.isClusterPolicy(context.Background(), "disallow-privileged")

			// assert
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

// The gspolex watch ignores status-only updates, so KPO's and other writers' status writes do not
// trigger reconciles of each other.
func TestSpecChanged(t *testing.T) {
	old := &policyAPI.PolicyException{ObjectMeta: metav1.ObjectMeta{Name: "app", Generation: 1, Labels: map[string]string{"a": "1"}, Annotations: map[string]string{"b": "1"}}}
	with := func(mutate func(*policyAPI.PolicyException)) *policyAPI.PolicyException {
		p := old.DeepCopy()
		mutate(p)
		return p
	}
	tests := []struct {
		name string
		new  *policyAPI.PolicyException
		want bool
	}{
		{"status only", with(func(p *policyAPI.PolicyException) { p.Status.UnresolvedPolicies = []string{"x"} }), false},
		{"generation", with(func(p *policyAPI.PolicyException) { p.Generation = 2 }), true},
		{"labels", with(func(p *policyAPI.PolicyException) { p.Labels["a"] = "2" }), true},
		{"annotations", with(func(p *policyAPI.PolicyException) { p.Annotations["b"] = "2" }), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, specChanged().Update(event.UpdateEvent{ObjectOld: old, ObjectNew: tt.new}))
		})
	}
	assert.True(t, specChanged().Create(event.CreateEvent{Object: old}), "create")
	assert.True(t, specChanged().Delete(event.DeleteEvent{Object: old}), "delete")
}

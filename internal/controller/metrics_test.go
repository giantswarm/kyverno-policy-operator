package controller

import (
	"context"
	"errors"
	"strings"
	"testing"

	policyAPI "github.com/giantswarm/policy-api/api/v1alpha1"
	"github.com/go-logr/logr"
	policiesv1 "github.com/kyverno/api/api/policies.kyverno.io/v1"
	kyvernov2 "github.com/kyverno/kyverno/api/kyverno/v2"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func managedMeta(name, source string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: "policy-exceptions",
		Labels: map[string]string{ManagedBy: ComponentName, LabelSource: source}}
}

// gspolexWithUnresolved is a gspolex whose status lists unresolved policies.
func gspolexWithUnresolved(name string, unresolved ...string) *policyAPI.PolicyException {
	return &policyAPI.PolicyException{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "policy-exceptions"},
		Status:     policyAPI.PolicyExceptionStatus{UnresolvedPolicies: unresolved},
	}
}

func TestExceptionCollector(t *testing.T) {
	s := newScheme(t, policyAPI.AddToScheme, policiesv1.Install, kyvernov2.Install)
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(
		gspolexWithUnresolved("a"),
		gspolexWithUnresolved("b", "p1", "p2"),
		gspolexWithUnresolved("c", "p1"),
		&policiesv1.PolicyException{ObjectMeta: managedMeta("a", SourceGSPolex)},
		&policiesv1.PolicyException{ObjectMeta: managedMeta("b", SourceGSPolex)},
		&policiesv1.PolicyException{ObjectMeta: managedMeta("c-migrated", "exception-recommender")},
		&kyvernov2.PolicyException{ObjectMeta: managedMeta("a", SourceGSPolex)},
		&kyvernov2.PolicyException{ObjectMeta: metav1.ObjectMeta{Name: "hand-written", Namespace: "x"}},
		// Managed but without a source label: not counted, so there is no source="" series.
		&kyvernov2.PolicyException{ObjectMeta: metav1.ObjectMeta{Name: "no-source", Namespace: "x", Labels: map[string]string{ManagedBy: ComponentName}}},
		&policiesv1.PolicyException{ObjectMeta: metav1.ObjectMeta{Name: "no-source", Namespace: "x", Labels: map[string]string{ManagedBy: ComponentName}}},
	).Build()

	collector := &ExceptionCollector{Reader: c, LegacyMode: LegacyWrite, Log: logr.Discard()}
	expected := `
# HELP kyverno_policy_operator_dual_policyexceptions Generated exceptions that exist both as kyverno.io/v2 and policies.kyverno.io PolicyExceptions.
# TYPE kyverno_policy_operator_dual_policyexceptions gauge
kyverno_policy_operator_dual_policyexceptions{source="chart-operator"} 0
kyverno_policy_operator_dual_policyexceptions{source="gspolex"} 1
# HELP kyverno_policy_operator_legacy_exceptions_enabled Whether kyverno.io/v2 PolicyExceptions are being written (1) or not (0).
# TYPE kyverno_policy_operator_legacy_exceptions_enabled gauge
kyverno_policy_operator_legacy_exceptions_enabled 1
# HELP kyverno_policy_operator_policyexceptions Generated Kyverno PolicyExceptions by API and source.
# TYPE kyverno_policy_operator_policyexceptions gauge
kyverno_policy_operator_policyexceptions{api="cel",source="chart-operator"} 0
kyverno_policy_operator_policyexceptions{api="cel",source="exception-recommender"} 1
kyverno_policy_operator_policyexceptions{api="cel",source="gspolex"} 2
kyverno_policy_operator_policyexceptions{api="legacy",source="chart-operator"} 0
kyverno_policy_operator_policyexceptions{api="legacy",source="gspolex"} 1
# HELP kyverno_policy_operator_unresolved_policy_refs Giant Swarm PolicyExceptions whose status lists a policy name that matches no CEL policy.
# TYPE kyverno_policy_operator_unresolved_policy_refs gauge
kyverno_policy_operator_unresolved_policy_refs{policy="p1"} 2
kyverno_policy_operator_unresolved_policy_refs{policy="p2"} 1
`
	if err := testutil.CollectAndCompare(collector, strings.NewReader(expected)); err != nil {
		t.Fatal(err)
	}
}

func TestExceptionCollectorLegacyListFails(t *testing.T) {
	s := runtime.NewScheme()
	if err := policiesv1.Install(s); err != nil {
		t.Fatal(err)
	}
	if err := kyvernov2.Install(s); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(
		&policiesv1.PolicyException{ObjectMeta: managedMeta("a", SourceGSPolex)},
		&kyvernov2.PolicyException{ObjectMeta: managedMeta("a", SourceGSPolex)},
	).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*kyvernov2.PolicyExceptionList); ok {
				return errors.New("legacy list failed")
			}
			return c.List(ctx, list, opts...)
		},
	}).Build()

	collector := &ExceptionCollector{Reader: c, LegacyMode: LegacyWrite, Log: logr.Discard()}
	expected := `
# HELP kyverno_policy_operator_legacy_exceptions_enabled Whether kyverno.io/v2 PolicyExceptions are being written (1) or not (0).
# TYPE kyverno_policy_operator_legacy_exceptions_enabled gauge
kyverno_policy_operator_legacy_exceptions_enabled 1
# HELP kyverno_policy_operator_policyexceptions Generated Kyverno PolicyExceptions by API and source.
# TYPE kyverno_policy_operator_policyexceptions gauge
kyverno_policy_operator_policyexceptions{api="cel",source="chart-operator"} 0
kyverno_policy_operator_policyexceptions{api="cel",source="gspolex"} 1
`
	if err := testutil.CollectAndCompare(collector, strings.NewReader(expected)); err != nil {
		t.Fatal(err)
	}
}

// When the CEL list fails, the CEL and dual gauges are left out instead of reported as 0, so
// alerts see missing data rather than no exceptions.
func TestExceptionCollectorCELListFails(t *testing.T) {
	// arrange
	c := fake.NewClientBuilder().WithScheme(newScheme(t, policiesv1.Install, kyvernov2.Install)).WithObjects(
		&policiesv1.PolicyException{ObjectMeta: managedMeta("a", SourceGSPolex)},
		&kyvernov2.PolicyException{ObjectMeta: managedMeta("a", SourceGSPolex)},
	).WithInterceptorFuncs(failList[*policiesv1.PolicyExceptionList](errors.New("CEL list failed"))).Build()
	collector := &ExceptionCollector{Reader: c, LegacyMode: LegacyWrite, Log: logr.Discard()}
	expected := `
# HELP kyverno_policy_operator_legacy_exceptions_enabled Whether kyverno.io/v2 PolicyExceptions are being written (1) or not (0).
# TYPE kyverno_policy_operator_legacy_exceptions_enabled gauge
kyverno_policy_operator_legacy_exceptions_enabled 1
# HELP kyverno_policy_operator_policyexceptions Generated Kyverno PolicyExceptions by API and source.
# TYPE kyverno_policy_operator_policyexceptions gauge
kyverno_policy_operator_policyexceptions{api="legacy",source="chart-operator"} 0
kyverno_policy_operator_policyexceptions{api="legacy",source="gspolex"} 1
`

	// act
	err := testutil.CollectAndCompare(collector, strings.NewReader(expected))

	// assert
	require.NoError(t, err)
}

// When the gspolex list fails, only the unresolved gauge is left out.
func TestExceptionCollectorGSPolexListFails(t *testing.T) {
	// arrange
	s := newScheme(t, policyAPI.AddToScheme, policiesv1.Install)
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(
		gspolexWithUnresolved("b", "p1"),
		&policiesv1.PolicyException{ObjectMeta: managedMeta("b", SourceGSPolex)},
	).WithInterceptorFuncs(failList[*policyAPI.PolicyExceptionList](errors.New("gspolex list failed"))).Build()
	collector := &ExceptionCollector{Reader: c, LegacyMode: LegacyAbsent, Log: logr.Discard()}
	expected := `
# HELP kyverno_policy_operator_legacy_exceptions_enabled Whether kyverno.io/v2 PolicyExceptions are being written (1) or not (0).
# TYPE kyverno_policy_operator_legacy_exceptions_enabled gauge
kyverno_policy_operator_legacy_exceptions_enabled 0
# HELP kyverno_policy_operator_policyexceptions Generated Kyverno PolicyExceptions by API and source.
# TYPE kyverno_policy_operator_policyexceptions gauge
kyverno_policy_operator_policyexceptions{api="cel",source="chart-operator"} 0
kyverno_policy_operator_policyexceptions{api="cel",source="gspolex"} 1
`

	// act
	err := testutil.CollectAndCompare(collector, strings.NewReader(expected))

	// assert
	require.NoError(t, err)
}

// Without the legacy CRDs only the CEL gauges are reported, each at 0 when nothing was generated.
func TestExceptionCollectorLegacyAbsent(t *testing.T) {
	s := runtime.NewScheme()
	if err := policiesv1.Install(s); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).Build()

	collector := &ExceptionCollector{Reader: c, LegacyMode: LegacyAbsent, Log: logr.Discard()}
	expected := `
# HELP kyverno_policy_operator_legacy_exceptions_enabled Whether kyverno.io/v2 PolicyExceptions are being written (1) or not (0).
# TYPE kyverno_policy_operator_legacy_exceptions_enabled gauge
kyverno_policy_operator_legacy_exceptions_enabled 0
# HELP kyverno_policy_operator_policyexceptions Generated Kyverno PolicyExceptions by API and source.
# TYPE kyverno_policy_operator_policyexceptions gauge
kyverno_policy_operator_policyexceptions{api="cel",source="chart-operator"} 0
kyverno_policy_operator_policyexceptions{api="cel",source="gspolex"} 0
`
	if err := testutil.CollectAndCompare(collector, strings.NewReader(expected)); err != nil {
		t.Fatal(err)
	}
}

// Every api and reason series exists from the start, so increase() shows 0 instead of no data.
func TestGenerationErrorsStartAtZero(t *testing.T) {
	if got := testutil.CollectAndCount(GenerationErrors); got != 8 {
		t.Errorf("got %d error series, want 8 (2 APIs x 3 reasons, and name_taken and expression_too_large for cel)", got)
	}
}

package controller_test

import (
	"fmt"

	policyAPI "github.com/giantswarm/policy-api/api/v1alpha1"
	policiesv1 "github.com/kyverno/api/api/policies.kyverno.io/v1"
	kyvernov1 "github.com/kyverno/kyverno/api/kyverno/v1"
	kyvernov2 "github.com/kyverno/kyverno/api/kyverno/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apiextv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/giantswarm/kyverno-policy-operator/internal/controller"
)

var _ = Describe("gspolex status", func() {
	const (
		legacyOnly = "status-legacy-only"
		celPolicy  = "status-cel"
		missing    = "status-missing"
	)
	var (
		r       *controller.PolicyExceptionReconciler
		gspolex *policyAPI.PolicyException
		key     types.NamespacedName
	)

	newClusterPolicy := func(name string) *kyvernov1.ClusterPolicy {
		return &kyvernov1.ClusterPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: kyvernov1.Spec{Rules: []kyvernov1.Rule{{
				Name: "require-team",
				MatchResources: kyvernov1.MatchResources{Any: kyvernov1.ResourceFilters{{
					ResourceDescription: kyvernov1.ResourceDescription{Kinds: []string{"Pod"}},
				}}},
				Validation: &kyvernov1.Validation{
					Message:    "team label required",
					RawPattern: &apiextv1.JSON{Raw: []byte(`{"metadata":{"labels":{"team":"?*"}}}`)},
				},
			}}},
		}
	}
	newValidatingPolicy := func(name string) *policiesv1.ValidatingPolicy {
		return &policiesv1.ValidatingPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Spec: policiesv1.ValidatingPolicySpec{
				MatchConstraints: &admissionregistrationv1.MatchResources{
					ResourceRules: []admissionregistrationv1.NamedRuleWithOperations{{
						RuleWithOperations: admissionregistrationv1.RuleWithOperations{
							Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create},
							Rule:       admissionregistrationv1.Rule{APIGroups: []string{""}, APIVersions: []string{"v1"}, Resources: []string{"pods"}},
						},
					}},
				},
				Validations: []admissionregistrationv1.Validation{{Expression: "true"}},
			},
		}
	}
	reconcile := func() {
		GinkgoHelper()
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
		Expect(err).NotTo(HaveOccurred())
	}
	live := func() *policyAPI.PolicyException {
		GinkgoHelper()
		var got policyAPI.PolicyException
		Expect(k8sClient.Get(ctx, key, &got)).To(Succeed())
		return &got
	}
	resolved := func() *metav1.Condition {
		return meta.FindStatusCondition(live().Status.Conditions, policyAPI.PolicyExceptionPoliciesResolved)
	}

	BeforeEach(func() {
		r = &controller.PolicyExceptionReconciler{
			Client:                k8sClient,
			Scheme:                scheme.Scheme,
			DestinationNamespaces: []string{"default"},
			MaxJitterPercent:      maxJitterPercent,
			LegacyMode:            controller.LegacyWrite,
		}
		gspolex = &policyAPI.PolicyException{
			ObjectMeta: metav1.ObjectMeta{Name: "status-gspolex", Namespace: "default"},
			Spec: policyAPI.PolicyExceptionSpec{
				Policies: []string{legacyOnly},
				Targets:  []policyAPI.Target{{Kind: "Pod", Namespaces: []string{"default"}, Names: []string{"app"}}},
			},
		}
		key = client.ObjectKeyFromObject(gspolex)
		clusterPolicy := newClusterPolicy(legacyOnly)
		Expect(k8sClient.Create(ctx, clusterPolicy)).To(Succeed())
		Expect(k8sClient.Create(ctx, gspolex)).To(Succeed())
		DeferCleanup(func() {
			_ = k8sClient.Delete(ctx, gspolex)
			_ = k8sClient.Delete(ctx, clusterPolicy)
			_ = k8sClient.Delete(ctx, &kyvernov2.PolicyException{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}})
			_ = k8sClient.Delete(ctx, &policiesv1.PolicyException{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}})
		})
	})

	It("reports NotMigrated for a policy that is only a ClusterPolicy", func() {
		reconcile()

		got := live()
		Expect(got.Status.ObservedGeneration).To(Equal(got.Generation))
		Expect(got.Status.UnresolvedPolicies).To(Equal([]string{legacyOnly}))
		condition := resolved()
		Expect(condition).NotTo(BeNil())
		Expect(condition.Status).To(Equal(metav1.ConditionFalse))
		Expect(condition.Reason).To(Equal(policyAPI.ReasonNotMigrated))
		Expect(condition.Message).To(ContainSubstring(legacyOnly))
		Expect(condition.ObservedGeneration).To(Equal(got.Generation))
		Expect(got.Annotations).NotTo(HaveKey("policy.giantswarm.io/unresolved-policies"))
	})

	It("reports PolicyNotFound over NotMigrated and names both", func() {
		gspolex.Spec.Policies = []string{legacyOnly, missing}
		Expect(k8sClient.Update(ctx, gspolex)).To(Succeed())

		reconcile()

		Expect(live().Status.UnresolvedPolicies).To(Equal([]string{legacyOnly, missing}))
		condition := resolved()
		Expect(condition.Reason).To(Equal(policyAPI.ReasonPolicyNotFound))
		Expect(condition.Message).To(And(ContainSubstring(legacyOnly), ContainSubstring(missing)))
	})

	It("reports Resolved and clears unresolvedPolicies once a CEL policy exists", func() {
		reconcile()
		Expect(live().Status.UnresolvedPolicies).NotTo(BeEmpty())

		vpol := newValidatingPolicy(legacyOnly)
		Expect(k8sClient.Create(ctx, vpol)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, vpol) })
		reconcile()

		Expect(live().Status.UnresolvedPolicies).To(BeEmpty())
		condition := resolved()
		Expect(condition.Status).To(Equal(metav1.ConditionTrue))
		Expect(condition.Reason).To(Equal(policyAPI.ReasonResolved))
	})

	It("follows a spec change with a new observedGeneration", func() {
		reconcile()
		gspolex = live()
		gspolex.Spec.Policies = []string{celPolicy}
		Expect(k8sClient.Update(ctx, gspolex)).To(Succeed())
		vpol := newValidatingPolicy(celPolicy)
		Expect(k8sClient.Create(ctx, vpol)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, vpol) })

		reconcile()

		got := live()
		Expect(got.Generation).To(BeNumerically(">", 1))
		Expect(got.Status.ObservedGeneration).To(Equal(got.Generation))
		Expect(resolved().ObservedGeneration).To(Equal(got.Generation))
		Expect(resolved().Reason).To(Equal(policyAPI.ReasonResolved))
	})

	It("lists the target kinds the CEL exception leaves out, and clears them once fixed", func() {
		gspolex = live()
		gspolex.Spec.Targets = append(gspolex.Spec.Targets, policyAPI.Target{Kind: "Pod/exec", Namespaces: []string{"default"}, Names: []string{"app"}})
		Expect(k8sClient.Update(ctx, gspolex)).To(Succeed())
		reconcile()
		Expect(live().Status.UnsupportedTargetKinds).To(Equal([]string{"Pod/exec"}))

		gspolex = live()
		gspolex.Spec.Targets = gspolex.Spec.Targets[:1]
		Expect(k8sClient.Update(ctx, gspolex)).To(Succeed())
		reconcile()
		Expect(live().Status.UnsupportedTargetKinds).To(BeEmpty())
	})

	It("writes no CEL exception whose match condition is over the size limit, and removes the old one", func() {
		translated := func() *metav1.Condition {
			return meta.FindStatusCondition(live().Status.Conditions, policyAPI.PolicyExceptionTargetsTranslated)
		}
		reconcile()
		Expect(k8sClient.Get(ctx, key, &policiesv1.PolicyException{})).To(Succeed())
		Expect(translated().Reason).To(Equal(policyAPI.ReasonTranslated))

		gspolex = live()
		names := make([]string, 0, 2000)
		for i := range 2000 {
			names = append(names, fmt.Sprintf("a-workload-name-prefix-long-enough-to-matter-%04d-*", i))
		}
		gspolex.Spec.Targets = []policyAPI.Target{{Kind: "Pod", Namespaces: []string{"default"}, Names: names, Match: policyAPI.TargetMatchExact}}
		Expect(k8sClient.Update(ctx, gspolex)).To(Succeed())
		reconcile()
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, key, &policiesv1.PolicyException{}))).To(BeTrue())
		Expect(translated().Status).To(Equal(metav1.ConditionFalse))
		Expect(translated().Reason).To(Equal(controller.ReasonExpressionTooLarge))

		gspolex = live()
		gspolex.Spec.Targets = []policyAPI.Target{{Kind: "Pod", Namespaces: []string{"default"}, Names: []string{"app"}}}
		Expect(k8sClient.Update(ctx, gspolex)).To(Succeed())
		reconcile()
		Expect(k8sClient.Get(ctx, key, &policiesv1.PolicyException{})).To(Succeed())
		Expect(translated().Reason).To(Equal(policyAPI.ReasonTranslated))
	})

	It("does not write when nothing changed", func() {
		reconcile()
		before := live()

		reconcile()

		after := live()
		Expect(after.ResourceVersion).To(Equal(before.ResourceVersion))
		Expect(resolved().LastTransitionTime).To(Equal(meta.FindStatusCondition(before.Status.Conditions, policyAPI.PolicyExceptionPoliciesResolved).LastTransitionTime))
	})

	It("keeps a Migrated condition written by another field manager", func() {
		migrated := map[string]any{
			"type":               policyAPI.PolicyExceptionMigrated,
			"status":             string(metav1.ConditionFalse),
			"reason":             policyAPI.ReasonMigrationLossy,
			"message":            "left out a subresource",
			"lastTransitionTime": metav1.Now().UTC().Format("2006-01-02T15:04:05Z"),
			"observedGeneration": int64(1),
		}
		u := &unstructured.Unstructured{Object: map[string]any{"status": map[string]any{"conditions": []any{migrated}}}}
		u.SetGroupVersionKind(policyAPI.GroupVersion.WithKind("PolicyException"))
		u.SetName(key.Name)
		u.SetNamespace(key.Namespace)
		Expect(k8sClient.Status().Apply(ctx, client.ApplyConfigurationFromUnstructured(u), client.FieldOwner("exception-recommender-status"), client.ForceOwnership)).To(Succeed())

		reconcile()
		// A second, changed write must not drop it either.
		gspolex = live()
		gspolex.Spec.Policies = []string{missing}
		Expect(k8sClient.Update(ctx, gspolex)).To(Succeed())
		reconcile()

		conditions := live().Status.Conditions
		Expect(meta.FindStatusCondition(conditions, policyAPI.PolicyExceptionPoliciesResolved).Reason).To(Equal(policyAPI.ReasonPolicyNotFound))
		foreign := meta.FindStatusCondition(conditions, policyAPI.PolicyExceptionMigrated)
		Expect(foreign).NotTo(BeNil())
		Expect(foreign.Reason).To(Equal(policyAPI.ReasonMigrationLossy))
		Expect(foreign.Message).To(Equal("left out a subresource"))
	})

	It("writes the status under its own field manager", func() {
		reconcile()

		var managers []string
		for _, entry := range live().ManagedFields {
			if entry.Subresource == "status" {
				managers = append(managers, entry.Manager)
			}
		}
		Expect(managers).To(ConsistOf(controller.StatusFieldManager))
	})
})

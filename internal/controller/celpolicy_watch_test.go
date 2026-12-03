package controller_test

import (
	"context"
	"time"

	policyAPI "github.com/giantswarm/policy-api/api/v1alpha1"
	policiesv1 "github.com/kyverno/api/api/policies.kyverno.io/v1"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/giantswarm/kyverno-policy-operator/internal/controller"
)

// Runs the PolicyException controller in a manager, so the test goes through the real watches:
// creating or deleting a CEL policy refreshes the gspolexes that name it, long before the
// periodic requeue.
var _ = Describe("CEL policy watch", func() {
	It("refreshes the CEL exception and status when a CEL policy is created or deleted", func() {
		mgr, err := ctrl.NewManager(cfg, ctrl.Options{
			Scheme:  scheme.Scheme,
			Metrics: metricsserver.Options{BindAddress: "0"},
			// Several tests run a manager with the PolicyException controller.
			Controller: config.Controller{SkipNameValidation: ptr.To(true)},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect((&controller.PolicyExceptionReconciler{
			Client:                mgr.GetClient(),
			Scheme:                mgr.GetScheme(),
			DestinationNamespaces: []string{"default"},
			MaxJitterPercent:      maxJitterPercent,
			LegacyMode:            controller.LegacyAbsent,
		}).SetupWithManager(mgr)).To(Succeed())
		mgrCtx, stop := context.WithCancel(context.Background())
		DeferCleanup(stop)
		go func() {
			defer GinkgoRecover()
			Expect(mgr.Start(mgrCtx)).To(Succeed())
		}()

		gspolex := &policyAPI.PolicyException{
			ObjectMeta: metav1.ObjectMeta{Name: "watch-cel-gspolex", Namespace: "default"},
			Spec: policyAPI.PolicyExceptionSpec{
				Policies: []string{"watch-cel-policy"},
				Targets:  []policyAPI.Target{{Kind: "Pod", Namespaces: []string{"default"}, Names: []string{"app"}}},
			},
		}
		key := types.NamespacedName{Namespace: "default", Name: gspolex.Name}
		Expect(k8sClient.Create(ctx, gspolex)).To(Succeed())
		DeferCleanup(func() {
			_ = k8sClient.Delete(ctx, gspolex)
			_ = k8sClient.Delete(ctx, &policiesv1.PolicyException{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}})
		})

		reason := func() string {
			var live policyAPI.PolicyException
			if err := k8sClient.Get(ctx, key, &live); err != nil {
				return ""
			}
			condition := meta.FindStatusCondition(live.Status.Conditions, policyAPI.PolicyExceptionPoliciesResolved)
			if condition == nil {
				return ""
			}
			return condition.Reason
		}
		Eventually(reason, 10*time.Second).Should(Equal(policyAPI.ReasonPolicyNotFound))

		vpol := &policiesv1.ValidatingPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "watch-cel-policy"},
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
		Expect(k8sClient.Create(ctx, vpol)).To(Succeed())
		DeferCleanup(func() { _ = k8sClient.Delete(ctx, vpol) })
		Eventually(reason, 10*time.Second).Should(Equal(policyAPI.ReasonResolved))

		Expect(k8sClient.Delete(ctx, vpol)).To(Succeed())
		Eventually(reason, 10*time.Second).Should(Equal(policyAPI.ReasonPolicyNotFound))
	})
})

/*
Copyright 2023.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"errors"
	"slices"

	policyAPI "github.com/giantswarm/policy-api/api/v1alpha1"
	policiesv1 "github.com/kyverno/api/api/policies.kyverno.io/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	kyvernov1 "github.com/kyverno/kyverno/api/kyverno/v1"
	kyvernov2 "github.com/kyverno/kyverno/api/kyverno/v2"
	kubeutils "github.com/kyverno/kyverno/pkg/utils/kube"

	"github.com/go-logr/logr"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/giantswarm/kyverno-policy-operator/internal/utils"
)

const (
	KindDeployment = "Deployment"
	KindReplicaSet = "ReplicaSet"
	KindCronJob    = "CronJob"
	KindJob        = "Job"
	KindPod        = "Pod"
)

// PolicyExceptionReconciler reconciles a PolicyException object
type PolicyExceptionReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	Log    logr.Logger
	// DestinationNamespaces lists the namespaces whose gspolexes are reconciled. Empty means every
	// namespace. The Kyverno PolicyExceptions are written next to their gspolex.
	DestinationNamespaces []string
	// CELOnlyNamespaces lists the namespaces whose gspolexes get only a policies.kyverno.io
	// PolicyException, and no kyverno.io/v2 one.
	CELOnlyNamespaces []string
	Background        bool
	MaxJitterPercent  int
	LegacyMode        LegacyMode
}

//+kubebuilder:rbac:groups=policy.giantswarm.io,resources=policyexceptions,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=policy.giantswarm.io,resources=policyexceptions/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=policy.giantswarm.io,resources=policyexceptions/finalizers,verbs=update
//+kubebuilder:rbac:groups=policies.kyverno.io,resources=policyexceptions,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=policies.kyverno.io,resources=validatingpolicies;mutatingpolicies;imagevalidatingpolicies,verbs=get;list;watch
//+kubebuilder:rbac:groups=kyverno.io,resources=policyexceptions,verbs=get;list;watch;create;update;patch;delete

func (r *PolicyExceptionReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx).WithValues("gspolex", req.NamespacedName)
	_ = r.Log.WithValues("policyexception", req.NamespacedName)

	var gsPolicyException policyAPI.PolicyException

	if err := r.Get(ctx, req.NamespacedName, &gsPolicyException); err != nil {
		// Error fetching the report

		// Check if the PolicyException was deleted
		if apierrors.IsNotFound(err) {
			// Ignore
			return ctrl.Result{}, nil
		}

		log.Log.Error(err, "unable to fetch PolicyException")
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// The exceptions are written next to the gspolex, which owns them. A gspolex outside the
	// destination namespaces is left alone, and so are the exceptions it may have from before.
	namespace := gsPolicyException.Namespace
	if len(r.DestinationNamespaces) > 0 && !slices.Contains(r.DestinationNamespaces, namespace) {
		logger.Info("gspolex is not in a destination namespace, skipping", "destinationNamespaces", r.DestinationNamespaces)
		return ctrl.Result{}, nil
	}

	// Run both paths even if one fails: the legacy exception is what protects clusters today.
	unresolved, tooLarge, celErr := r.reconcileCEL(ctx, &gsPolicyException, namespace)
	if celErr != nil {
		logger.Error(celErr, "CEL reconciliation failed")
	}
	legacyErr := r.reconcileLegacy(ctx, &gsPolicyException, namespace)
	if legacyErr != nil {
		logger.Error(legacyErr, "legacy reconciliation failed")
	}
	// The status comes last, so a failed status write never holds up an exception.
	var statusErr error
	if celErr == nil {
		statusErr = r.writeStatus(ctx, &gsPolicyException, unresolved, tooLarge)
	}
	if celErr != nil || legacyErr != nil || statusErr != nil {
		return ctrl.Result{}, errors.Join(celErr, legacyErr, statusErr)
	}

	return utils.JitterRequeue(DefaultRequeueDuration, r.MaxJitterPercent, r.Log), nil
}

// generateExceptionKinds returns the target kind and the kinds its controller creates: ReplicaSets
// for a Deployment, Jobs for a CronJob, and Pods for anything but a Pod. The kind may use Kyverno's
// "version/Kind" or "group/version/Kind" format; it is kept as written, and the derived kinds are
// plain kinds. Any kind other than exactly "Pod", such as "Pod/exec", adds Pods, as before.
func generateExceptionKinds(resourceKind string) []string {
	exceptionKinds := []string{resourceKind}
	_, _, kind, _ := kubeutils.ParseKindSelector(resourceKind)

	switch kind {
	case KindDeployment:
		exceptionKinds = append(exceptionKinds, KindReplicaSet)
	case KindCronJob:
		exceptionKinds = append(exceptionKinds, KindJob)
	}

	if resourceKind != KindPod {
		exceptionKinds = append(exceptionKinds, KindPod)
	}

	return exceptionKinds
}

// SetupWithManager sets up the controller with the Manager.
func (r *PolicyExceptionReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).
		For(&policyAPI.PolicyException{}, builder.WithPredicates(specChanged())).
		Owns(&policiesv1.PolicyException{})
	if PlanStartup(r.LegacyMode, false, nil).LegacyWatches {
		// No predicate: status.autogen changes do not bump the ClusterPolicy's generation.
		b = b.Owns(&kyvernov2.PolicyException{}).
			Watches(&kyvernov1.ClusterPolicy{}, handler.EnqueueRequestsFromMapFunc(r.gspolexesForPolicy))
	}
	kinds, err := servedCELPolicyKinds(mgr.GetRESTMapper())
	if err != nil {
		return err
	}
	// Only whether a CEL policy exists matters, so updates are ignored.
	existence := predicate.Funcs{UpdateFunc: func(event.UpdateEvent) bool { return false }}
	watched := make([]string, 0, len(kinds))
	for _, k := range kinds {
		b = b.Watches(k.new(), handler.EnqueueRequestsFromMapFunc(r.gspolexesForPolicy), builder.WithPredicates(existence))
		watched = append(watched, k.kind)
	}
	mgr.GetLogger().Info("watching CEL policy kinds; kinds the API server does not serve are not watched until a restart", "kinds", watched)
	return b.Complete(r)
}

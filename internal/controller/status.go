package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"

	policyAPI "github.com/giantswarm/policy-api/api/v1alpha1"
	kyvernov1 "github.com/kyverno/kyverno/api/kyverno/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

// StatusFieldManager is the server-side apply field manager KPO writes the gspolex status with.
// It owns observedGeneration, unresolvedPolicies, unsupportedTargetKinds and the PoliciesResolved
// and TargetsTranslated conditions; other writers own the rest, such as the Migrated condition.
const StatusFieldManager = "kyverno-policy-operator-status"

// policiesStatus is the part of the gspolex status KPO writes.
type policiesStatus struct {
	ObservedGeneration     int64              `json:"observedGeneration"`
	UnresolvedPolicies     []string           `json:"unresolvedPolicies,omitempty"`
	UnsupportedTargetKinds []string           `json:"unsupportedTargetKinds,omitempty"`
	Conditions             []metav1.Condition `json:"conditions"`
}

// policiesResolvedCondition reports the listed policies that match no CEL policy. PolicyNotFound,
// a name that matches no policy at all, wins over NotMigrated, a name that matches only a legacy
// ClusterPolicy. The message names the policies for each.
func policiesResolvedCondition(notFound, notMigrated []string, generation int64) metav1.Condition {
	condition := metav1.Condition{
		Type:               policyAPI.PolicyExceptionPoliciesResolved,
		Status:             metav1.ConditionTrue,
		Reason:             policyAPI.ReasonResolved,
		Message:            "Every policy matches a CEL policy.",
		ObservedGeneration: generation,
	}
	var messages []string
	if len(notFound) > 0 {
		messages = append(messages, "No policy matches "+strings.Join(notFound, ", ")+".")
	}
	if len(notMigrated) > 0 {
		messages = append(messages, "Only a legacy ClusterPolicy matches "+strings.Join(notMigrated, ", ")+".")
	}
	switch {
	case len(notFound) > 0:
		condition.Status, condition.Reason = metav1.ConditionFalse, policyAPI.ReasonPolicyNotFound
	case len(notMigrated) > 0:
		condition.Status, condition.Reason = metav1.ConditionFalse, policyAPI.ReasonNotMigrated
	default:
		return condition
	}
	condition.Message = strings.Join(messages, " ")
	return condition
}

// ReasonExpressionTooLarge is the TargetsTranslated reason when the targets make a match condition
// over MaxExpressionSize, so no CEL exception is written.
const ReasonExpressionTooLarge = "ExpressionTooLarge"

// targetsTranslatedCondition reports whether the CEL exception expresses every target. A match
// condition over the size limit, which leaves no CEL exception at all, wins over unsupported kinds.
func targetsTranslatedCondition(unsupported []string, tooLarge int, generation int64) metav1.Condition {
	condition := metav1.Condition{
		Type:               policyAPI.PolicyExceptionTargetsTranslated,
		Status:             metav1.ConditionTrue,
		Reason:             policyAPI.ReasonTranslated,
		Message:            "Every target is in the CEL PolicyException.",
		ObservedGeneration: generation,
	}
	switch {
	case tooLarge > 0:
		condition.Status, condition.Reason = metav1.ConditionFalse, ReasonExpressionTooLarge
		condition.Message = fmt.Sprintf("The targets make a CEL expression of %d characters, over the limit of %d, so no CEL PolicyException is written. Split the targets over several PolicyExceptions.", tooLarge, MaxExpressionSize)
	case len(unsupported) > 0:
		condition.Status, condition.Reason = metav1.ConditionFalse, policyAPI.ReasonUnsupportedKind
		condition.Message = "The CEL PolicyException leaves out the kinds " + strings.Join(unsupported, ", ") + "."
	}
	return condition
}

// conditionCurrent reports whether the live conditions already hold want.
func conditionCurrent(conditions []metav1.Condition, want metav1.Condition) bool {
	live := meta.FindStatusCondition(conditions, want.Type)
	return live != nil && live.Status == want.Status && live.Reason == want.Reason &&
		live.Message == want.Message && live.ObservedGeneration == want.ObservedGeneration
}

// withTransitionTime sets the condition's lastTransitionTime: kept from the live condition when the
// status did not change, now otherwise.
func withTransitionTime(conditions []metav1.Condition, condition metav1.Condition) metav1.Condition {
	condition.LastTransitionTime = metav1.Now()
	if live := meta.FindStatusCondition(conditions, condition.Type); live != nil && live.Status == condition.Status {
		condition.LastTransitionTime = live.LastTransitionTime
	}
	return condition
}

// writeStatus writes observedGeneration, unresolvedPolicies, unsupportedTargetKinds and the
// PoliciesResolved and TargetsTranslated conditions of a gspolex with server-side apply, leaving
// the status fields of other field managers alone. unresolved are the listed policies that match no
// CEL policy, and tooLarge is the size of a match condition over the limit, or 0. Nothing is written
// when the status is already up to date. A missing status subresource, as with an older CRD, is
// only logged: the periodic requeue retries it.
func (r *PolicyExceptionReconciler) writeStatus(ctx context.Context, gspolex *policyAPI.PolicyException, unresolved []string, tooLarge int) error {
	logger := log.FromContext(ctx).WithValues("gspolex", client.ObjectKeyFromObject(gspolex))

	var notFound, notMigrated []string
	for _, name := range unresolved {
		legacy, err := r.isClusterPolicy(ctx, name)
		if err != nil {
			logger.Error(err, "failed to look up ClusterPolicy for the status", "policy", name)
			return err
		}
		if legacy {
			notMigrated = append(notMigrated, name)
		} else {
			notFound = append(notFound, name)
		}
	}

	unsupported := unsupportedTargetKinds(gspolex.Spec.Targets)
	condition := policiesResolvedCondition(notFound, notMigrated, gspolex.Generation)
	translated := targetsTranslatedCondition(unsupported, tooLarge, gspolex.Generation)
	live := gspolex.Status.Conditions
	if conditionCurrent(live, condition) && conditionCurrent(live, translated) &&
		gspolex.Status.ObservedGeneration == gspolex.Generation &&
		slices.Equal(gspolex.Status.UnresolvedPolicies, unresolved) &&
		slices.Equal(gspolex.Status.UnsupportedTargetKinds, unsupported) {
		logger.V(1).Info("status unchanged")
		return nil
	}

	status, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&policiesStatus{
		ObservedGeneration:     gspolex.Generation,
		UnresolvedPolicies:     unresolved,
		UnsupportedTargetKinds: unsupported,
		Conditions:             []metav1.Condition{withTransitionTime(live, condition), withTransitionTime(live, translated)},
	})
	if err != nil {
		return err
	}
	u := &unstructured.Unstructured{Object: map[string]any{"status": status}}
	u.SetGroupVersionKind(policyAPI.GroupVersion.WithKind("PolicyException"))
	u.SetName(gspolex.Name)
	u.SetNamespace(gspolex.Namespace)

	err = r.Status().Apply(ctx, client.ApplyConfigurationFromUnstructured(u), client.FieldOwner(StatusFieldManager), client.ForceOwnership)
	switch {
	case err == nil:
		logger.Info("status updated", "reason", condition.Reason, "targetsTranslated", translated.Reason, "unresolvedPolicies", unresolved, "unsupportedTargetKinds", unsupported)
		return nil
	case apierrors.IsNotFound(err):
		logger.Info("status not written: the gspolex is gone or its CRD has no status subresource", "error", err.Error())
		return nil
	default:
		logger.Error(err, "failed to write status")
		return err
	}
}

// isClusterPolicy reports whether a legacy ClusterPolicy with the given name exists.
func (r *PolicyExceptionReconciler) isClusterPolicy(ctx context.Context, name string) (bool, error) {
	if r.LegacyMode == LegacyAbsent {
		return false, nil
	}
	err := r.Get(ctx, types.NamespacedName{Name: name}, &kyvernov1.ClusterPolicy{})
	switch {
	case err == nil:
		return true, nil
	case apierrors.IsNotFound(err), meta.IsNoMatchError(err), runtime.IsNotRegisteredError(err):
		return false, nil
	default:
		return false, fmt.Errorf("looking up ClusterPolicy %q: %w", name, err)
	}
}

// specChanged passes creates and deletes, and updates that change the generation, labels or
// annotations, so status writes, by KPO or by another writer, do not trigger a reconcile.
func specChanged() predicate.Predicate {
	return predicate.Or(predicate.GenerationChangedPredicate{}, predicate.LabelChangedPredicate{}, predicate.AnnotationChangedPredicate{})
}

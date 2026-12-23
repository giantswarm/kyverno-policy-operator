package controller

import (
	"context"
	"time"

	policyAPI "github.com/giantswarm/policy-api/api/v1alpha1"
	"github.com/go-logr/logr"
	policiesv1 "github.com/kyverno/api/api/policies.kyverno.io/v1"
	kyvernov2 "github.com/kyverno/kyverno/api/kyverno/v2"
	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	APILegacy = "legacy"
	APICEL    = "cel"
)

var GenerationErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "kyverno_policy_operator_generation_errors_total",
	Help: "Errors writing or deleting generated Kyverno PolicyExceptions.",
}, []string{"api", "reason"})

// sources are the policy.giantswarm.io/source values the gauges always report, with 0 when they
// found none, so dashboards show 0 instead of no data. Other sources, such as exceptions written by
// older operator versions, only show up while they have exceptions.
var sources = []string{SourceGSPolex, SourceChartOperator}

func init() {
	// Start every error series at 0, so increase() and rate() show 0 instead of no data.
	for _, api := range []string{APILegacy, APICEL} {
		for _, reason := range []string{"lookup_failed", "apply_failed", "delete_failed"} {
			GenerationErrors.WithLabelValues(api, reason)
		}
	}
	// Only CEL exceptions refuse to change an object KPO did not create, or a match condition over
	// CEL's size limit.
	GenerationErrors.WithLabelValues(APICEL, "name_taken")
	GenerationErrors.WithLabelValues(APICEL, "expression_too_large")
}

// zeroCounts returns a count of 0 for every source.
func zeroCounts() map[string]int {
	counts := make(map[string]int, len(sources))
	for _, source := range sources {
		counts[source] = 0
	}
	return counts
}

var (
	exceptionsDesc = prometheus.NewDesc("kyverno_policy_operator_policyexceptions",
		"Generated Kyverno PolicyExceptions by API and source.", []string{"api", "source"}, nil)
	dualDesc = prometheus.NewDesc("kyverno_policy_operator_dual_policyexceptions",
		"Generated exceptions that exist both as kyverno.io/v2 and policies.kyverno.io PolicyExceptions.", []string{"source"}, nil)
	legacyEnabledDesc = prometheus.NewDesc("kyverno_policy_operator_legacy_exceptions_enabled",
		"Whether kyverno.io/v2 PolicyExceptions are being written (1) or not (0).", nil, nil)
	unresolvedDesc = prometheus.NewDesc("kyverno_policy_operator_unresolved_policy_refs",
		"Giant Swarm PolicyExceptions whose status lists a policy name that matches no CEL policy.", []string{"policy"}, nil)
)

// ExceptionCollector computes the exception gauges at scrape time from the labelled objects KPO
// generated, so the numbers stay correct across restarts.
type ExceptionCollector struct {
	Reader     client.Reader
	LegacyMode LegacyMode
	Log        logr.Logger
}

func (c *ExceptionCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- exceptionsDesc
	ch <- dualDesc
	ch <- legacyEnabledDesc
	ch <- unresolvedDesc
}

func (c *ExceptionCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	managed := client.MatchingLabels{ManagedBy: ComponentName}

	legacyEnabled := 0.0
	if c.LegacyMode == LegacyWrite {
		legacyEnabled = 1
	}
	ch <- prometheus.MustNewConstMetric(legacyEnabledDesc, prometheus.GaugeValue, legacyEnabled)

	// Dual exceptions are only counted, and reported as 0, once the legacy list succeeded.
	legacyKeys := map[types.NamespacedName]bool{}
	legacyListed := false
	if c.LegacyMode != LegacyAbsent {
		var legacy kyvernov2.PolicyExceptionList
		if err := c.Reader.List(ctx, &legacy, managed); err != nil {
			// Skip only the legacy gauges; the CEL ones do not depend on them.
			c.Log.Error(err, "unable to list kyverno.io PolicyExceptions for metrics")
		} else {
			legacyListed = true
			counts := zeroCounts()
			for _, p := range legacy.Items {
				// An exception without a source label is not counted, so no source="" series appears.
				if p.Labels[LabelSource] == "" {
					continue
				}
				counts[p.Labels[LabelSource]]++
				legacyKeys[types.NamespacedName{Namespace: p.Namespace, Name: p.Name}] = true
			}
			for source, n := range counts {
				ch <- prometheus.MustNewConstMetric(exceptionsDesc, prometheus.GaugeValue, float64(n), APILegacy, source)
			}
		}
	}

	var gspolexes policyAPI.PolicyExceptionList
	if err := c.Reader.List(ctx, &gspolexes); err != nil {
		c.Log.Error(err, "unable to list Giant Swarm PolicyExceptions for metrics")
	} else {
		unresolved := map[string]int{}
		for _, p := range gspolexes.Items {
			for _, name := range p.Status.UnresolvedPolicies {
				unresolved[name]++
			}
		}
		for name, n := range unresolved {
			ch <- prometheus.MustNewConstMetric(unresolvedDesc, prometheus.GaugeValue, float64(n), name)
		}
	}

	var cel policiesv1.PolicyExceptionList
	if err := c.Reader.List(ctx, &cel, managed); err != nil {
		c.Log.Error(err, "unable to list policies.kyverno.io PolicyExceptions for metrics")
		return
	}
	counts, dual := zeroCounts(), map[string]int{}
	if legacyListed {
		dual = zeroCounts()
	}
	for _, p := range cel.Items {
		source := p.Labels[LabelSource]
		if source == "" {
			continue
		}
		counts[source]++
		if legacyKeys[types.NamespacedName{Namespace: p.Namespace, Name: p.Name}] {
			dual[source]++
		}
	}
	for source, n := range counts {
		ch <- prometheus.MustNewConstMetric(exceptionsDesc, prometheus.GaugeValue, float64(n), APICEL, source)
	}
	for source, n := range dual {
		ch <- prometheus.MustNewConstMetric(dualDesc, prometheus.GaugeValue, float64(n), source)
	}
}

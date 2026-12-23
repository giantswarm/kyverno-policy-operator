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

package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.

	kyvernov1 "github.com/kyverno/kyverno/api/kyverno/v1"

	policiesv1 "github.com/kyverno/api/api/policies.kyverno.io/v1"

	policyAPI "github.com/giantswarm/policy-api/api/v1alpha1"

	"github.com/giantswarm/kyverno-policy-operator/internal/controller"
	"github.com/giantswarm/kyverno-policy-operator/internal/utils"

	kyvernov2 "github.com/kyverno/kyverno/api/kyverno/v2"

	_ "k8s.io/client-go/plugin/pkg/client/auth"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
	"sigs.k8s.io/controller-runtime/pkg/metrics/server"
	//+kubebuilder:scaffold:imports
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(kyvernov2.Install(scheme))
	utilruntime.Must(kyvernov1.Install(scheme))
	utilruntime.Must(policiesv1.Install(scheme))
	utilruntime.Must(policyAPI.AddToScheme(scheme))
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	//+kubebuilder:scaffold:scheme
}

func main() {
	var metricsAddr string
	var enableLeaderElection bool
	var probeAddr string
	var destinationNamespace string
	var celOnlyNamespace string
	var backgroundMode bool
	var polmanEnabled bool
	var chartOperatorExceptionKinds []string
	var maxJitterPercent int
	var legacyExceptions bool
	policyCache := controller.NewPolicyCache()

	// Flags
	flag.StringVar(&destinationNamespace, "destination-namespace", "",
		"Comma-separated namespaces whose Giant Swarm PolicyExceptions are reconciled. The Kyverno PolicyExceptions are written next to each Giant Swarm PolicyException. PolicyManifests are written to the first namespace.")
	flag.StringVar(&celOnlyNamespace, "cel-only-namespaces", "",
		"Comma-separated namespaces whose Giant Swarm PolicyExceptions get only a policies.kyverno.io PolicyException. A kyverno.io/v2 PolicyException generated for them before is deleted. --legacy-exceptions=false does this for every namespace.")
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "The address the metric endpoint binds to.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	opts := zap.Options{
		Development: false,
	}
	flag.BoolVar(&backgroundMode, "background-mode", false,
		"Enable background mode on the generated kyverno.io/v2 PolicyExceptions. If true, failing resources have a status of 'skip' in reports, instead of 'fail'. Has no effect on policies.kyverno.io PolicyExceptions. Defaults to false.",
	)
	flag.BoolVar(&polmanEnabled, "enable-policy-manifests", false, "Enable PolicyManifests reconciliation.")
	flag.Func("chart-operator-exception-kinds",
		"A comma-separated list of kinds to be excluded from custom ClusterPolicies. This lets the chart-operator ServiceAccount to create protected objects.",
		func(input string) error {
			items := strings.Split(input, ",")

			chartOperatorExceptionKinds = append(chartOperatorExceptionKinds, items...)

			return nil
		})
	flag.IntVar(&maxJitterPercent, "max-jitter-percent", 10, "Spreads out re-queue interval by +/- this amount to spread load.")
	flag.BoolVar(&legacyExceptions, "legacy-exceptions", true,
		"Write kyverno.io/v2 PolicyExceptions next to the policies.kyverno.io ones. When false, the kyverno.io/v2 PolicyExceptions generated from Giant Swarm PolicyExceptions and the legacy chart-operator bypass are deleted; those generated from PolicyManifests are not. Ignored when the kyverno.io CRDs are not installed.")
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	destinationNamespaces := utils.ParseNamespaces(destinationNamespace)
	if len(destinationNamespaces) == 0 {
		fmt.Println("Error: The destination-namespace flag is required")
		os.Exit(2) // The flag package uses 2 as the exit code when the program is terminated due to a flag parsing error
	}
	celOnlyNamespaces := utils.ParseNamespaces(celOnlyNamespace)

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	for _, ns := range celOnlyNamespaces {
		if !slices.Contains(destinationNamespaces, ns) {
			setupLog.Info("cel-only namespace is not a destination namespace, so it has no effect", "namespace", ns)
		}
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                server.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "71f505ec.giantswarm.io",
		// LeaderElectionReleaseOnCancel defines if the leader should step down voluntarily
		// when the Manager ends. This requires the binary to immediately end when the
		// Manager is stopped, otherwise, this setting is unsafe. Setting this significantly
		// speeds up voluntary leader transitions as the new leader don't have to wait
		// LeaseDuration time first.
		//
		// In the default scaffold provided, the program ends immediately after
		// the manager stops, so would be fine to enable this option. However,
		// if you are doing or is intended to do any operation such as perform cleanups
		// after the manager stops then its usage might be unsafe.
		// LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	legacyMode, err := controller.DetectLegacyMode(mgr.GetRESTMapper(), legacyExceptions)
	if err != nil {
		setupLog.Error(err, "unable to detect Kyverno legacy CRDs")
		os.Exit(1)
	}
	setupLog.Info("legacy PolicyExceptions", "mode", legacyMode, "celOnlyNamespaces", celOnlyNamespaces)
	setupLog.Info("reconciling Giant Swarm PolicyExceptions", "destinationNamespaces", destinationNamespaces)
	startup := controller.PlanStartup(legacyMode, polmanEnabled, chartOperatorExceptionKinds)

	metrics.Registry.MustRegister(controller.GenerationErrors, &controller.ExceptionCollector{
		Reader:     mgr.GetClient(),
		LegacyMode: legacyMode,
		Log:        ctrl.Log.WithName("metrics"),
	})

	if startup.DeleteLegacyBypass {
		directClient, err := client.New(mgr.GetConfig(), client.Options{Scheme: mgr.GetScheme()})
		if err == nil {
			err = controller.DeleteLegacyChartOperatorBypass(context.Background(), directClient)
		}
		if err != nil {
			setupLog.Error(err, "unable to delete legacy chart-operator bypass")
			os.Exit(1)
		}
	}

	if err = (&controller.PolicyExceptionReconciler{
		Client:                mgr.GetClient(),
		Scheme:                mgr.GetScheme(),
		Log:                   ctrl.Log.WithName("policyexception"),
		DestinationNamespaces: destinationNamespaces,
		CELOnlyNamespaces:     celOnlyNamespaces,
		Background:            backgroundMode,
		LegacyMode:            legacyMode,
		MaxJitterPercent:      maxJitterPercent,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "PolicyException")
		os.Exit(1)
	}

	if polmanEnabled && !startup.PolicyManifest {
		setupLog.Info("PolicyManifests enabled but legacy PolicyExceptions are not written; not starting the PolicyManifest controller", "mode", legacyMode)
	}
	if startup.PolicyManifest {
		setupLog.Info("PolicyManifests enabled, setting up PolicyManifest controller")
		if err = (&controller.PolicyManifestReconciler{
			Client:               mgr.GetClient(),
			Scheme:               mgr.GetScheme(),
			Log:                  ctrl.Log.WithName("policymanifest"),
			DestinationNamespace: destinationNamespaces[0],
			Background:           backgroundMode,
			PolicyCache:          policyCache,
			MaxJitterPercent:     maxJitterPercent,
		}).SetupWithManager(mgr); err != nil {
			setupLog.Error(err, "unable to create controller", "controller", "PolicyManifest")
			os.Exit(1)
		}
	}

	if startup.ClusterPolicy {
		setupLog.Info("setting up ClusterPolicy controller")
		if err = (&controller.ClusterPolicyReconciler{
			Client:                      mgr.GetClient(),
			Scheme:                      mgr.GetScheme(),
			Log:                         ctrl.Log.WithName("clusterpolicy"),
			ChartOperatorExceptionKinds: chartOperatorExceptionKinds,
			PolicyCache:                 policyCache,
			MaxJitterPercent:            maxJitterPercent,
		}).SetupWithManager(mgr); err != nil {
			setupLog.Error(err, "unable to create controller", "controller", "ClusterPolicy")
			os.Exit(1)
		}
	} else {
		setupLog.Info("legacy PolicyExceptions not written; not starting the ClusterPolicy controller", "mode", legacyMode)
	}

	if startup.ChartOperatorBypass {
		setupLog.Info("setting up ChartOperatorBypass controller")
		if err = (&controller.ChartOperatorBypassReconciler{
			Client:    mgr.GetClient(),
			Kinds:     chartOperatorExceptionKinds,
			Namespace: controller.ChartOperatorBypassNamespace,
		}).SetupWithManager(mgr); err != nil {
			setupLog.Error(err, "unable to create controller", "controller", "ChartOperatorBypass")
			os.Exit(1)
		}
	} else {
		setupLog.Info("no chart-operator exception kinds configured; not starting the ChartOperatorBypass controller")
	}

	//+kubebuilder:scaffold:builder

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}

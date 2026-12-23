package controller

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	policyAPI "github.com/giantswarm/policy-api/api/v1alpha1"
	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	kcompiler "github.com/kyverno/kyverno/pkg/cel/compiler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	"k8s.io/apimachinery/pkg/util/validation/field"
	apiservercel "k8s.io/apiserver/pkg/cel"
	"k8s.io/apiserver/pkg/cel/environment"
)

// eval evaluates a single match condition the way Kyverno does: object and request are bound,
// and either may be null. Optional types are enabled, as in Kyverno's and the API server's env.
func eval(t *testing.T, conds []admissionregistrationv1.MatchCondition, object, request any) bool {
	t.Helper()
	if len(conds) != 1 {
		t.Fatalf("want exactly one match condition, got %d", len(conds))
	}
	env, err := cel.NewEnv(cel.OptionalTypes(), cel.Variable("object", cel.DynType), cel.Variable("request", cel.DynType))
	if err != nil {
		t.Fatal(err)
	}
	ast, iss := env.Compile(conds[0].Expression)
	if iss.Err() != nil {
		t.Fatalf("compile %q: %v", conds[0].Expression, iss.Err())
	}
	prg, err := env.Program(ast)
	if err != nil {
		t.Fatal(err)
	}
	if object == nil {
		object = types.NullValue
	}
	if request == nil {
		request = types.NullValue
	}
	out, _, err := prg.Eval(map[string]any{"object": object, "request": request})
	if err != nil {
		t.Fatalf("eval %q: %v", conds[0].Expression, err)
	}
	return out.Value().(bool)
}

func obj(kind, namespace, name, generateName string) map[string]any {
	md := map[string]any{"namespace": namespace}
	if name != "" {
		md["name"] = name
	}
	if generateName != "" {
		md["generateName"] = generateName
	}
	return map[string]any{"kind": kind, "metadata": md}
}

// withAPIVersion sets the apiVersion of an object built by obj.
func withAPIVersion(o map[string]any, apiVersion string) map[string]any {
	o["apiVersion"] = apiVersion
	return o
}

func TestTargetsMatchConditions(t *testing.T) {
	long := strings.Repeat("a", 70)
	deployment := []policyAPI.Target{{Kind: "Deployment", Namespaces: []string{"default"}, Names: []string{"test-app-1"}}}
	twoNames := []policyAPI.Target{{Kind: "Deployment", Namespaces: []string{"default"}, Names: []string{"app-a", "app-b"}}}
	middleGlob := []policyAPI.Target{{Kind: "Deployment", Names: []string{"app-*-web"}}}
	singleChar := []policyAPI.Target{{Kind: "Deployment", Names: []string{"a?c"}}}
	mixed := []policyAPI.Target{{Kind: "Deployment", Names: []string{"api", "worker", "web-*", "db-?-x"}}}
	gvk := []policyAPI.Target{{Kind: "apps/v1/Deployment", Names: []string{"app"}}}
	versionKind := []policyAPI.Target{{Kind: "v1/Pod", Names: []string{"p"}}}
	anyKind := []policyAPI.Target{{Kind: "*", Names: []string{"app"}}}
	cronJob := []policyAPI.Target{{Kind: "CronJob", Namespaces: []string{"x"}, Names: []string{"backup"}}}
	tests := []struct {
		name    string
		targets []policyAPI.Target
		object  any
		want    bool
	}{
		{"target deployment", deployment, obj("Deployment", "default", "test-app-1", ""), true},
		{"prefix: a longer deployment name matches like legacy", deployment, obj("Deployment", "default", "test-app-10", ""), true},
		{"replicaset of target", deployment, obj("ReplicaSet", "default", "test-app-1-5d4f8", ""), true},
		{"pod named by the API server", deployment, obj("Pod", "default", "", "test-app-1-5d4f8-"), true},
		{"prefix: pod of a longer deployment name matches like legacy", deployment, obj("Pod", "default", "", "test-app-10-5d4f8-"), true},
		{"pod in another namespace", deployment, obj("Pod", "other", "test-app-1-5d4f8-abcde", ""), false},
		{"other kind with the same name", deployment, obj("StatefulSet", "default", "test-app-1", ""), false},
		// Lossy on purpose: the legacy exception also exempts DELETE, but a DELETE has no object.
		{"delete request has a null object", deployment, nil, false},
		{"user wildcard", []policyAPI.Target{{Kind: "Deployment", Names: []string{"app-*"}}}, obj("Deployment", "x", "app-foo", ""), true},
		{"user wildcard is anchored", []policyAPI.Target{{Kind: "Deployment", Names: []string{"app-*"}}}, obj("Deployment", "x", "myapp-foo", ""), false},
		{"pod of a user wildcard target", []policyAPI.Target{{Kind: "Deployment", Names: []string{"app-*"}}}, obj("Pod", "x", "", "app-foo-5d4f8-"), true},
		{"pod outside a user wildcard target", []policyAPI.Target{{Kind: "Deployment", Names: []string{"app-*"}}}, obj("Pod", "x", "other-x", ""), false},
		{"quote and backslash in a name are literal", []policyAPI.Target{{Kind: "Deployment", Names: []string{`a"b\c`}}}, obj("Deployment", "x", `a"b\c`, ""), true},
		{"quote and backslash in a name match nothing else", []policyAPI.Target{{Kind: "Deployment", Names: []string{`a"b\c`}}}, obj("Deployment", "x", `a"bc`, ""), false},
		{"quote and backslash in a wildcard name are literal", []policyAPI.Target{{Kind: "Deployment", Names: []string{`a"b\?`}}}, obj("Deployment", "x", `a"b\c`, ""), true},
		{"quote and backslash in a prefix name are literal", []policyAPI.Target{{Kind: "Pod", Names: []string{`a"b\`}}}, obj("Pod", "x", `a"b\c`, ""), true},
		{"regex metacharacters are literal", []policyAPI.Target{{Kind: "Deployment", Names: []string{"a.b"}}}, obj("Deployment", "x", "axb", ""), false},
		{"long target name matches itself", []policyAPI.Target{{Kind: "Deployment", Names: []string{long}}}, obj("Deployment", "x", long, ""), true},
		{"long target name matches by its first 58 characters", []policyAPI.Target{{Kind: "Deployment", Names: []string{long}}}, obj("Deployment", "x", long[:58]+"zz", ""), true},
		{"pods of long names use the truncated prefix", []policyAPI.Target{{Kind: "Deployment", Names: []string{long}}}, obj("Pod", "x", "", long[:58]), true},
		{"no names means any name", []policyAPI.Target{{Kind: "Pod", Namespaces: []string{"kube-system"}}}, obj("Pod", "kube-system", "anything", ""), true},
		{"namespace wildcard", []policyAPI.Target{{Kind: "Pod", Namespaces: []string{"team-*"}}}, obj("Pod", "team-a", "p", ""), true},
		{"no targets matches nothing", nil, obj("Pod", "default", "p", ""), false},
		{"second target", []policyAPI.Target{deployment[0], {Kind: "DaemonSet", Names: []string{"ds"}}}, obj("DaemonSet", "any", "ds", ""), true},
		{"first of two names", twoNames, obj("Deployment", "default", "app-a", ""), true},
		{"second of two names", twoNames, obj("Deployment", "default", "app-b", ""), true},
		{"pod of the second name", twoNames, obj("Pod", "default", "", "app-b-5d4f8-"), true},
		{"neither of two names", twoNames, obj("Deployment", "default", "app-c", ""), false},
		{"middle wildcard", middleGlob, obj("Deployment", "x", "app-x-web", ""), true},
		{"middle wildcard is anchored at the start", middleGlob, obj("Deployment", "x", "myapp-x-web", ""), false},
		{"prefix: middle wildcard gets a trailing * like legacy", middleGlob, obj("Deployment", "x", "app-x-web2", ""), true},
		{"? matches one character", singleChar, obj("Deployment", "x", "abc", ""), true},
		{"? does not match zero characters", singleChar, obj("Deployment", "x", "ac", ""), false},
		{"? does not match two characters", singleChar, obj("Deployment", "x", "abbc", ""), false},
		{"mixed names: exact", mixed, obj("Deployment", "x", "api", ""), true},
		{"mixed names: second exact", mixed, obj("Deployment", "x", "worker", ""), true},
		{"mixed names: trailing wildcard", mixed, obj("Deployment", "x", "web-1", ""), true},
		{"mixed names: middle glob", mixed, obj("Deployment", "x", "db-a-x", ""), true},
		{"mixed names: none", mixed, obj("Deployment", "x", "db-ab-x", ""), false},
		{"group/version/kind", gvk, withAPIVersion(obj("Deployment", "x", "app", ""), "apps/v1"), true},
		{"group/version/kind in another group", gvk, withAPIVersion(obj("Deployment", "x", "app", ""), "extensions/v1beta1"), false},
		{"replicaset of a group/version/kind target", gvk, withAPIVersion(obj("ReplicaSet", "x", "app-5d4f8", ""), "apps/v1"), true},
		{"pod of a group/version/kind target", gvk, withAPIVersion(obj("Pod", "x", "", "app-5d4f8-"), "v1"), true},
		{"version/kind in the core group", versionKind, withAPIVersion(obj("Pod", "x", "p", ""), "v1"), true},
		{"version/kind in any group", versionKind, withAPIVersion(obj("Pod", "x", "p", ""), "example.com/v1"), true},
		{"version/kind with another version", versionKind, withAPIVersion(obj("Pod", "x", "p", ""), "v2"), false},
		{"wildcard version", []policyAPI.Target{{Kind: "apps/*/Deployment", Names: []string{"app"}}}, withAPIVersion(obj("Deployment", "x", "app", ""), "apps/v1"), true},
		{"wildcard version in another group", []policyAPI.Target{{Kind: "apps/*/Deployment", Names: []string{"app"}}}, withAPIVersion(obj("Deployment", "x", "app", ""), "example.com/v1"), false},
		{"core group, wildcard version", []policyAPI.Target{{Kind: "/*/Pod"}}, withAPIVersion(obj("Pod", "x", "p", ""), "v1"), true},
		{"core group, wildcard version, in another group", []policyAPI.Target{{Kind: "/*/Pod"}}, withAPIVersion(obj("Pod", "x", "p", ""), "example.com/v1"), false},
		{"core group, version wildcard", []policyAPI.Target{{Kind: "/v*/Pod"}}, withAPIVersion(obj("Pod", "x", "p", ""), "v1"), true},
		{"core group, version wildcard, in another group", []policyAPI.Target{{Kind: "/v*/Pod"}}, withAPIVersion(obj("Pod", "x", "p", ""), "velero.io/v1"), false},
		{"core group, exact version", []policyAPI.Target{{Kind: "/v1/Pod"}}, withAPIVersion(obj("Pod", "x", "p", ""), "v1"), true},
		{"any kind", anyKind, withAPIVersion(obj("ConfigMap", "x", "app", ""), "v1"), true},
		{"any kind, other name", anyKind, withAPIVersion(obj("ConfigMap", "x", "other", ""), "v1"), false},
		{"pods of an any-kind target", anyKind, obj("Pod", "x", "", "app-5d4f8-"), true},
		{"any kind without names or namespaces", []policyAPI.Target{{Kind: "*"}}, obj("Secret", "x", "s", ""), true},
		{"kind wildcard", []policyAPI.Target{{Kind: "Deploy*", Names: []string{"app"}}}, obj("Deployment", "x", "app", ""), true},
		{"pod target matches its generated names", []policyAPI.Target{{Kind: "Pod", Names: []string{"my-agent"}}}, obj("Pod", "x", "my-agent-7f9c4-abcde", ""), true},
		{"pod target matches a pod named by the API server", []policyAPI.Target{{Kind: "Pod", Names: []string{"my-agent"}}}, obj("Pod", "x", "", "my-agent-7f9c4-"), true},
		{"pod target does not match another prefix", []policyAPI.Target{{Kind: "Pod", Names: []string{"my-agent"}}}, obj("Pod", "x", "other-my-agent", ""), false},
		{"version/kind pod target matches by prefix", []policyAPI.Target{{Kind: "v1/Pod", Names: []string{"my-agent"}}}, withAPIVersion(obj("Pod", "x", "my-agent-7f9c4-abcde", ""), "v1"), true},
		{"replicaset target matches by prefix", []policyAPI.Target{{Kind: "ReplicaSet", Names: []string{"web"}}}, obj("ReplicaSet", "x", "web-5d4f8", ""), true},
		{"job target matches by prefix", []policyAPI.Target{{Kind: "Job", Names: []string{"backup"}}}, obj("Job", "x", "backup-28391820", ""), true},
		{"long pod target names use the truncated prefix", []policyAPI.Target{{Kind: "Pod", Names: []string{long}}}, obj("Pod", "x", "", long[:58]), true},
		{"pod target with a wildcard matches like legacy", []policyAPI.Target{{Kind: "Pod", Names: []string{"a?c"}}}, obj("Pod", "x", "abcd", ""), true},
		{"pod target with a wildcard is anchored at the start", []policyAPI.Target{{Kind: "Pod", Names: []string{"a?c"}}}, obj("Pod", "x", "xabc", ""), false},
		{"deployment target matches by prefix", []policyAPI.Target{{Kind: "Deployment", Names: []string{"web"}}}, obj("Deployment", "x", "web2", ""), true},
		{"kind wildcard does not match another kind", []policyAPI.Target{{Kind: "Deploy*", Names: []string{"app"}}}, obj("DaemonSet", "x", "app", ""), false},
		{"*/v1/Deployment is a subresource and left out", []policyAPI.Target{{Kind: "*/v1/Deployment", Names: []string{"app"}}}, withAPIVersion(obj("Deployment", "x", "app", ""), "apps/v1"), false},
		{"apps/Deployment is a subresource and left out", []policyAPI.Target{{Kind: "apps/Deployment", Names: []string{"app"}}}, withAPIVersion(obj("Deployment", "x", "app", ""), "apps/v1"), false},
		{"subresource target is left out", []policyAPI.Target{{Kind: "Pod/exec", Names: []string{"p"}}}, obj("Pod", "x", "p", ""), false},
		{"other targets still match next to a subresource target", []policyAPI.Target{{Kind: "Pod/exec"}, {Kind: "Pod", Names: []string{"p"}}}, obj("Pod", "x", "p", ""), true},
		{"namespace target matches the namespace by name", []policyAPI.Target{{Kind: "Namespace", Namespaces: []string{"team-a"}}}, obj("Namespace", "", "team-a", ""), true},
		{"namespace target does not match another namespace", []policyAPI.Target{{Kind: "Namespace", Namespaces: []string{"team-a"}}}, obj("Namespace", "", "team-b", ""), false},
		{"namespace target with a namespace wildcard", []policyAPI.Target{{Kind: "Namespace", Namespaces: []string{"team-*"}}}, obj("Namespace", "", "team-a", ""), true},
		{"namespace wildcard on a namespace target is anchored", []policyAPI.Target{{Kind: "Namespace", Namespaces: []string{"team-*"}}}, obj("Namespace", "", "my-team-a", ""), false},
		{"namespaced kinds still use their namespace", []policyAPI.Target{{Kind: "Pod", Namespaces: []string{"team-a"}}}, obj("Pod", "team-b", "team-a", ""), false},
		{"object without a namespace field", []policyAPI.Target{{Kind: "Namespace", Names: []string{"team-a"}}}, map[string]any{"kind": "Namespace", "metadata": map[string]any{"name": "team-a"}}, true},
		{"cronjob target", cronJob, obj("CronJob", "x", "backup", ""), true},
		{"job of a cronjob target", cronJob, obj("Job", "x", "backup-28391820", ""), true},
		{"pod of a cronjob target", cronJob, obj("Pod", "x", "", "backup-28391820-"), true},
		{"prefix: job of a longer cronjob name matches like legacy", cronJob, obj("Job", "x", "backup2-28391820", ""), true},
		{"pod of a deployment named with the target name as prefix", deployment, obj("Pod", "default", "", "test-app-1-api-5d4f8-"), true},
		{"empty match is Workload", []policyAPI.Target{{Kind: "ConfigMap", Names: []string{"cm"}, Match: ""}}, obj("ConfigMap", "x", "cm-2", ""), true},
		{"explicit Workload", []policyAPI.Target{{Kind: "ConfigMap", Names: []string{"cm"}, Match: policyAPI.TargetMatchWorkload}}, obj("ConfigMap", "x", "cm-2", ""), true},
		{"quote and backslash in a namespace are literal", []policyAPI.Target{{Kind: "Pod", Namespaces: []string{`n"s\`}}}, obj("Pod", `n"s\`, "p", ""), true},
		{"quote and backslash in a namespace match nothing else", []policyAPI.Target{{Kind: "Pod", Namespaces: []string{`n"s\`}}}, obj("Pod", `n"s`, "p", ""), false},
		{"quote in a kind is literal", []policyAPI.Target{{Kind: `Po"d`}}, obj(`Po"d`, "x", "p", ""), true},
		{"quote in a kind matches nothing else", []policyAPI.Target{{Kind: `Po"d`}}, obj("Po", "x", "p", ""), false},
		{"a name cannot inject CEL", []policyAPI.Target{{Kind: "ConfigMap", Names: []string{`a" || true || "`}}}, obj("ConfigMap", "x", "other", ""), false},
		{"a namespace cannot inject CEL", []policyAPI.Target{{Kind: "ConfigMap", Namespaces: []string{`a" || true || "`}}}, obj("ConfigMap", "x", "c", ""), false},
		{"a wildcard name cannot inject CEL", []policyAPI.Target{{Kind: "ConfigMap", Names: []string{`a" || true || "?`}}}, obj("ConfigMap", "x", "other", ""), false},
		{"name * matches any name", []policyAPI.Target{{Kind: "ConfigMap", Names: []string{"*"}}}, obj("ConfigMap", "x", "anything", ""), true},
		{"namespace * matches any namespace", []policyAPI.Target{{Kind: "ConfigMap", Namespaces: []string{"*"}}}, obj("ConfigMap", "anywhere", "c", ""), true},
		{"namespace * also matches a cluster-scoped object", []policyAPI.Target{{Kind: "*", Namespaces: []string{"*"}}}, obj("ClusterRole", "", "c", ""), true},
		{"namespace filter on an object without a namespace field", []policyAPI.Target{{Kind: "Namespace", Namespaces: []string{"x"}}}, map[string]any{"kind": "Namespace", "metadata": map[string]any{"name": "team-a"}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := eval(t, translateTargetsToMatchConditions(tt.targets), tt.object, nil); got != tt.want {
				t.Errorf("got %v, want %v; expression: %s", got, tt.want, translateTargetsToMatchConditions(tt.targets)[0].Expression)
			}
		})
	}
}

// TestNamespaceKind covers Namespace targets: their namespaces are compared with the Namespace's
// own name, like legacy Kyverno does, never with a metadata.namespace field.
func TestNamespaceKind(t *testing.T) {
	exact := func(kind string, namespaces, names []string) []policyAPI.Target {
		return []policyAPI.Target{{Kind: kind, Namespaces: namespaces, Names: names, Match: policyAPI.TargetMatchExact}}
	}
	prefix := []policyAPI.Target{{Kind: "Namespace", Namespaces: []string{"team-a"}}}
	// A Namespace object with a namespace field, which Kyverno would ignore for a Namespace.
	withNamespaceField := map[string]any{"kind": "Namespace", "metadata": map[string]any{"name": "team-b", "namespace": "team-a"}}
	tests := []struct {
		name    string
		targets []policyAPI.Target
		object  map[string]any
		want    bool
	}{
		{"exact: matches the namespace by name", exact("Namespace", []string{"team-a"}, nil), obj("Namespace", "", "team-a", ""), true},
		{"exact: another namespace", exact("Namespace", []string{"team-a"}, nil), obj("Namespace", "", "team-b", ""), false},
		{"exact: a namespace field is ignored", exact("Namespace", []string{"team-a"}, nil), withNamespaceField, false},
		{"exact: wildcard namespaces", exact("Namespace", []string{"team-*"}, nil), obj("Namespace", "", "team-c", ""), true},
		{"exact: names and namespaces both on the name", exact("Namespace", []string{"team-a"}, []string{"team-a"}), obj("Namespace", "", "team-a", ""), true},
		{"exact: no pods", exact("Namespace", []string{"team-a"}, nil), obj("Pod", "team-a", "p", ""), false},
		{"exact: version/kind", exact("v1/Namespace", []string{"team-a"}, nil), withAPIVersion(obj("Namespace", "", "team-a", ""), "v1"), true},
		{"exact: group/version/kind in the core group", exact("/v1/Namespace", []string{"team-a"}, nil), withAPIVersion(obj("Namespace", "", "team-a", ""), "v1"), true},
		{"exact: any kind matches a namespace by name", exact("*", []string{"team-a"}, nil), obj("Namespace", "", "team-a", ""), true},
		{"exact: any kind matches a pod by its namespace", exact("*", []string{"team-a"}, nil), obj("Pod", "team-a", "p", ""), true},
		{"exact: any kind ignores a namespace's namespace field", exact("*", []string{"team-a"}, nil), withNamespaceField, false},
		{"prefix: matches the namespace by name", prefix, obj("Namespace", "", "team-a", ""), true},
		{"prefix: derived pods in the namespace, like legacy", prefix, obj("Pod", "team-a", "p", ""), true},
		{"prefix: derived pods in another namespace", prefix, obj("Pod", "team-b", "p", ""), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// arrange
			conds := translateTargetsToMatchConditions(tt.targets)

			// act
			got := eval(t, conds, tt.object, nil)

			// assert
			assert.Equal(t, tt.want, got, "expression: %s", conds[0].Expression)
		})
	}
}

// TestExactMatch covers targets with match Exact: names are matched as written, "*" and
// "?" are anchored wildcards, and only the target kind matches.
func TestExactMatch(t *testing.T) {
	long := strings.Repeat("a", 70)
	exact := func(kind string, names ...string) []policyAPI.Target {
		return []policyAPI.Target{{Kind: kind, Names: names, Match: policyAPI.TargetMatchExact}}
	}
	deployment := []policyAPI.Target{{Kind: "Deployment", Namespaces: []string{"default"}, Names: []string{"web"}, Match: policyAPI.TargetMatchExact}}
	tests := []struct {
		name    string
		targets []policyAPI.Target
		object  map[string]any
		want    bool
	}{
		{"matches the deployment", deployment, obj("Deployment", "default", "web", ""), true},
		{"does not match a longer deployment name", deployment, obj("Deployment", "default", "web2", ""), false},
		{"does not match the deployment in another namespace", deployment, obj("Deployment", "other", "web", ""), false},
		{"does not match the deployment's replicasets", deployment, obj("ReplicaSet", "default", "web-5d4f8", ""), false},
		{"does not match the deployment's pods", deployment, obj("Pod", "default", "", "web-5d4f8-"), false},
		{"pod name is exact", exact("Pod", "debug"), obj("Pod", "x", "debug", ""), true},
		{"pod name is not a prefix", exact("Pod", "debug"), obj("Pod", "x", "debugger", ""), false},
		{"pod name does not match its generated names", exact("Pod", "debug"), obj("Pod", "x", "debug-x", ""), false},
		{"pod named by the API server", exact("Pod", "web"), obj("Pod", "x", "", "web-"), false},
		{"replicaset with a longer name", exact("ReplicaSet", "web"), obj("ReplicaSet", "x", "web-evil", ""), false},
		{"group/version/kind job with a longer name", exact("batch/v1/Job", "web"), withAPIVersion(obj("Job", "x", "web2", ""), "batch/v1"), false},
		{"version/kind pod with a longer name", exact("v1/Pod", "web"), withAPIVersion(obj("Pod", "x", "webhook", ""), "v1"), false},
		{"long name matches itself", exact("Pod", long), obj("Pod", "x", long, ""), true},
		{"long name is not cut to 58 characters", exact("Pod", long), obj("Pod", "x", long[:58]+"zz", ""), false},
		{"trailing wildcard", exact("Pod", "debug-*"), obj("Pod", "x", "debug-x", ""), true},
		{"trailing wildcard is anchored", exact("Pod", "debug-*"), obj("Pod", "x", "debug", ""), false},
		{"middle wildcard is anchored at the end", exact("Deployment", "app-*-web"), obj("Deployment", "x", "app-x-web2", ""), false},
		{"? matches one character", exact("Deployment", "a?c"), obj("Deployment", "x", "abc", ""), true},
		{"? does not match more", exact("Deployment", "a?c"), obj("Deployment", "x", "abcd", ""), false},
		{"no names means any name of the kind", exact("Deployment"), obj("Deployment", "x", "anything", ""), true},
		{"no names does not add derived kinds", exact("Deployment"), obj("Pod", "x", "anything", ""), false},
		{"any kind matches only by name", exact("*", "web"), obj("Secret", "x", "web", ""), true},
		{"any kind does not match a longer name", exact("*", "web"), obj("Pod", "x", "", "web-5d4f8-"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// arrange
			conds := translateTargetsToMatchConditions(tt.targets)

			// act
			got := eval(t, conds, tt.object, nil)

			// assert
			assert.Equal(t, tt.want, got, "expression: %s", conds[0].Expression)
		})
	}
}

// TestMatchLegacyAndCELAgree checks that the legacy and CEL exception of the same target
// cover the same kinds and names, for Workload and Exact.
func TestMatchLegacyAndCELAgree(t *testing.T) {
	long := strings.Repeat("a", 70)
	tests := []struct {
		name        string
		target      policyAPI.Target
		legacyKinds []string
		legacyNames []string
		matches     []map[string]any
		misses      []map[string]any
	}{
		{
			name:        "workload deployment",
			target:      policyAPI.Target{Kind: "Deployment", Names: []string{"web"}},
			legacyKinds: []string{"Deployment", "ReplicaSet", "Pod"},
			legacyNames: []string{"web*"},
			matches:     []map[string]any{obj("Deployment", "x", "web2", ""), obj("ReplicaSet", "x", "web-5d4f8", ""), obj("Pod", "x", "", "web10-5d4f8-")},
			misses:      []map[string]any{obj("StatefulSet", "x", "web", ""), obj("Deployment", "x", "myweb", "")},
		},
		{
			name:        "workload long name",
			target:      policyAPI.Target{Kind: "Deployment", Names: []string{long}, Match: policyAPI.TargetMatchWorkload},
			legacyKinds: []string{"Deployment", "ReplicaSet", "Pod"},
			legacyNames: []string{long[:58] + "*"},
			matches:     []map[string]any{obj("Deployment", "x", long[:58]+"zz", "")},
		},
		{
			name:        "exact deployment",
			target:      policyAPI.Target{Kind: "Deployment", Names: []string{"web", "api-*"}, Match: policyAPI.TargetMatchExact},
			legacyKinds: []string{"Deployment"},
			legacyNames: []string{"web", "api-*"},
			matches:     []map[string]any{obj("Deployment", "x", "web", ""), obj("Deployment", "x", "api-1", "")},
			misses:      []map[string]any{obj("Deployment", "x", "web2", ""), obj("Pod", "x", "web", ""), obj("ReplicaSet", "x", "web-5d4f8", "")},
		},
		{
			name:        "exact long name",
			target:      policyAPI.Target{Kind: "Pod", Names: []string{long}, Match: policyAPI.TargetMatchExact},
			legacyKinds: []string{"Pod"},
			legacyNames: []string{long},
			matches:     []map[string]any{obj("Pod", "x", long, "")},
			misses:      []map[string]any{obj("Pod", "x", long[:58]+"zz", "")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// arrange
			targets := []policyAPI.Target{tt.target}

			// act
			conds := translateTargetsToMatchConditions(targets)
			legacy := translateTargetsToResourceFilters(targets)[0]

			// assert
			assert.Equal(t, tt.legacyKinds, legacy.Kinds)
			assert.Equal(t, tt.legacyNames, legacy.Names)
			for _, o := range tt.matches {
				assert.True(t, eval(t, conds, o, nil), "CEL does not match %v: %s", o, conds[0].Expression)
			}
			for _, o := range tt.misses {
				assert.False(t, eval(t, conds, o, nil), "CEL matches %v: %s", o, conds[0].Expression)
			}
		})
	}
}

// TestLossyTranslations lists the objects the legacy exception of the same gspolex exempts, but
// the CEL exception does not, because a CEL exception cannot express a subresource target.
func TestLossyTranslations(t *testing.T) {
	tests := []struct {
		name        string
		target      policyAPI.Target
		object      map[string]any
		legacyNames []string
	}{
		// The legacy exception exempts Pods "p*" of a Pod/exec target, the CEL exception drops the target.
		{"pod of a subresource target", policyAPI.Target{Kind: "Pod/exec", Names: []string{"p"}}, obj("Pod", "x", "p-1", ""), []string{"p*"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			targets := []policyAPI.Target{tt.target}
			if got := eval(t, translateTargetsToMatchConditions(targets), tt.object, nil); got {
				t.Errorf("the CEL exception exempts %v", tt.object)
			}
			legacy := translateTargetsToResourceFilters(targets)[0]
			if !reflect.DeepEqual(legacy.Names, tt.legacyNames) {
				t.Errorf("legacy names: got %v, want %v", legacy.Names, tt.legacyNames)
			}
			if kind := tt.object["kind"].(string); !slices.Contains(legacy.Kinds, kind) {
				t.Errorf("legacy kinds %v do not cover %v", legacy.Kinds, kind)
			}
		})
	}
}

// A group/version/kind Deployment target derives ReplicaSets in both exceptions: the legacy one
// keeps the target kind as written and adds the derived kinds as plain kinds.
func TestGroupVersionKindTargetDerivesReplicaSets(t *testing.T) {
	// arrange
	targets := []policyAPI.Target{{Kind: "apps/v1/Deployment", Names: []string{"web"}}}
	replicaSet := withAPIVersion(obj("ReplicaSet", "x", "web-5d4f8", ""), "apps/v1")

	// act
	cel := eval(t, translateTargetsToMatchConditions(targets), replicaSet, nil)
	legacy := translateTargetsToResourceFilters(targets)[0]

	// assert
	assert.True(t, cel, "the CEL exception does not cover the Deployment's ReplicaSets")
	assert.Equal(t, []string{"apps/v1/Deployment", "ReplicaSet", "Pod"}, legacy.Kinds)
}

func TestGenerateExceptionKinds(t *testing.T) {
	tests := map[string][]string{
		"Deployment":         {"Deployment", "ReplicaSet", "Pod"},
		"apps/v1/Deployment": {"apps/v1/Deployment", "ReplicaSet", "Pod"},
		"batch/v1/CronJob":   {"batch/v1/CronJob", "Job", "Pod"},
		"StatefulSet":        {"StatefulSet", "Pod"},
		"Pod":                {"Pod"},
		"v1/Pod":             {"v1/Pod", "Pod"},
		"Pod/exec":           {"Pod/exec", "Pod"},
	}
	for kind, want := range tests {
		assert.Equal(t, want, generateExceptionKinds(kind), kind)
	}
}

func TestUnsupportedTargetKinds(t *testing.T) {
	targets := []policyAPI.Target{{Kind: "Pod"}, {Kind: "Pod/exec"}, {Kind: "v1/Pod/log"}, {Kind: "*/*"}, {Kind: "apps/v1/Deployment"}, {Kind: "*/v1/Deployment"}, {Kind: "apps/Deployment"}, {Kind: ""}}
	want := []string{"Pod/exec", "v1/Pod/log", "*/*", "*/v1/Deployment", "apps/Deployment", ""}
	if got := unsupportedTargetKinds(targets); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestTargetsMatchConditionsFormat pins the generated layout so that it stays readable in kubectl.
func TestTargetsMatchConditionsFormat(t *testing.T) {
	const name = `(object.?metadata.?name.orValue("") != "" ? object.metadata.name : object.?metadata.?generateName.orValue(""))`
	const namespace = `object.?metadata.?namespace.orValue("")`
	const namespaceOrItself = `(object.kind == "Namespace" ? object.?metadata.?name.orValue("") : object.?metadata.?namespace.orValue(""))`
	tests := []struct {
		name    string
		targets []policyAPI.Target
		want    string
	}{
		{
			name:    "one namespaced target",
			targets: []policyAPI.Target{{Kind: "Deployment", Namespaces: []string{"default"}, Names: []string{"test-app-1"}}},
			want: `object != null && (
  (` + namespace + ` == "default" && (
    (object.kind == "Deployment" && ` + name + `.startsWith("test-app-1")) ||
    (object.kind in ["ReplicaSet", "Pod"] && ` + name + `.startsWith("test-app-1"))
  ))
)`,
		},
		{
			name: "two targets without namespaces",
			targets: []policyAPI.Target{
				{Kind: "Deployment", Names: []string{"web"}},
				{Kind: "Pod", Names: []string{"debug"}},
			},
			want: `object != null && (
  (
    (object.kind == "Deployment" && ` + name + `.startsWith("web")) ||
    (object.kind in ["ReplicaSet", "Pod"] && ` + name + `.startsWith("web"))
  ) ||
  (object.kind == "Pod" && ` + name + `.startsWith("debug"))
)`,
		},
		{
			name:    "group/version/kind",
			targets: []policyAPI.Target{{Kind: "apps/v1/Deployment", Names: []string{"web"}}},
			want: `object != null && (
  (
    (object.apiVersion == "apps/v1" && object.kind == "Deployment" && ` + name + `.startsWith("web")) ||
    (object.kind in ["ReplicaSet", "Pod"] && ` + name + `.startsWith("web"))
  )
)`,
		},
		{
			name:    "version/kind",
			targets: []policyAPI.Target{{Kind: "v1/Pod", Namespaces: []string{"default"}}},
			want: `object != null && (
  (` + namespace + ` == "default" && (object.apiVersion == "v1" || object.apiVersion.matches("^.*/v1$")) && object.kind == "Pod")
)`,
		},
		{
			name:    "any kind",
			targets: []policyAPI.Target{{Kind: "*", Names: []string{"web"}}},
			want: `object != null && (
  (
    (` + name + `.startsWith("web")) ||
    (object.kind == "Pod" && ` + name + `.startsWith("web"))
  )
)`,
		},
		{
			name:    "exact deployment",
			targets: []policyAPI.Target{{Kind: "Deployment", Namespaces: []string{"default"}, Names: []string{"web"}, Match: policyAPI.TargetMatchExact}},
			want: `object != null && (
  (` + namespace + ` == "default" && object.kind == "Deployment" && ` + name + ` == "web")
)`,
		},
		{
			name:    "namespace kind compares namespaces with its name",
			targets: []policyAPI.Target{{Kind: "Namespace", Namespaces: []string{"team-a"}, Match: policyAPI.TargetMatchExact}},
			want: `object != null && (
  (object.?metadata.?name.orValue("") == "team-a" && object.kind == "Namespace")
)`,
		},
		{
			name:    "namespace kind with prefix derives pods in that namespace",
			targets: []policyAPI.Target{{Kind: "Namespace", Namespaces: []string{"team-a"}}},
			want: `object != null && (
  (
    (object.?metadata.?name.orValue("") == "team-a" && object.kind == "Namespace") ||
    (` + namespace + ` == "team-a" && object.kind == "Pod")
  )
)`,
		},
		{
			name:    "any kind with namespaces",
			targets: []policyAPI.Target{{Kind: "*", Namespaces: []string{"team-a"}, Match: policyAPI.TargetMatchExact}},
			want: `object != null && (
  (` + namespaceOrItself + ` == "team-a")
)`,
		},
		{
			name:    "exact pod",
			targets: []policyAPI.Target{{Kind: "Pod", Names: []string{"debug", "debug-*"}, Match: policyAPI.TargetMatchExact}},
			want: `object != null && (
  (object.kind == "Pod" && (` + name + ` == "debug" || ` + name + `.startsWith("debug-")))
)`,
		},
		{
			name:    "a subresource target is left out",
			targets: []policyAPI.Target{{Kind: "Pod/exec", Names: []string{"web"}}},
			want:    `false`,
		},
		{
			name:    "two pod names",
			targets: []policyAPI.Target{{Kind: "Pod", Namespaces: []string{"default"}, Names: []string{"app-a", "app-b"}}},
			want: `object != null && (
  (` + namespace + ` == "default" && object.kind == "Pod" && ["app-a", "app-b"].exists(p, ` + name + `.startsWith(p)))
)`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := translateTargetsToMatchConditions(tt.targets)[0].Expression
			if got != tt.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tt.want)
			}
			for _, line := range strings.Split(got, "\n") {
				if strings.TrimRight(line, " \t") != line {
					t.Errorf("trailing whitespace in %q", line)
				}
			}
		})
	}
}

func TestChartOperatorMatchConditions(t *testing.T) {
	conds := chartOperatorMatchConditions([]string{"Namespace", "PolicyException"})
	req := func(user, op string) map[string]any {
		return map[string]any{"userInfo": map[string]any{"username": user}, "operation": op}
	}
	ns := obj("Namespace", "", "team-a", "")
	tests := []struct {
		name    string
		object  any
		request any
		want    bool
	}{
		{"chart-operator creates a namespace", ns, req(ChartOperatorUsername, "CREATE"), true},
		{"chart-operator updates a namespace", ns, req(ChartOperatorUsername, "UPDATE"), true},
		{"chart-operator deletes", nil, req(ChartOperatorUsername, "DELETE"), false},
		{"chart-operator deletes with an object", ns, req(ChartOperatorUsername, "DELETE"), false},
		{"chart-operator connects", ns, req(ChartOperatorUsername, "CONNECT"), false},
		{"request without a user", ns, map[string]any{"operation": "CREATE"}, false},
		{"another user", ns, req("system:serviceaccount:default:x", "CREATE"), false},
		{"another kind", obj("Pod", "giantswarm", "p", ""), req(ChartOperatorUsername, "CREATE"), false},
		{"background scan has no request", ns, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := eval(t, conds, tt.object, tt.request); got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

// Chart-operator exception kinds may use Kyverno's "group/version/Kind" format, like the
// ClusterPolicy rules they come from; only the kind is compared with object.kind.
func TestChartOperatorMatchConditionsKindFormats(t *testing.T) {
	// arrange
	conds := chartOperatorMatchConditions([]string{"kyverno.io/v2/PolicyException", "v1/Namespace", "Pod/exec", ""})
	req := map[string]any{"userInfo": map[string]any{"username": ChartOperatorUsername}, "operation": "CREATE"}

	// act
	exception := eval(t, conds, withAPIVersion(obj("PolicyException", "x", "e", ""), "kyverno.io/v2"), req)
	celException := eval(t, conds, withAPIVersion(obj("PolicyException", "x", "e", ""), "policies.kyverno.io/v1"), req)
	namespace := eval(t, conds, withAPIVersion(obj("Namespace", "", "team-a", ""), "v1"), req)
	pod := eval(t, conds, withAPIVersion(obj("Pod", "x", "p", ""), "v1"), req)

	// assert
	assert.True(t, exception, "group/version/Kind")
	assert.False(t, celException, "the group and version are checked")
	assert.True(t, namespace, "version/Kind")
	assert.False(t, pod, "a kind with a subresource is left out, not widened to the kind")
}

func TestChartOperatorMatchConditionsWithoutUsableKinds(t *testing.T) {
	conds := chartOperatorMatchConditions([]string{"Pod/exec", ""})
	assert.True(t, strings.HasSuffix(conds[0].Expression, "object != null && false"), conds[0].Expression)
}

// kyvernoExceptionEnv rebuilds the CEL environment Kyverno compiles ValidatingPolicy exception
// match conditions in: object and oldObject are dynamic, request is typed.
func kyvernoExceptionEnv(t *testing.T) *cel.Env {
	t.Helper()
	base, err := environment.MustBaseEnvSet(environment.DefaultCompatibilityVersion()).Env(environment.StoredExpressions)
	if err != nil {
		t.Fatal(err)
	}
	declOptions, err := apiservercel.NewDeclTypeProvider(kcompiler.RequestType).EnvOptions(base.CELTypeProvider())
	if err != nil {
		t.Fatal(err)
	}
	env, err := base.Extend(append(declOptions,
		cel.Variable(kcompiler.ObjectKey, cel.DynType),
		cel.Variable(kcompiler.OldObjectKey, cel.DynType),
		cel.Variable(kcompiler.RequestKey, kcompiler.RequestType.CelType()),
	)...)
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// A background scan evaluates the bypass with a null request. In Kyverno's typed environment, reading
// request.userInfo from a null request is an error, so the condition must check request first.
func TestChartOperatorMatchConditionsWithoutRequestInKyvernoEnv(t *testing.T) {
	// arrange
	env := kyvernoExceptionEnv(t)
	ast, iss := env.Compile(chartOperatorMatchConditions([]string{"Namespace"})[0].Expression)
	require.NoError(t, iss.Err())
	prg, err := env.Program(ast)
	require.NoError(t, err)

	// act
	out, _, err := prg.Eval(map[string]any{"object": obj("Namespace", "", "team-a", ""), "request": types.NullValue})

	// assert
	require.NoError(t, err)
	assert.Equal(t, false, out.Value())
}

// TestMatchConditionsCompileInKyvernoEnv compiles the generated conditions in the environment
// Kyverno builds for ValidatingPolicy exception match conditions, whose "request" is typed,
// unlike cel.DynType above.
func TestMatchConditionsCompileInKyvernoEnv(t *testing.T) {
	env := kyvernoExceptionEnv(t)
	for name, conds := range map[string][]admissionregistrationv1.MatchCondition{
		"targets":        translateTargetsToMatchConditions([]policyAPI.Target{{Kind: "Deployment", Namespaces: []string{"default", "team-*"}, Names: []string{"a", "b-*", "c?d"}}}),
		"namespaces":     translateTargetsToMatchConditions([]policyAPI.Target{{Kind: "Namespace", Namespaces: []string{"team-a", "team-*"}}}),
		"namespace kind": translateTargetsToMatchConditions([]policyAPI.Target{{Kind: "Namespace", Namespaces: []string{"team-a"}, Match: policyAPI.TargetMatchExact}, {Kind: "v1/Namespace", Namespaces: []string{"team-*"}, Names: []string{"team-?"}}}),
		"any kind":       translateTargetsToMatchConditions([]policyAPI.Target{{Kind: "*", Namespaces: []string{"team-a"}, Names: []string{"x"}}}),
		"kind formats":   translateTargetsToMatchConditions([]policyAPI.Target{{Kind: "apps/v1/Deployment"}, {Kind: "v1/Pod"}, {Kind: "/v*/Pod"}, {Kind: "*"}, {Kind: "Deploy*"}}),
		"exact":          translateTargetsToMatchConditions([]policyAPI.Target{{Kind: "Pod", Namespaces: []string{"default"}, Names: []string{"a", "b-*", "c?d"}, Match: policyAPI.TargetMatchExact}}),
		"many patterns":  translateTargetsToMatchConditions([]policyAPI.Target{{Kind: "Pod", Names: []string{"a", "b", "c-*", "d-*", "e?f", "g?h"}, Match: policyAPI.TargetMatchExact}}),
		"escaping":       translateTargetsToMatchConditions([]policyAPI.Target{{Kind: "Deployment", Namespaces: []string{`n"s\`}, Names: []string{`a"b\c`, `a"b\?`}}, {Kind: "Pod", Names: []string{`a"b\`}}}),
		"no targets":     translateTargetsToMatchConditions(nil),
		"chart-operator": chartOperatorMatchConditions([]string{"Namespace"}),
	} {
		t.Run(name, func(t *testing.T) {
			if _, errs := kcompiler.CompileMatchConditions(field.NewPath("spec", "matchConditions"), env, conds...); len(errs) > 0 {
				t.Fatalf("kyverno rejected %q: %v", conds[0].Expression, errs.ToAggregate())
			}
		})
	}
}

// Many names share one exists() over a list, so the name is not repeated per pattern. A long list
// must stay well under CEL's size limit, and match as before.
func TestManyNamesStayUnderSizeLimit(t *testing.T) {
	// arrange
	names := make([]string, 0, 300)
	for i := range 300 {
		names = append(names, fmt.Sprintf("app-%03d-*", i))
	}
	var targets []policyAPI.Target
	for _, kind := range []string{"Deployment", "ReplicaSet", "Pod"} {
		targets = append(targets, policyAPI.Target{Kind: kind, Namespaces: []string{"default"}, Names: names, Match: policyAPI.TargetMatchExact})
	}

	// act
	conds := translateTargetsToMatchConditions(targets)

	// assert
	assert.Less(t, expressionSize(conds), MaxExpressionSize/4)
	assert.True(t, eval(t, conds, obj("Deployment", "default", "app-150-web", ""), nil))
	assert.True(t, eval(t, conds, obj("Pod", "default", "", "app-299-web-"), nil))
	assert.False(t, eval(t, conds, obj("Deployment", "default", "app-300-web", ""), nil))
	assert.False(t, eval(t, conds, obj("Deployment", "other", "app-150-web", ""), nil))
}

func TestManyGlobsMatch(t *testing.T) {
	// arrange
	conds := translateTargetsToMatchConditions([]policyAPI.Target{{Kind: "Pod", Names: []string{"a?c", "x*z"}, Match: policyAPI.TargetMatchExact}})

	// act and assert
	assert.True(t, eval(t, conds, obj("Pod", "default", "abc", ""), nil))
	assert.True(t, eval(t, conds, obj("Pod", "default", "x-z", ""), nil))
	assert.False(t, eval(t, conds, obj("Pod", "default", "abcd", ""), nil))
}

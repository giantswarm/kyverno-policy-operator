package controller

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	policyAPI "github.com/giantswarm/policy-api/api/v1alpha1"
	kubeutils "github.com/kyverno/kyverno/pkg/utils/kube"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
)

const (
	TargetsMatchConditionName       = "gspolex-targets"
	ChartOperatorMatchConditionName = "chart-operator-sa"
	ChartOperatorUsername           = "system:serviceaccount:giantswarm:chart-operator"
)

// MaxExpressionSize is CEL's limit on the code points in one expression. Kyverno cannot compile a
// policy with an exception over the limit: it keeps the policy as it was and ignores every later
// change to its exceptions, and after a restart it does not load the policy at all.
const MaxExpressionSize = 100_000

// expressionSize returns the code points of the longest match condition.
func expressionSize(conditions []admissionregistrationv1.MatchCondition) int {
	size := 0
	for _, c := range conditions {
		size = max(size, utf8.RuneCountInString(c.Expression))
	}
	return size
}

// objectName falls back to generateName for objects that the API server names after admission,
// such as Pods created by a ReplicaSet.
const objectName = `(object.?metadata.?name.orValue("") != "" ? object.metadata.name : object.?metadata.?generateName.orValue(""))`

// Target namespaces are compared with the object's namespace, and for a Namespace with its own
// name, as in Kyverno's namespace matching for legacy exceptions. A wildcard kind decides by the
// object's kind.
const (
	objectNamespace         = `object.?metadata.?namespace.orValue("")`
	namespaceName           = `object.?metadata.?name.orValue("")`
	objectNamespaceOrItself = `(object.kind == "Namespace" ? ` + namespaceName + ` : ` + objectNamespace + `)`
)

// translateTargetsToMatchConditions turns gspolex targets into one CEL match condition that is true
// when any target matches, with one target per line. A null object (DELETE) never matches, and no
// targets match nothing: an exception without match conditions would exempt every resource.
// Targets with a subresource kind are left out, see unsupportedTargetKinds.
func translateTargetsToMatchConditions(targets []policyAPI.Target) []admissionregistrationv1.MatchCondition {
	parts := make([]string, 0, len(targets))
	for _, target := range targets {
		if expression, ok := targetExpression(target); ok {
			parts = append(parts, expression)
		}
	}
	expression := "false"
	if len(parts) > 0 {
		expression = "object != null && (\n" + indent(strings.Join(parts, " ||\n")) + "\n)"
	}
	return []admissionregistrationv1.MatchCondition{{Name: TargetsMatchConditionName, Expression: expression}}
}

// unsupportedTargetKinds lists the target kinds a CEL exception cannot express: a subresource such
// as "Pod/exec", or an empty kind.
func unsupportedTargetKinds(targets []policyAPI.Target) []string {
	var kinds []string
	for _, target := range targets {
		if _, ok := targetExpression(target); !ok {
			kinds = append(kinds, target.Kind)
		}
	}
	return kinds
}

// targetExpression matches a target. With match Workload (the default) it matches like the
// legacy exception: every name is cut to 58 characters and gets a trailing "*" (see formatNames),
// for the target kind and for the kinds its controller creates (see generateExceptionKinds). With
// Exact it matches the names as written, where "*" and "?" are wildcards, and only the target
// kind. The kind uses Kyverno's format: "Kind", "version/Kind" or "group/version/Kind", each part
// may be a wildcard, and "*" is any kind. Missing namespaces or names match any. It reports false
// for a kind it cannot express.
func targetExpression(target policyAPI.Target) (string, bool) {
	group, version, kind, subresource := kubeutils.ParseKindSelector(target.Kind)
	if kind == "" || subresource != "" {
		return "", false
	}
	exact := target.Match == policyAPI.TargetMatchExact
	names := target.Names
	if !exact {
		names = formatNames(names)
	}
	name := anyPattern(objectName, names)
	namespace := anyPattern(namespaceOf(kind), target.Namespaces)
	own := allOf(apiVersionPattern(group, version), kindPattern(kind), name)
	kinds := generateExceptionKinds(kind)
	if exact || len(kinds) == 1 {
		return "(" + allOf(namespace, own) + ")", true
	}
	// The derived kinds are namespaced, so they always use the object's namespace.
	derivedNamespace := anyPattern(objectNamespace, target.Namespaces)
	derived := allOf(oneOf("object.kind", kinds[1:]), name)
	if namespace != derivedNamespace {
		return "(\n  (" + allOf(namespace, own) + ") ||\n  (" + allOf(derivedNamespace, derived) + ")\n)", true
	}
	clause := "(\n  (" + own + ") ||\n  (" + derived + ")\n)"
	if namespace == "" {
		return clause, true
	}
	return "(" + namespace + " && " + clause + ")", true
}

// namespaceOf is the value a target's namespaces are compared with for objects of the target kind:
// a Namespace's own name, the object's namespace, or for a wildcard kind either one, depending on
// the object's kind.
func namespaceOf(kind string) string {
	switch {
	case kind == "Namespace":
		return namespaceName
	case strings.ContainsAny(kind, "*?"):
		return objectNamespaceOrItself
	default:
		return objectNamespace
	}
}

// kindPattern matches object.kind, or any kind for "*".
func kindPattern(kind string) string {
	if kind == "*" {
		return ""
	}
	return anyPattern("object.kind", []string{kind})
}

// apiVersionPattern matches object.apiVersion for a Kyverno group and version. A "*" group also
// matches the core group, whose apiVersion has no group part. An empty group is the core group
// only, so a wildcard version must not match a "group/version" apiVersion.
func apiVersionPattern(group, version string) string {
	switch {
	case group == "*" && version == "*":
		return ""
	case group == "*":
		return anyPattern("object.apiVersion", []string{version, "*/" + version})
	case group == "":
		return allOf(anyPattern("object.apiVersion", []string{version}), `!object.apiVersion.contains("/")`)
	default:
		return anyPattern("object.apiVersion", []string{group + "/" + version})
	}
}

// anyPattern is true when value matches any of the glob patterns, or "" (any value) when there are
// none. Exact values become == or in, a single trailing * becomes startsWith, and other globs an
// anchored regex.
func anyPattern(value string, patterns []string) string {
	if len(patterns) == 0 {
		return ""
	}
	var exact, prefixes, regexes []string
	for _, pattern := range patterns {
		prefix, trailingStar := strings.CutSuffix(pattern, "*")
		switch {
		case !strings.ContainsAny(pattern, "*?"):
			exact = append(exact, pattern)
		case trailingStar && !strings.ContainsAny(prefix, "*?"):
			prefixes = append(prefixes, prefix)
		default:
			regexes = append(regexes, globToRegex(pattern))
		}
	}
	var parts []string
	if len(exact) > 0 {
		parts = append(parts, oneOf(value, exact))
	}
	for _, call := range []string{anyCall(value, "startsWith", prefixes), anyCall(value, "matches", regexes)} {
		if call != "" {
			parts = append(parts, call)
		}
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return "(" + strings.Join(parts, " || ") + ")"
}

// anyCall is true when value.fn(arg) is true for any of the arguments, or "" when there are none.
// More than one argument becomes a single exists() over a list, so value, which may be the long
// objectName, is written once and not once per argument.
func anyCall(value, fn string, args []string) string {
	switch len(args) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("%s.%s(%s)", value, fn, strconv.Quote(args[0]))
	default:
		return fmt.Sprintf("[%s].exists(p, %s.%s(p))", quoteAll(args), value, fn)
	}
}

// oneOf is true when value equals one of the given values.
func oneOf(value string, values []string) string {
	if len(values) == 1 {
		return fmt.Sprintf("%s == %s", value, strconv.Quote(values[0]))
	}
	return fmt.Sprintf("%s in [%s]", value, quoteAll(values))
}

// allOf joins the clauses with &&, leaving out empty and "true" ones, and is true when none are left.
func allOf(clauses ...string) string {
	nonEmpty := make([]string, 0, len(clauses))
	for _, clause := range clauses {
		if clause != "" && clause != "true" {
			nonEmpty = append(nonEmpty, clause)
		}
	}
	if len(nonEmpty) == 0 {
		return "true"
	}
	return strings.Join(nonEmpty, " && ")
}

// indent indents every line by two spaces.
func indent(s string) string {
	return "  " + strings.ReplaceAll(s, "\n", "\n  ")
}

// globToRegex converts a Kyverno-style wildcard (* and ?) into an anchored RE2 expression.
func globToRegex(pattern string) string {
	var b strings.Builder
	b.WriteString("^")
	for _, r := range pattern {
		switch r {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString("$")
	return b.String()
}

func quoteAll(values []string) string {
	quoted := make([]string, 0, len(values))
	for _, v := range values {
		quoted = append(quoted, strconv.Quote(v))
	}
	return strings.Join(quoted, ", ")
}

// chartOperatorMatchConditions exempts chart-operator's CREATE and UPDATE of the given kinds, with
// one check per line. Kinds may use Kyverno's "Kind", "version/Kind" or "group/version/Kind"
// format, and the group and version are checked too. A kind with a subresource cannot be checked on
// the object and is left out. Background scans have no request, so request is checked for null
// before it is read.
func chartOperatorMatchConditions(kinds []string) []admissionregistrationv1.MatchCondition {
	clauses := make([]string, 0, len(kinds))
	for _, k := range kinds {
		group, version, kind, subresource := kubeutils.ParseKindSelector(k)
		if kind == "" || subresource != "" {
			continue
		}
		clause := "(" + allOf(apiVersionPattern(group, version), kindPattern(kind)) + ")"
		if !slices.Contains(clauses, clause) {
			clauses = append(clauses, clause)
		}
	}
	kindCheck := "false"
	if len(clauses) > 0 {
		kindCheck = "(" + strings.Join(clauses, " || ") + ")"
	}
	return []admissionregistrationv1.MatchCondition{{
		Name: ChartOperatorMatchConditionName,
		Expression: fmt.Sprintf(`request != null && has(request.userInfo) && has(request.userInfo.username) &&
request.userInfo.username == %s &&
request.operation in ["CREATE", "UPDATE"] &&
object != null && %s`,
			strconv.Quote(ChartOperatorUsername), kindCheck),
	}}
}

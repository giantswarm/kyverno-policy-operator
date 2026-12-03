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
	"testing"

	policiesv1 "github.com/kyverno/api/api/policies.kyverno.io/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func fullScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := policiesv1.Install(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestResolvePolicyRefs(t *testing.T) {
	const name = "disallow-privileged-containers"
	meta := metav1.ObjectMeta{Name: name}

	// A scheme that only knows ValidatingPolicy stands in for a cluster
	// where the other CEL CRDs are not installed.
	vpolOnly := runtime.NewScheme()
	vpolOnly.AddKnownTypes(schema.GroupVersion(policiesv1.GroupVersion), &policiesv1.ValidatingPolicy{}, &policiesv1.ValidatingPolicyList{})

	tests := []struct {
		name         string
		scheme       *runtime.Scheme
		objects      []client.Object
		wantKinds    []string
		wantResolved bool
	}{
		{"validating policy", fullScheme(t), []client.Object{&policiesv1.ValidatingPolicy{ObjectMeta: meta}}, []string{"ValidatingPolicy"}, true},
		{"validating and mutating policy", fullScheme(t), []client.Object{&policiesv1.ValidatingPolicy{ObjectMeta: meta}, &policiesv1.MutatingPolicy{ObjectMeta: meta}}, []string{"ValidatingPolicy", "MutatingPolicy"}, true},
		{"no policy falls back to ValidatingPolicy", fullScheme(t), nil, []string{"ValidatingPolicy"}, false},
		{"missing CRDs are not errors", vpolOnly, []client.Object{&policiesv1.ValidatingPolicy{ObjectMeta: meta}}, []string{"ValidatingPolicy"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(tt.scheme).WithObjects(tt.objects...).Build()
			refs, resolved, err := resolvePolicyRefs(context.Background(), c, name)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if resolved != tt.wantResolved {
				t.Errorf("resolved = %v, want %v", resolved, tt.wantResolved)
			}
			var kinds []string
			for _, ref := range refs {
				if ref.Name != name {
					t.Errorf("ref name = %q, want %q", ref.Name, name)
				}
				kinds = append(kinds, ref.Kind)
			}
			if len(kinds) != len(tt.wantKinds) {
				t.Fatalf("kinds = %v, want %v", kinds, tt.wantKinds)
			}
			for i := range kinds {
				if kinds[i] != tt.wantKinds[i] {
					t.Errorf("kinds = %v, want %v", kinds, tt.wantKinds)
				}
			}
		})
	}
}

func TestServedCELPolicyKinds(t *testing.T) {
	gv := schema.GroupVersion(policiesv1.GroupVersion)
	tests := []struct {
		name  string
		kinds []schema.GroupVersionKind
		want  []string
	}{
		{"all served", []schema.GroupVersionKind{gv.WithKind("ValidatingPolicy"), gv.WithKind("MutatingPolicy"), gv.WithKind("ImageValidatingPolicy")}, []string{"ValidatingPolicy", "MutatingPolicy", "ImageValidatingPolicy"}},
		{"MutatingPolicy CRD missing", []schema.GroupVersionKind{gv.WithKind("ValidatingPolicy"), gv.WithKind("ImageValidatingPolicy")}, []string{"ValidatingPolicy", "ImageValidatingPolicy"}},
		{"MutatingPolicy only in an older version", []schema.GroupVersionKind{gv.WithKind("ValidatingPolicy"), {Group: gv.Group, Version: "v1alpha1", Kind: "MutatingPolicy"}}, []string{"ValidatingPolicy"}},
		{"none served", nil, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// arrange
			mapper := meta.NewDefaultRESTMapper(nil)
			for _, gvk := range tt.kinds {
				mapper.Add(gvk, meta.RESTScopeRoot)
			}

			// act
			got, err := servedCELPolicyKinds(mapper)

			// assert
			require.NoError(t, err)
			kinds := []string{}
			for _, k := range got {
				kinds = append(kinds, k.kind)
			}
			assert.Equal(t, tt.want, kinds)
		})
	}
}

// A discovery error is returned instead of being taken for a missing CRD.
func TestServedCELPolicyKindsDiscoveryFails(t *testing.T) {
	// arrange
	errDiscovery := errors.New("discovery timed out")

	// act
	_, err := servedCELPolicyKinds(failingMapper{err: errDiscovery})

	// assert
	require.ErrorIs(t, err, errDiscovery)
}

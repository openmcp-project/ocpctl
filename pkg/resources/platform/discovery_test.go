package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	discoverypkg "github.com/openmcp-project/extensibility-utils/pkg/discovery"
	"github.com/openmcp-project/ocpctl/pkg/config"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	v2 "ocm.software/open-component-model/bindings/go/descriptor/v2"
	ocmv1alpha1 "ocm.software/open-component-model/bindings/go/kubernetes/controller/api/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const testNamespace = "openmcp-system"

// TestComponentResolves verifies that a component with ImageAccessURL/ChartAccessURL set gets
// an "image" and a "helmChart" resource and the expected labels.
func TestComponentResolves(t *testing.T) {
	ctx := context.Background()
	spec := config.ComponentSpec{
		Name: "crossplane",
		Discoveries: map[string][]config.ComponentConfig{
			"crossplane": {{
				Version:        "v1.0.0",
				ImageAccessURL: "ghcr.io/openmcp-project/crossplane-image:2.4.2",
				ChartAccessURL: "ghcr.io/openmcp-project/crossplane-chart:2.4.2",
			}},
		},
	}

	cl := fakeClient(t, buildObjects(t, spec)...)

	disc := &ocmv1alpha1.Discovery{}
	key := client.ObjectKey{Namespace: testNamespace, Name: fmt.Sprintf("sp-%s-%s", spec.Name, "crossplane")}
	if err := cl.Get(ctx, key, disc); err != nil {
		t.Fatalf("get discovery %s: %v", key.Name, err)
	}

	descs := componentDescriptors(t, disc)
	if len(descs) != 1 {
		t.Fatalf("got %d descriptors, want 1", len(descs))
	}

	comp := descriptor(t, descs, "crossplane")
	if comp.Component.Version != "v1.0.0" {
		t.Errorf("version = %q, want v1.0.0", comp.Component.Version)
	}
	if got := resourceURL(t, comp, discoverypkg.TypeImage); got != "ghcr.io/openmcp-project/crossplane-image:2.4.2" {
		t.Errorf("image url = %q", got)
	}
	if got := resourceURL(t, comp, discoverypkg.TypeChart); got != "ghcr.io/openmcp-project/crossplane-chart:2.4.2" {
		t.Errorf("chart url = %q", got)
	}
	if got := labelValue(t, comp, componentTypeKey(spec.Name)); got != "crossplane" {
		t.Errorf("componentType label = %q, want crossplane", got)
	}
	if got := labelValue(t, comp, componentMatchKey(spec.Name)); got != "crossplane" {
		t.Errorf("component-match label = %q, want crossplane", got)
	}
}

// TestMultipleComponentsResolve verifies that a discovery ID with several named components
// produces one descriptor per component, each with its own version and image access URL.
func TestMultipleComponentsResolve(t *testing.T) {
	ctx := context.Background()
	spec := config.ComponentSpec{
		Name: "crossplane",
		Discoveries: map[string][]config.ComponentConfig{
			"providers": {
				{
					Name:           "provider-btp",
					Version:        "v2.3.2",
					ImageAccessURL: "ghcr.io/sap/crossplane-provider-btp:v2.3.2",
				},
				{
					Name:           "provider-kubernetes",
					Version:        "v1.4.1",
					ImageAccessURL: "ghcr.io/crossplane-contrib/provider-kubernetes:v1.4.1",
				},
			},
		},
	}

	cl := fakeClient(t, buildObjects(t, spec)...)

	disc := &ocmv1alpha1.Discovery{}
	key := client.ObjectKey{Namespace: testNamespace, Name: fmt.Sprintf("sp-%s-%s", spec.Name, "providers")}
	if err := cl.Get(ctx, key, disc); err != nil {
		t.Fatalf("get discovery %s: %v", key.Name, err)
	}

	descs := componentDescriptors(t, disc)
	if len(descs) != 2 {
		t.Fatalf("got %d descriptors, want 2", len(descs))
	}

	btp := descriptor(t, descs, "provider-btp")
	if btp.Component.Version != "v2.3.2" {
		t.Errorf("provider-btp version = %q, want v2.3.2", btp.Component.Version)
	}
	if got := resourceURL(t, btp, discoverypkg.TypeImage); got != "ghcr.io/sap/crossplane-provider-btp:v2.3.2" {
		t.Errorf("provider-btp image url = %q", got)
	}

	k8s := descriptor(t, descs, "provider-kubernetes")
	if k8s.Component.Version != "v1.4.1" {
		t.Errorf("provider-kubernetes version = %q, want v1.4.1", k8s.Component.Version)
	}
	if got := resourceURL(t, k8s, discoverypkg.TypeImage); got != "ghcr.io/crossplane-contrib/provider-kubernetes:v1.4.1" {
		t.Errorf("provider-kubernetes image url = %q", got)
	}
}

// TestDiscoveryWithoutComponentsIsEmpty verifies that a discovery ID with an empty component
// list yields a Discovery with no components.
func TestDiscoveryWithoutComponentsIsEmpty(t *testing.T) {
	spec := config.ComponentSpec{
		Name: "crossplane",
		Discoveries: map[string][]config.ComponentConfig{
			"crossplane": {},
		},
	}

	discs := buildDiscoveries(t, spec)
	if len(discs) != 1 {
		t.Fatalf("got %d discoveries, want 1", len(discs))
	}
	if n := len(discs[0].Status.Components); n != 0 {
		t.Errorf("status.components has %d entries, want 0", n)
	}
}

// TestComponentWithoutVersionErrors verifies that a component missing a version is rejected.
func TestComponentWithoutVersionErrors(t *testing.T) {
	spec := config.ComponentSpec{
		Name: "crossplane",
		Discoveries: map[string][]config.ComponentConfig{
			"crossplane": {{Name: "crossplane", ImageAccessURL: "ghcr.io/openmcp-project/crossplane-image:2.4.2"}},
		},
	}

	_, err := DiscoveryObjects(spec, testNamespace)
	if err == nil {
		t.Fatal("expected error for component without version, got nil")
	}
	if !strings.Contains(err.Error(), "requires a version") {
		t.Errorf("error = %q, want it to mention \"requires a version\"", err)
	}
}

// TestBaseComponentObject verifies the base component's spec and pre-populated status.
func TestBaseComponentObject(t *testing.T) {
	ctx := context.Background()
	r := BaseComponentObject(testNamespace)
	comp := r.Object.(*ocmv1alpha1.Component)
	if err := r.MutateFn(ctx); err != nil {
		t.Fatalf("MutateFn error: %v", err)
	}
	if err := r.MutateStatusFn(ctx); err != nil {
		t.Fatalf("MutateStatusFn error: %v", err)
	}

	if comp.Name != baseComponentName {
		t.Errorf("name = %q, want %q", comp.Name, baseComponentName)
	}
	if comp.Namespace != testNamespace {
		t.Errorf("namespace = %q, want %q", comp.Namespace, testNamespace)
	}
	if comp.Spec.Component != baseComponentName {
		t.Errorf("spec.component = %q, want %q", comp.Spec.Component, baseComponentName)
	}
	if comp.Spec.Semver != baseComponentVersion {
		t.Errorf("spec.semver = %q, want %q", comp.Spec.Semver, baseComponentVersion)
	}

	if comp.Status.Component.Version != baseComponentVersion {
		t.Errorf("status.component.version = %q, want %q", comp.Status.Component.Version, baseComponentVersion)
	}
	if comp.Status.Component.RepositorySpec == nil {
		t.Fatal("status.component.repositorySpec is nil")
	}
	var repo struct {
		Type    string `json:"type"`
		BaseURL string `json:"baseUrl"`
	}
	if err := json.Unmarshal(comp.Status.Component.RepositorySpec.Raw, &repo); err != nil {
		t.Fatalf("unmarshal repositorySpec: %v", err)
	}
	if repo.Type != "OCIRepository" {
		t.Errorf("repositorySpec.type = %q, want OCIRepository", repo.Type)
	}
	if repo.BaseURL != repositoryBaseURL {
		t.Errorf("repositorySpec.baseUrl = %q, want %q", repo.BaseURL, repositoryBaseURL)
	}
}

// buildObjects builds the base component plus every Discovery runs their mutate
// functions so the returned objects carry the expected spec and status.
func buildObjects(t *testing.T, spec config.ComponentSpec) []client.Object {
	t.Helper()
	ctx := context.Background()

	base := BaseComponentObject(testNamespace)
	if err := base.MutateFn(ctx); err != nil {
		t.Fatalf("base MutateFn error: %v", err)
	}
	if err := base.MutateStatusFn(ctx); err != nil {
		t.Fatalf("base MutateStatusFn error: %v", err)
	}

	objs := []client.Object{base.Object}
	for _, disc := range buildDiscoveries(t, spec) {
		objs = append(objs, disc)
	}
	return objs
}

// buildDiscoveries builds the Discovery resources and runs their mutate functions.
func buildDiscoveries(t *testing.T, spec config.ComponentSpec) []*ocmv1alpha1.Discovery {
	t.Helper()
	ctx := context.Background()

	rs, err := DiscoveryObjects(spec, testNamespace)
	if err != nil {
		t.Fatalf("DiscoveryObjects error: %v", err)
	}

	out := make([]*ocmv1alpha1.Discovery, 0, len(rs))
	for _, r := range rs {
		if err := r.MutateFn(ctx); err != nil {
			t.Fatalf("discovery MutateFn error: %v", err)
		}
		if err := r.MutateStatusFn(ctx); err != nil {
			t.Fatalf("discovery MutateStatusFn error: %v", err)
		}
		out = append(out, r.Object.(*ocmv1alpha1.Discovery))
	}
	return out
}

func fakeClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	scheme := k8sruntime.NewScheme()
	if err := ocmv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("register ocm scheme: %v", err)
	}
	return fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(objs...).
		WithStatusSubresource(&ocmv1alpha1.Discovery{}, &ocmv1alpha1.Component{}).
		Build()
}

// componentDescriptors decodes the component descriptors stored in a Discovery's status, keyed by name.
func componentDescriptors(t *testing.T, disc *ocmv1alpha1.Discovery) map[string]v2.Descriptor {
	t.Helper()
	out := make(map[string]v2.Descriptor, len(disc.Status.Components))
	for _, raw := range disc.Status.Components {
		var desc v2.Descriptor
		if err := json.Unmarshal(raw.Raw, &desc); err != nil {
			t.Fatalf("unmarshal descriptor: %v", err)
		}
		out[desc.Component.Name] = desc
	}
	return out
}

// descriptor returns the named descriptor or fails the test.
func descriptor(t *testing.T, descs map[string]v2.Descriptor, name string) v2.Descriptor {
	t.Helper()
	desc, ok := descs[name]
	if !ok {
		t.Fatalf("no descriptor for component %q", name)
	}
	return desc
}

// resourceURL returns the OCI image reference of the first resource of the given type.
func resourceURL(t *testing.T, desc v2.Descriptor, resType discoverypkg.ResourceIdentifier) string {
	t.Helper()
	for _, r := range desc.Component.Resources {
		if r.Type != string(resType) {
			continue
		}
		if r.Access == nil {
			t.Fatalf("resource %q has no access", r.Name)
		}
		var access struct {
			ImageReference string `json:"imageReference"`
		}
		if err := json.Unmarshal(r.Access.Data, &access); err != nil {
			t.Fatalf("unmarshal access: %v", err)
		}
		return access.ImageReference
	}
	t.Fatalf("no resource of type %q in component %q", resType, desc.Component.Name)
	return ""
}

// labelValue returns the string value of the component-level label with the given key.
func labelValue(t *testing.T, desc v2.Descriptor, key string) string {
	t.Helper()
	for _, l := range desc.Component.Labels {
		if l.Name != key {
			continue
		}
		var v string
		if err := json.Unmarshal(l.Value, &v); err != nil {
			t.Fatalf("unmarshal label %q: %v", key, err)
		}
		return v
	}
	t.Fatalf("no label %q on component %q", key, desc.Component.Name)
	return ""
}

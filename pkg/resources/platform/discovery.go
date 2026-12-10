package platform

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	discoverypkg "github.com/openmcp-project/extensibility-utils/pkg/discovery"
	"github.com/openmcp-project/ocpctl/pkg/config"
	"github.com/openmcp-project/ocpctl/pkg/resources"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/util/yaml"
	v2 "ocm.software/open-component-model/bindings/go/descriptor/v2"
	ocmv1alpha1 "ocm.software/open-component-model/bindings/go/kubernetes/controller/api/v1alpha1"
	"ocm.software/open-component-model/bindings/go/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	baseComponentName    = "releasechannel"
	repositoryBaseURL    = "ghcr.io/openmcp-project"
	baseComponentVersion = "v1.0.0"
	labelDomain          = "services.open-control-plane.io"
)

//go:embed discovery_crds.yaml
var ocmCRDsFile []byte

// InstallOCMCRDs parses the embedded OCM CRDs, applies them to the cluster and waits for each to become established before returning.
func InstallOCMCRDs(ctx context.Context, c client.Client) error {
	crds, err := parseOCMCRDs()
	if err != nil {
		return err
	}
	for _, desired := range crds {
		crd := &apiextensionsv1.CustomResourceDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: desired.Name},
		}
		if _, err := controllerutil.CreateOrUpdate(ctx, c, crd, func() error {
			crd.Spec = desired.Spec
			return nil
		}); err != nil {
			return fmt.Errorf("applying crd %s: %w", desired.Name, err)
		}
		if err := waitForCRDEstablished(ctx, c, desired.Name); err != nil {
			return fmt.Errorf("waiting for crd %s: %w", desired.Name, err)
		}
	}
	return nil
}

// parseOCMCRDs reads the set of embedded OCM CRDs.
func parseOCMCRDs() ([]*apiextensionsv1.CustomResourceDefinition, error) {
	crds := []*apiextensionsv1.CustomResourceDefinition{}
	decoder := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(ocmCRDsFile), 100)
	for {
		crd := &apiextensionsv1.CustomResourceDefinition{}
		err := decoder.Decode(crd)
		if errors.Is(err, io.EOF) {
			return crds, nil
		}
		if err != nil {
			return nil, err
		}
		if crd.Name == "" {
			continue
		}
		crds = append(crds, crd)
	}
}

// waitForCRDEstablished polls until the named CRD reports the established condition.
func waitForCRDEstablished(ctx context.Context, c client.Client, name string) error {
	return wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
		crd := &apiextensionsv1.CustomResourceDefinition{}
		if err := c.Get(ctx, client.ObjectKey{Name: name}, crd); err != nil {
			return false, err
		}
		for _, cond := range crd.Status.Conditions {
			if cond.Type == apiextensionsv1.Established && cond.Status == apiextensionsv1.ConditionTrue {
				return true, nil
			}
		}
		return false, nil
	})
}

// BaseComponentObject creates the base component for discoverable components.
func BaseComponentObject(ns string) *resources.Resource {
	obj := &ocmv1alpha1.Component{
		ObjectMeta: metav1.ObjectMeta{
			Name:      baseComponentName,
			Namespace: ns,
		},
	}
	mf := func(ctx context.Context) error {
		obj.Spec = ocmv1alpha1.ComponentSpec{
			RepositoryRef: corev1.LocalObjectReference{Name: baseComponentName},
			Component:     baseComponentName,
			Semver:        baseComponentVersion,
			Interval:      metav1.Duration{Duration: time.Hour},
		}
		return nil
	}
	msf := func(ctx context.Context) error {
		repoSpec, err := json.Marshal(map[string]any{
			"type":    "OCIRepository",
			"baseUrl": repositoryBaseURL,
		})
		if err != nil {
			return fmt.Errorf("marshal repositorySpec: %w", err)
		}
		obj.Status.Component = ocmv1alpha1.ComponentInfo{
			RepositorySpec: &apiextensionsv1.JSON{Raw: repoSpec},
			Component:      baseComponentName,
			Version:        baseComponentVersion,
		}
		return nil
	}

	return &resources.Resource{
		Object:         obj,
		MutateFn:       mf,
		MutateStatusFn: msf,
	}
}

// DiscoveryObjects creates the discovery objects based on the provided ComponentSpec.
func DiscoveryObjects(componentSpec config.ComponentSpec, ns string) ([]*resources.Resource, error) {
	var discoveryResources []*resources.Resource

	for discID, discConfig := range componentSpec.Discoveries {
		components, err := buildComponents(discID, discConfig, componentSpec.Name)
		if err != nil {
			return nil, fmt.Errorf("building components for discovery %q: %w", discID, err)
		}

		obj := &ocmv1alpha1.Discovery{
			ObjectMeta: metav1.ObjectMeta{
				Name:      fmt.Sprintf("sp-%s-%s", componentSpec.Name, discID),
				Namespace: ns,
			},
		}

		mf := func(ctx context.Context) error {
			obj.Spec = ocmv1alpha1.DiscoverySpec{
				ComponentRef:      corev1.LocalObjectReference{Name: baseComponentName},
				ComponentSelector: defaultComponentSelector(componentSpec.Name, discID),
			}
			return nil
		}
		msf := func(ctx context.Context) error {
			obj.Status.Components = components
			obj.Status.ObservedGeneration = obj.Generation
			apimeta.SetStatusCondition(&obj.Status.Conditions, metav1.Condition{
				Type:               "Ready",
				Status:             metav1.ConditionTrue,
				Reason:             "DiscoveryReady",
				Message:            "discovery populated by ocpctl",
				ObservedGeneration: obj.Generation,
			})
			return nil
		}

		discoveryResources = append(discoveryResources, &resources.Resource{
			Object:         obj,
			MutateFn:       mf,
			MutateStatusFn: msf,
		})
	}

	return discoveryResources, nil
}

func buildComponents(discID string, componentConfigs []config.ComponentConfig, providerName string) ([]apiextensionsv1.JSON, error) {
	components := make([]apiextensionsv1.JSON, 0, len(componentConfigs))
	for _, cc := range componentConfigs {
		if cc.Version == "" {
			return nil, fmt.Errorf("component for discovery %q requires a version", discID)
		}
		name := cc.Name
		if name == "" {
			name = discID
		}
		desc, err := buildDescriptor(providerName, discID, name, cc)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(desc)
		if err != nil {
			return nil, fmt.Errorf("marshal component descriptor %q: %w", name, err)
		}
		components = append(components, apiextensionsv1.JSON{Raw: raw})
	}
	return components, nil
}

func buildDescriptor(provider, discID, name string, cc config.ComponentConfig) (v2.Descriptor, error) {
	typeLabel, err := stringLabel(componentTypeKey(provider), discID)
	if err != nil {
		return v2.Descriptor{}, err
	}
	matchLabel, err := stringLabel(componentMatchKey(provider), name)
	if err != nil {
		return v2.Descriptor{}, err
	}

	resInputs := componentResources(cc)
	res := make([]v2.Resource, 0, len(resInputs))
	for _, r := range resInputs {
		access, err := ociImageAccess(r.url)
		if err != nil {
			return v2.Descriptor{}, err
		}
		res = append(res, v2.Resource{
			ElementMeta: v2.ElementMeta{ObjectMeta: v2.ObjectMeta{Name: r.name, Version: cc.Version}},
			Type:        string(r.resourceType),
			Access:      access,
		})
	}

	return v2.Descriptor{
		Meta: v2.Meta{Version: "v2"},
		Component: v2.Component{
			ComponentMeta: v2.ComponentMeta{ObjectMeta: v2.ObjectMeta{
				Name:    name,
				Version: cc.Version,
				Labels:  []v2.Label{typeLabel, matchLabel},
			}},
			Resources: res,
		},
	}, nil
}

// resourceInput is a single resolvable resource derived from a component's access URLs.
type resourceInput struct {
	name         string
	resourceType discoverypkg.ResourceIdentifier
	url          string
}

func componentResources(cc config.ComponentConfig) []resourceInput {
	var res []resourceInput
	if cc.ImageAccessURL != "" {
		res = append(res, resourceInput{
			name:         string(discoverypkg.TypeImage),
			resourceType: discoverypkg.TypeImage,
			url:          cc.ImageAccessURL,
		})
	}
	if cc.ChartAccessURL != "" {
		res = append(res, resourceInput{
			name:         string(discoverypkg.TypeChart),
			resourceType: discoverypkg.TypeChart,
			url:          cc.ChartAccessURL,
		})
	}
	return res
}

func ociImageAccess(url string) (*runtime.Raw, error) {
	data, err := json.Marshal(map[string]string{"type": "OCIImage", "imageReference": url})
	if err != nil {
		return nil, err
	}
	return &runtime.Raw{
		Type: runtime.NewUnversionedType("OCIImage"),
		Data: data,
	}, nil
}

func stringLabel(key, value string) (v2.Label, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return v2.Label{}, err
	}
	return v2.Label{Name: key, Value: raw}, nil
}

func defaultComponentSelector(providerName, componentType string) *ocmv1alpha1.Selector {
	return &ocmv1alpha1.Selector{
		MatchLabels: map[string]string{componentTypeKey(providerName): componentType},
	}
}

func componentTypeKey(provider string) string {
	return fmt.Sprintf("%s.%s/componentType", provider, labelDomain)
}

func componentMatchKey(provider string) string {
	return fmt.Sprintf("%s.%s/component", provider, labelDomain)
}

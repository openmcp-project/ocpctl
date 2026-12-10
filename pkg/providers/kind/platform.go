package kind

import (
	"fmt"

	clustersv1alpha1 "github.com/openmcp-project/openmcp-operator/api/clusters/v1alpha1"
	providerv1alpha1 "github.com/openmcp-project/openmcp-operator/api/provider/v1alpha1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	ocmv1alpha1 "ocm.software/open-component-model/bindings/go/kubernetes/controller/api/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/kind/pkg/apis/config/v1alpha4"
	"sigs.k8s.io/kind/pkg/cluster"
)

// EnsurePlatformCluster creates the kind cluster for the platform components if
// it does not already exist. Returns true if the cluster was newly created.
func EnsurePlatformCluster(environment string, provider *cluster.Provider) (bool, error) {
	name := PlatformClusterName(environment)

	existing, err := provider.List()
	if err != nil {
		return false, fmt.Errorf("listing kind clusters: %w", err)
	}
	for _, c := range existing {
		if c == name {
			return false, nil
		}
	}

	return true, provider.Create(name, cluster.CreateWithV1Alpha4Config(&v1alpha4.Cluster{
		Nodes: []v1alpha4.Node{
			{
				Role: v1alpha4.ControlPlaneRole,
				ExtraMounts: []v1alpha4.Mount{
					{
						HostPath:      "/var/run/docker.sock",
						ContainerPath: "/var/run/host-docker.sock",
					},
				},
			},
		},
	}))
}

// PlatformClusterClient returns a controller-runtime client for the platform cluster of the given environment.
func PlatformClusterClient(environment string, provider *cluster.Provider) (client.Client, error) {
	name := PlatformClusterName(environment)

	kubeconfig, err := provider.KubeConfig(name, false)
	if err != nil {
		return nil, fmt.Errorf("getting kubeconfig for cluster %q: %w", name, err)
	}

	restConfig, err := clientcmd.RESTConfigFromKubeConfig([]byte(kubeconfig))
	if err != nil {
		return nil, fmt.Errorf("parsing kubeconfig for cluster %q: %w", name, err)
	}

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return nil, err
	}
	if err := clustersv1alpha1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	if err := providerv1alpha1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	if err := ocmv1alpha1.AddToScheme(scheme); err != nil {
		return nil, err
	}
	if err := apiextensionsv1.AddToScheme(scheme); err != nil {
		return nil, err
	}

	return client.New(restConfig, client.Options{Scheme: scheme})
}

const PlatformClusterSuffix = "-platform"

func PlatformClusterName(environment string) string {
	return environment + PlatformClusterSuffix
}

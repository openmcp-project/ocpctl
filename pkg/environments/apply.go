package environments

import (
	"context"
	"fmt"
	"time"

	"github.com/openmcp-project/ocpctl/pkg/config"
	"github.com/openmcp-project/ocpctl/pkg/logging"
	"github.com/openmcp-project/ocpctl/pkg/providers"
	"github.com/openmcp-project/ocpctl/pkg/resources"
	"github.com/openmcp-project/ocpctl/pkg/resources/platform"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func Apply(ctx context.Context, name string, cfg *config.Environment, cp providers.ClusterProvider) error {
	log := logging.FromContext(ctx)

	log.Infof("Ensuring platform cluster for environment %q", name)
	created, err := cp.EnsurePlatformCluster(name)
	if err != nil {
		return fmt.Errorf("ensuring platform cluster: %w", err)
	}
	if created {
		log.Info("Platform cluster created")
	} else {
		log.Info("Platform cluster already exists")
	}

	if err := applyPlatformResources(ctx, name, cfg, cp); err != nil {
		return err
	}

	log.Infof("Environment %q applied successfully", name)
	return nil
}

func applyPlatformResources(ctx context.Context, environment string, cfg *config.Environment, cp providers.ClusterProvider) error {
	log := logging.FromContext(ctx)

	log.Info("Building platform cluster client")
	c, err := cp.PlatformClusterClient(environment)
	if err != nil {
		return fmt.Errorf("building platform cluster client: %w", err)
	}

	log.Info("Installing OCM CRDs")
	err = platform.InstallOCMCRDs(ctx, c)
	if err != nil {
		return fmt.Errorf("installing OCM CRDs: %w", err)
	}

	log.Info("Building platform resources")
	manager, err := buildPlatformResources(environment, cfg, c)
	if err != nil {
		return err
	}

	log.Info("Applying platform resources")
	for {
		summary, err := manager.Apply(ctx)
		if err != nil {
			return fmt.Errorf("applying resources: %w", err)
		}
		log.Infof("Applied: %d/%d, Ready: %d/%d, Waiting for dependencies: %d", len(summary.Applied), summary.Total(), len(summary.Ready), summary.Total(), len(summary.WaitingForDeps))
		if len(summary.Ready) == summary.Total() {
			return nil
		}
		select {
		case <-ctx.Done():
			readySet := make(map[string]bool, len(summary.Ready))
			for _, r := range summary.Ready {
				readySet[r.String()] = true
			}
			for _, r := range summary.Applied {
				if !readySet[r.String()] {
					log.Infof("Not ready: %s", r)
				}
			}
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

func buildPlatformResources(environment string, cfg *config.Environment, c client.Client) (*resources.Manager, error) {
	clusterProviderImage := ""
	for _, cpSpec := range cfg.Spec.ClusterProviders {
		if cpSpec.Name == "kind" {
			clusterProviderImage = cpSpec.Image
			break
		}
	}
	if clusterProviderImage == "" {
		return nil, fmt.Errorf("no cluster provider for kind configured")
	}
	if cfg.Spec.Namespace == "" {
		return nil, fmt.Errorf("namespace must not be empty")
	}

	nsResource := platform.OperatorNamespace(cfg.Spec.Namespace)
	ns := nsResource.Object.(*corev1.Namespace)
	// Namespaces referenced by the scheduler purposeMappings for cluster placement.
	cpNsResource := platform.OperatorNamespace(platform.ControlPlanesNamespace)
	wlNsResource := platform.OperatorNamespace(platform.WorkloadsNamespace)
	saResource := platform.OperatorServiceAccount(ns)
	sa := saResource.Object.(*corev1.ServiceAccount)
	crbResource := platform.OperatorClusterRoleBinding(sa)
	crb := crbResource.Object.(*rbacv1.ClusterRoleBinding)
	cmResource := platform.OperatorConfigMap(environment, ns)
	cm := cmResource.Object.(*corev1.ConfigMap)
	deploymentResource := platform.OperatorDeployment(cfg.Spec.Operator.Image, environment, ns, sa, crb, cm)
	deployment := deploymentResource.Object.(*appsv1.Deployment)

	platformCluster := &resources.Cluster{Client: c}
	platformCluster.AddResources(
		nsResource,
		cpNsResource,
		wlNsResource,
		saResource,
		crbResource,
		cmResource,
		deploymentResource,
		platform.PlatformCluster(environment, ns, deployment),
		platform.ClusterProvider(clusterProviderImage, deployment),
	)

	fluxResources, err := platform.PlatformFlux(cfg.Spec.Flux)
	if err != nil {
		return nil, fmt.Errorf("generating flux resources: %w", err)
	}
	platformCluster.AddResources(fluxResources...)
	platformCluster.AddResources(platform.BaseComponentObject(cfg.Spec.Namespace))

	for _, sp := range cfg.Spec.ServiceProviders {
		platformCluster.AddResources(platform.ServiceProvider(sp.Name, sp.Image, deployment))
		discoveryResources, err := platform.DiscoveryObjects(sp, cfg.Spec.Namespace)
		if err != nil {
			return nil, fmt.Errorf("building discovery resources for %q: %w", sp.Name, err)
		}
		platformCluster.AddResources(discoveryResources...)
	}
	for _, ps := range cfg.Spec.PlatformServices {
		psResource := platform.PlatformService(ps.Name, ps.Image, deployment)
		platformCluster.AddResources(psResource)
		if ps.Name == "gateway" {
			platformCluster.AddResources(platform.GatewayServiceConfig(ps.Name))
		}
	}

	manager := &resources.Manager{}
	manager.AddClusters(platformCluster)
	return manager, nil
}

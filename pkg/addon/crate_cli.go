/*
Copyright 2026 The KubeVela Authors.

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

package addon

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	common2 "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/defkitcrate"
	crateservice "github.com/oam-dev/kubevela/pkg/crate/service"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// withCrateComponents adds the addon's crate components, reading the hub
// for inline crates' conditions and requirements and the installed addon
// Application for its crate components' names.
func (h *Installer) withCrateComponents(ctx context.Context, app *v1beta1.Application, addon *InstallPackage) (*v1beta1.Application, error) {
	if len(addon.Imports) == 0 && len(addon.InlineCrates) == 0 {
		return app, nil
	}
	installed, err := InstalledCrateComponents(ctx, h.cli, app.Name)
	if err != nil {
		return nil, err
	}
	return AddCrateComponents(ctx, app, addon, h.args, h.hub(ctx), installed, crateservice.ModuleFetcher(crate.NewStore(h.cli), ""), defkitcrate.Local())
}

// AddCrateComponents returns app with the components that install the
// addon's imported and inline crates, kept on the hub and given workflow
// steps as the addon component's render does. hub is read only when an
// inline crate has conditions or requirements. installed maps each crate to
// the name of the component the installed addon Application installs it
// with. modules fetches the modules crate lines name, from the default crate
// registry when a source names none; compile compiles an inline DefKit
// crate's Go lines. An addon with no crates comes back as it went in.
func AddCrateComponents(ctx context.Context, app *v1beta1.Application, addon *InstallPackage, args map[string]interface{}, hub HubReader, installed map[string]string, modules crate.ModuleFetcher, compile crate.DefKitCompiler) (*v1beta1.Application, error) {
	if len(addon.Imports) == 0 && len(addon.InlineCrates) == 0 {
		return app, nil
	}
	resources, err := RenderResources(addon, args)
	if err != nil {
		return nil, fmt.Errorf("render resources for addon %s: %w", addon.Name, err)
	}
	dependsOn := make([]string, 0, len(resources))
	for _, c := range resources {
		dependsOn = append(dependsOn, c.Name)
	}
	imported, err := RenderCrateComponents(addon, app.Spec.Components, dependsOn, app.Spec.Policies, installed)
	if err != nil {
		return nil, fmt.Errorf("render crate components for addon %s: %w", addon.Name, err)
	}
	existing := append([]common2.ApplicationComponent{}, app.Spec.Components...)
	for _, c := range imported {
		existing = append(existing, common2.ApplicationComponent{Name: c.Name})
	}
	inline, err := RenderInlineCrateComponents(addon, existing, dependsOn, "", nil, NewCrateDecider(ctx, "", addon.Plan, hub), installed, NewCrateResolver(ctx, modules, compile))
	if err != nil {
		return nil, fmt.Errorf("render inline crate components for addon %s: %w", addon.Name, err)
	}
	var crateNames []string
	for _, c := range append(imported, inline...) {
		app.Spec.Components = append(app.Spec.Components, c)
		crateNames = append(crateNames, c.Name)
	}

	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(app)
	if err != nil {
		return nil, err
	}
	DropEmptyWorkflow(m)
	if err := PlaceAddedComponents(m, nil, crateNames); err != nil {
		return nil, fmt.Errorf("render addon %s: %w", addon.Name, err)
	}
	placed := &v1beta1.Application{}
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(m, placed); err != nil {
		return nil, err
	}
	return placed, nil
}

// hub is the injected hub reader (tests) or the CLI's.
func (h *Installer) hub(ctx context.Context) HubReader {
	if h.hubReader != nil {
		return h.hubReader
	}
	return h.cliHub(ctx)
}

// cliHub reads the hub the installer works on, from outside vela-core.
func (h *Installer) cliHub(ctx context.Context) HubReader {
	return NewCLIHubReader(ctx, h.cli, h.config)
}

// NewCLIHubReader reads the hub from outside vela-core: the feature gates and
// version vela-core publishes when it starts (the image tag when it
// publishes none), the cluster's version, read only with config, and the
// kinds it serves.
func NewCLIHubReader(ctx context.Context, cli client.Client, config *rest.Config) HubReader {
	return func() (crate.Cluster, crate.Facts, error) {
		var cluster crate.Cluster
		if config != nil {
			c, err := crateservice.ClusterInfo(config)
			if err != nil {
				return crate.Cluster{}, crate.Facts{}, err
			}
			cluster = c
		}
		gates, err := publishedGates(ctx, cli)
		if err != nil {
			return crate.Cluster{}, crate.Facts{}, err
		}
		cluster.VelaVersion = ""
		if gates != nil {
			cluster.VelaVersion = gates.Annotations[features.FeatureGatesVersionAnnotation]
		} else if tag, err := fetchVelaCoreImageTag(ctx, cli); err == nil {
			cluster.VelaVersion = tag
		}
		var published map[string]bool
		if gates != nil {
			published = make(map[string]bool, len(gates.Data))
			for name, state := range gates.Data {
				published[name] = state == "true"
			}
		}
		mapper := cli.RESTMapper()
		if config != nil {
			mapper = crateservice.HubMapper(config)
		}
		return cluster, crate.Facts{
			VelaVersion:       cluster.VelaVersion,
			KubernetesVersion: cluster.KubernetesVersion.GitVersion,
			FeatureGates:      published,
			Gate: func(name string) (bool, bool) {
				on, known := published[name]
				return on, known
			},
			Serves: func(group, kind string) (bool, error) {
				_, err := mapper.RESTMapping(schema.GroupKind{Group: group, Kind: kind})
				if meta.IsNoMatchError(err) {
					return false, nil
				}
				return err == nil, err
			},
		}, nil
	}
}

// publishedGates is the ConfigMap vela-core publishes its feature gates in,
// nil when it publishes none.
func publishedGates(ctx context.Context, cli client.Client) (*corev1.ConfigMap, error) {
	cm := &corev1.ConfigMap{}
	key := types.NamespacedName{Namespace: oam.SystemDefinitionNamespace, Name: features.FeatureGatesConfigMapName}
	if err := cli.Get(ctx, key, cm); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read the feature gates vela-core publishes: %w", err)
	}
	return cm, nil
}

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

package application

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/oam"
)

// releasePendingDefinitions makes available the definitions an addon's
// Application added, once its workflow has succeeded. A ComponentDefinition
// whose workload kind is still not served stays pending, with the reason.
func releasePendingDefinitions(ctx context.Context, cli client.Client, app *v1beta1.Application) error {
	if app.Namespace != oam.SystemDefinitionNamespace {
		return nil
	}
	var defs []client.Object
	opts := []client.ListOption{client.InNamespace(app.Namespace), client.MatchingLabels{oam.LabelAddonPending: app.Name}}
	comps := &v1beta1.ComponentDefinitionList{}
	traits := &v1beta1.TraitDefinitionList{}
	policies := &v1beta1.PolicyDefinitionList{}
	steps := &v1beta1.WorkflowStepDefinitionList{}
	sources := &v1beta1.SourceDefinitionList{}
	for _, list := range []client.ObjectList{comps, traits, policies, steps, sources} {
		if err := cli.List(ctx, list, opts...); err != nil {
			return fmt.Errorf("list pending definitions: %w", err)
		}
	}
	for i := range comps.Items {
		defs = append(defs, &comps.Items[i])
	}
	for i := range traits.Items {
		defs = append(defs, &traits.Items[i])
	}
	for i := range policies.Items {
		defs = append(defs, &policies.Items[i])
	}
	for i := range steps.Items {
		defs = append(defs, &steps.Items[i])
	}
	for i := range sources.Items {
		defs = append(defs, &sources.Items[i])
	}
	if err := noteUnservedWorkloads(ctx, cli, app); err != nil {
		return err
	}
	for _, def := range defs {
		before := def.DeepCopyObject().(client.Object)
		reason := ""
		if cd, ok := def.(*v1beta1.ComponentDefinition); ok {
			reason = unservedWorkload(cli, cd)
		}
		annotations := def.GetAnnotations()
		if reason != "" {
			if annotations == nil {
				annotations = map[string]string{}
			}
			annotations[oam.AnnotationAddonPendingReason] = reason
		} else {
			labels := def.GetLabels()
			delete(labels, oam.LabelAddonPending)
			def.SetLabels(labels)
			delete(annotations, oam.AnnotationAddonPendingReason)
		}
		def.SetAnnotations(annotations)
		if err := cli.Patch(ctx, def, client.MergeFrom(before)); err != nil {
			return fmt.Errorf("release definition %s: %w", def.GetName(), err)
		}
	}
	return nil
}

// noteUnservedWorkloads records, on each ComponentDefinition an addon's
// Application applies itself, whether its workload kind is served yet.
func noteUnservedWorkloads(ctx context.Context, cli client.Client, app *v1beta1.Application) error {
	if !strings.HasPrefix(app.Name, "addon-") {
		return nil
	}
	comps := &v1beta1.ComponentDefinitionList{}
	if err := cli.List(ctx, comps, client.InNamespace(app.Namespace),
		client.MatchingLabels{oam.LabelAppName: app.Name, oam.LabelAppNamespace: app.Namespace}); err != nil {
		return fmt.Errorf("list the addon's definitions: %w", err)
	}
	for i := range comps.Items {
		cd := &comps.Items[i]
		reason := unservedWorkload(cli, cd)
		if reason == cd.Annotations[oam.AnnotationAddonPendingReason] {
			continue
		}
		before := cd.DeepCopy()
		if reason == "" {
			delete(cd.Annotations, oam.AnnotationAddonPendingReason)
		} else {
			if cd.Annotations == nil {
				cd.Annotations = map[string]string{}
			}
			cd.Annotations[oam.AnnotationAddonPendingReason] = reason
		}
		if err := cli.Patch(ctx, cd, client.MergeFrom(before)); err != nil {
			return fmt.Errorf("note definition %s: %w", cd.Name, err)
		}
	}
	return nil
}

// unservedWorkload names a ComponentDefinition's workload kind when the
// cluster does not serve it.
func unservedWorkload(cli client.Client, cd *v1beta1.ComponentDefinition) string {
	w := cd.Spec.Workload.Definition
	if w.Kind == "" {
		return ""
	}
	gv, err := schema.ParseGroupVersion(w.APIVersion)
	if err != nil {
		return fmt.Sprintf("workload apiVersion %q is invalid", w.APIVersion)
	}
	if _, err := cli.RESTMapper().RESTMapping(schema.GroupKind{Group: gv.Group, Kind: w.Kind}, gv.Version); err != nil {
		return fmt.Sprintf("workload kind %s.%s is not served", w.Kind, w.APIVersion)
	}
	return ""
}

// recordInstalledVersion records, on an addon's Application whose workflow
// has succeeded, the version its plan's upgrade rules compared, so the next
// upgrade is checked from what is running rather than what was asked for.
func recordInstalledVersion(ctx context.Context, cli client.Client, app *v1beta1.Application) error {
	if app.Namespace != oam.SystemDefinitionNamespace || !strings.HasPrefix(app.Name, "addon-") {
		return nil
	}
	raw := app.GetAnnotations()[oam.AnnotationAddonPlan]
	if raw == "" {
		return nil
	}
	var plan struct {
		UpgradeVersion string `json:"upgradeVersion"`
	}
	if err := json.Unmarshal([]byte(raw), &plan); err != nil {
		return fmt.Errorf("read annotation %s: %w", oam.AnnotationAddonPlan, err)
	}
	if plan.UpgradeVersion == "" || app.GetAnnotations()[oam.AnnotationAddonInstalledVersion] == plan.UpgradeVersion {
		return nil
	}
	// A copy: the reconcile goes on with the Application it read.
	updated := app.DeepCopy()
	patch := client.MergeFrom(app)
	updated.Annotations[oam.AnnotationAddonInstalledVersion] = plan.UpgradeVersion
	return cli.Patch(ctx, updated, patch)
}

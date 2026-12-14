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

	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubevela/pkg/controller/sharding"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velacache "github.com/oam-dev/kubevela/pkg/cache"
)

// quotaReader returns the reader to count with, and whether it carries the index.
//
// A sharded cache holds only this shard's Applications, and the webhook runs on the
// master, so counting from it would miss most of the namespace.
//
// Unsharded it reads the cache. A live read would narrow the window in which a
// just-admitted Application is not yet visible, but not close it, because the count
// is not transactional either way. It would cost a whole namespace list per
// admission, which no field selector narrows on a CRD.
func (h *ValidatingHandler) quotaReader() (client.Reader, bool) {
	if sharding.EnableSharding && h.APIReader != nil {
		return h.APIReader, false
	}
	return h.Client, velacache.DefinitionUsageIndexed
}

// countUsageWith counts one definition's uses across the namespace, skipping the
// Application named excluding.
//
// Excluding the incoming Application is what lets it be edited at the limit: its
// stored uses would otherwise be counted alongside the ones replacing them. Names
// are unique within a namespace, so a name is enough to find it.
//
// An Application can also use the definition through a Policy object a deploy step loads,
// which neither its spec nor the index shows. throughPolicies says a Policy in the namespace
// sets the definition (setByPolicies): then every Application is listed and those uses are
// added; otherwise the count costs what it did.
//
// The Applications are listed from apps and the Policy and Workflow objects they load are read
// from refs. Under sharding apps is a live reader, while refs can stay the cache: neither kind
// of object is sharded.
func countUsageWith(ctx context.Context, apps, refs client.Reader, indexed, throughPolicies bool, namespace, kind, name, excluding string) (int, error) {
	list := &v1beta1.ApplicationList{}

	// Read-only, so the cache need not deep copy what it returns.
	opts := []client.ListOption{client.InNamespace(namespace), client.UnsafeDisableDeepCopy}
	if indexed && !throughPolicies {
		// Narrows the list to Applications using this definition.
		opts = append(opts, client.MatchingFields{velacache.DefinitionUsageIndex: velacache.UsageKey(kind, name)})
	}
	if err := apps.List(ctx, list, opts...); err != nil {
		return 0, err
	}

	total := 0
	for i := range list.Items {
		app := &list.Items[i]
		if app.Name == excluding {
			continue
		}
		total += usageInApp(app, kind, name)
		if throughPolicies {
			r := indirectReach(ctx, refs, app)
			if len(r.unreadable) > 0 {
				return 0, r.unreadable[0].err
			}
			total += externalUsage(r.external, kind, name)
		}
	}
	return total, nil
}

// setByPolicies lists the namespace's Policy objects and notes, by velacache.UsageKey, each
// definition they set as an override or env-binding component type or trait.
func setByPolicies(ctx context.Context, c client.Reader, namespace string) (map[string]bool, error) {
	policies := &v1alpha1.PolicyList{}
	if err := c.List(ctx, policies, client.InNamespace(namespace), client.UnsafeDisableDeepCopy); err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for i := range policies.Items {
		var r reach
		r.addPolicy(policies.Items[i].Type, policies.Items[i].Properties, field.NewPath("properties"))
		for _, use := range r.uses {
			if use.usage != "" {
				set[velacache.UsageKey(use.usage, velacache.BaseTypeName(use.defType))] = true
			}
		}
	}
	return set, nil
}

// externalUsage counts a definition's occurrences among uses, one per use, as usageInApp
// counts a type an inline override sets.
func externalUsage(uses []indirectUse, kind, name string) int {
	n := 0
	for _, use := range uses {
		if use.usage == kind && velacache.BaseTypeName(use.defType) == name {
			n++
		}
	}
	return n
}

// usageInApp counts a definition's occurrences in one Application, so two
// components of the same type, or one trait on two components, count twice. A type
// an override or env-binding policy sets is one more occurrence: which environments
// it applies to is not known here, so the inline type it may replace still counts too.
func usageInApp(app *v1beta1.Application, kind, name string) int {
	n := 0
	count := func(types ...string) {
		for _, t := range types {
			if velacache.BaseTypeName(t) == name {
				n++
			}
		}
	}
	for _, comp := range app.Spec.Components {
		if kind == velacache.UsageComponent {
			count(comp.Type)
			continue
		}
		for _, tr := range comp.Traits {
			count(tr.Type)
		}
	}
	if kind == velacache.UsageComponent {
		count(velacache.OverrideComponentTypes(app)...)
	} else {
		count(velacache.OverrideTraitTypes(app)...)
	}
	return n
}

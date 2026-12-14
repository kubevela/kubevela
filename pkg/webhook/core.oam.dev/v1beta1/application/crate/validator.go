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

// Package crate holds the admission-time checks for type: crate Application
// components. Everything here is answerable from the Application and the crate
// registry ConfigMap; fetching the crate from its registry belongs to the
// controller.
package crate

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/logging"
	"github.com/oam-dev/kubevela/pkg/registry/component"
)

// ComponentType is the ComponentDefinition name used by the crate-as-component
// feature: an Application component of this type installs a crate.
const ComponentType = "crate"

// registryLister reads every registry name a crate can name: the crate
// registries and the addon registries. A seam for tests; production uses
// listClusterRegistries.
type registryLister func(context.Context, client.Client) ([]string, error)

// listClusterRegistries is the production registryLister. It reads the two
// registry ConfigMaps and no token Secret.
func listClusterRegistries(ctx context.Context, cli client.Client) ([]string, error) {
	return component.ListRegistryNames(ctx, cli, component.CrateRegistries)
}

// Validator validates crate-specific Application components.
//
// It deliberately does not fetch the crate. That is a pull against a host the
// cluster does not control, while the apiserver holds the admission request
// open under admissionWebhookTimeout and failurePolicy: Fail.
type Validator struct {
	// Client reads the registry ConfigMaps. It comes from the manager
	// registering this webhook rather than a process-wide singleton, for the
	// reason spelled out on the addon Validator: the webhook process never
	// initializes that singleton.
	Client client.Client

	listRegistries registryLister
}

// NewValidator creates a Validator reading registry records through cli.
func NewValidator(cli client.Client) *Validator {
	return &Validator{Client: cli}
}

// componentProperties is the subset of a type: crate component's properties
// this validator can check without contacting the registry.
//
// Crate, Registry and Version are decoded only so that a value that is not a
// string fails to decode and is rejected. Their values are read from the exact
// keys (exactString), as the crate definition reads them: encoding/json also
// fills these fields from a key such as "Version", which the definition
// ignores. A crate, when set (even to ""), must be a crate name; when it is
// not set, the crate is the component's name, which must be one instead
// (checkCrateName). Version must be empty, exact or a range.
//
// Namespace is decoded but not otherwise inspected. It stays on the
// struct, rather than being checked only through the raw map below, because
// encoding/json's struct-field matching is case-insensitive ("Namespace",
// "NAMESPACE", ... all bind to it) while a map[string]json.RawMessage key
// lookup is exact-case only. The raw map is still needed alongside it: an
// explicit "namespace": null decodes to the same nil as the key being
// absent, so only the map's own key-presence check catches that case.
type componentProperties struct {
	Crate     string  `json:"crate"`
	Registry  string  `json:"registry"`
	Namespace *string `json:"namespace"`
	Version   string  `json:"version"`
}

// exactString is the value of the exact key, as the crate definition reads it,
// and whether the key is set. Decoding componentProperties already refused a
// value that is not a string.
func exactString(raw map[string]json.RawMessage, key string) (string, bool) {
	value, set := raw[key]
	s := ""
	if set {
		_ = json.Unmarshal(value, &s)
	}
	return s, set
}

// crateNameDetail explains a refused crate name; the name itself is in the field value.
const crateNameDetail = "must be a lowercase DNS label, as a crate's name (the crate field of its _crate.cue) is: "

// checkCrateName refuses the name the component installs: crate when the key is
// set, even to "", and otherwise the component's name, which the crate
// definition defaults it to. The provider leaves this to admission, so it is
// reported once, at the field that sets it.
func checkCrateName(index int, componentName string, raw map[string]json.RawMessage) field.ErrorList {
	path := field.NewPath("spec", "components").Index(index)
	name, at := componentName, path.Child("name")
	if crateName, set := exactString(raw, "crate"); set {
		name, at = crateName, path.Child("properties", "crate")
	}
	if problems := naming.CrateNameProblems(name); problems != "" {
		return field.ErrorList{field.Invalid(at, naming.CapName(name), crateNameDetail+problems)}
	}
	return nil
}

// namespaceRemovedDetail explains why a namespace property is refused.
const namespaceRemovedDetail = "namespace is no longer accepted: a crate's definitions install into the namespace of the Application that installs it"

// ValidateComponents rejects type: crate components that cannot resolve for a
// reason visible locally: properties that do not decode, a namespace property,
// an address in place of a registry name, a version that is neither exact nor
// a range, a crate name that cannot name a crate, or a registry that is not
// configured on this cluster.
//
// A component that names no registry is not checked. Resolving which registry
// an empty name selects is crate.ResolveRegistry's policy, and duplicating that
// policy here is how the two would drift apart.
func (v *Validator) ValidateComponents(ctx context.Context, app *v1beta1.Application) field.ErrorList {
	startTime := time.Now()
	logger := logging.WithContext(ctx).WithStep("validate-crate-components")
	logger.Debug("Crate component validation started")

	crateComponentCount := 0
	var errs field.ErrorList
	var registryNames []string
	// Tracked separately from registryNames: a cluster with no registries
	// configured yields an empty list, which must still reject a named
	// registry, whereas a failed read must not reject anything -- but must not
	// be mistaken for the first case on a later component.
	registriesRead, registriesKnown := false, false

	for i, comp := range app.Spec.Components {
		if comp.Type != ComponentType {
			continue
		}
		crateComponentCount++
		path := field.NewPath("spec", "components").Index(i).Child("properties")

		properties := componentProperties{}
		var rawProperties map[string]json.RawMessage
		if comp.Properties != nil && len(comp.Properties.Raw) > 0 {
			if err := json.Unmarshal(comp.Properties.Raw, &rawProperties); err != nil {
				// Reject rather than skip. The Application itself is malformed,
				// the render will fail later anyway, and admitting it silently
				// is the one outcome that leaves the author with no idea why.
				logger.Error(err, "Rejecting malformed crate component properties", "component", comp.Name)
				errs = append(errs, field.Invalid(path, "<redacted>",
					"cannot be decoded as crate component properties: "+err.Error()))
				continue
			}
			if err := json.Unmarshal(comp.Properties.Raw, &properties); err != nil {
				// Reject rather than skip. The Application itself is malformed,
				// the render will fail later anyway, and admitting it silently
				// is the one outcome that leaves the author with no idea why.
				logger.Error(err, "Rejecting malformed crate component properties", "component", comp.Name)
				errs = append(errs, field.Invalid(path, "<redacted>",
					"cannot be decoded as crate component properties: "+err.Error()))
				continue
			}
		}

		// namespace is no longer a supported property, so reject any explicit key
		// in any case ("Namespace", "NAMESPACE", ...), including "namespace": null.
		if _, hasNamespaceKey := rawProperties["namespace"]; hasNamespaceKey || properties.Namespace != nil {
			errs = append(errs, field.Forbidden(path.Child("namespace"), namespaceRemovedDetail))
		}

		addressed := false
		for _, key := range naming.AddressFields {
			if _, ok := rawProperties[key]; ok {
				errs = append(errs, field.Forbidden(path.Child(key), naming.AddressFieldError(key, "the component").Error()))
				addressed = true
			}
		}
		registry, _ := exactString(rawProperties, "registry")
		version, _ := exactString(rawProperties, "version")
		if err := naming.CheckRegistryRef(registry, "the component"); err != nil {
			errs = append(errs, field.Invalid(path.Child("registry"), registry, err.Error()))
			addressed = true
		}
		if err := naming.CheckVersion(version, "the component"); err != nil {
			errs = append(errs, field.Invalid(path.Child("version"), version, err.Error()))
		}
		errs = append(errs, checkCrateName(i, comp.Name, rawProperties)...)
		if addressed || registry == "" {
			continue
		}
		if !registriesRead {
			names, err := v.readRegistries(ctx)
			if err != nil {
				// Fail open, and stop asking. The registry may well be fine and
				// this webhook runs with failurePolicy: Fail, so a ConfigMap
				// read that failed for its own reasons must not block the apply.
				// ResolveRegistry reports an unknown registry at reconcile time.
				logger.Info("Skipping crate registry checks", "reason", "registry-list-failed", "error", err)
			} else {
				registryNames, registriesKnown = names, true
			}
			registriesRead = true
		}
		if !registriesKnown {
			continue
		}
		if !slices.Contains(registryNames, registry) {
			// field.NotFound would render as `Not found: "typo"`, which leaves
			// the author guessing what the right value was. Registry names are
			// not sensitive, and the list is exactly what they need to see.
			errs = append(errs, field.Invalid(path.Child("registry"), registry,
				fmt.Sprintf("is not a configured crate or addon registry; configured: %v", registryNames)))
		}
	}

	logger.WithSuccess(len(errs) == 0, startTime).Debug(
		"Crate component validation completed",
		"crateComponentCount", crateComponentCount,
		"errorCount", len(errs),
	)
	return errs
}

func (v *Validator) readRegistries(ctx context.Context) ([]string, error) {
	list := v.listRegistries
	if list == nil {
		list = listClusterRegistries
	}
	return list(ctx, v.Client)
}

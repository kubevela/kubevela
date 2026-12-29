/*
Copyright 2021 The KubeVela Authors.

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

package envbinding

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/imdario/mergo"
	"github.com/pkg/errors"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/policy/utils"
	errors2 "github.com/oam-dev/kubevela/pkg/utils/errors"
)

// MergeRawExtension merge two raw extension
func MergeRawExtension(base *runtime.RawExtension, patch *runtime.RawExtension) (*runtime.RawExtension, error) {
	patchParameter, err := util.RawExtension2Map(patch)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to convert patch parameters to map")
	}
	baseParameter, err := util.RawExtension2Map(base)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to convert base parameters to map")
	}
	if baseParameter == nil {
		baseParameter = make(map[string]interface{})
	}
	err = mergo.Merge(&baseParameter, patchParameter, mergo.WithOverride)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to do merge with override")
	}
	bs, err := json.Marshal(baseParameter)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to marshal merged properties")
	}
	return &runtime.RawExtension{Raw: bs}, nil
}

// MergeComponent merge two component, it will first merge their properties and then merge their traits
func MergeComponent(base *common.ApplicationComponent, patch *v1alpha1.EnvComponentPatch) (*common.ApplicationComponent, error) {
	newComponent := base.DeepCopy()
	var err error

	// merge component properties
	newComponent.Properties, err = MergeRawExtension(base.Properties, patch.Properties)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to merge component properties")
	}

	// merge component external revision
	if patch.ExternalRevision != "" {
		newComponent.ExternalRevision = patch.ExternalRevision
	}

	// prepare traits, keyed by the definition each type names
	traitMaps := map[string]*common.ApplicationTrait{}
	var traitOrders []string
	for _, trait := range base.Traits {
		key := naming.DefinitionNameOf(trait.Type)
		traitMaps[key] = trait.DeepCopy()
		traitOrders = append(traitOrders, key)
	}

	// patch traits
	var errs errors2.ErrorList
	for _, trait := range patch.Traits {
		key := naming.DefinitionNameOf(trait.Type)
		if baseTrait, exists := traitMaps[key]; exists {
			if trait.Disable {
				delete(traitMaps, key)
				continue
			}
			baseTrait.Properties, err = MergeRawExtension(baseTrait.Properties, trait.Properties)
			if err != nil {
				errs = append(errs, errors.Wrapf(err, "failed to merge trait %s", trait.Type))
			}
		} else {
			if trait.Disable {
				continue
			}
			traitMaps[key] = trait.ToApplicationTrait()
			traitOrders = append(traitOrders, key)
		}
	}
	if errs.HasError() {
		return nil, errors.Wrapf(err, "failed to merge component traits")
	}

	// fill in traits
	newComponent.Traits = []common.ApplicationTrait{}
	for _, traitType := range traitOrders {
		if _, exists := traitMaps[traitType]; exists {
			newComponent.Traits = append(newComponent.Traits, *traitMaps[traitType])
		}
	}
	return newComponent, nil
}

// sameType reports whether two type references name the same definition: a
// crate reference and the stored name of its definition do.
func sameType(a, b string) bool {
	return naming.DefinitionNameOf(a) == naming.DefinitionNameOf(b)
}

// PatchApplication patch base application with patch and selector
func PatchApplication(base *v1beta1.Application, patch *v1alpha1.EnvPatch, selector *v1alpha1.EnvSelector) (*v1beta1.Application, error) {
	newApp := base.DeepCopy()
	var err error
	var compSelector []string
	if selector != nil {
		compSelector = selector.Components
	}
	var compPatch []v1alpha1.EnvComponentPatch
	if patch != nil {
		compPatch = patch.Components
	}
	newApp.Spec.Components, err = PatchComponents(base.Spec.Components, compPatch, compSelector)
	return newApp, err
}

// MaxTraitsPerComponent bounds the traits of one component, as admission's cap on the traits
// written on a component (pkg/webhook/core.oam.dev/v1beta1/application) does: the render does
// work per trait, and quadratically in their count. PatchComponents applies it to the traits an
// override or env-binding policy patch adds, which that cap does not see.
const MaxTraitsPerComponent = 1000

// TraitCountError is PatchComponents' refusal of a patch that carries more than
// MaxTraitsPerComponent traits, or that takes a component past it.
type TraitCountError struct {
	// Component is the name of the component patched, or of the patch.
	Component string
	// Count is the patch's traits (InPatch), or the patched component's.
	Count int
	// InPatch is set when the patch itself carries too many.
	InPatch bool
}

func (e *TraitCountError) Error() string {
	if e.InPatch {
		return fmt.Sprintf("the patch of component %q carries %d traits, more than the %d a component may have", e.Component, e.Count, MaxTraitsPerComponent)
	}
	return fmt.Sprintf("component %q would have %d traits once patched, more than the %d a component may have", e.Component, e.Count, MaxTraitsPerComponent)
}

// checkPatchedTraits refuses comp, patched, when it has more than MaxTraitsPerComponent traits and
// more than its unpatched component had (stored has its count): a component stored over the cap,
// before admission capped it, may still be patched as long as the patch adds no trait.
func checkPatchedTraits(comp *common.ApplicationComponent, stored map[string]int) error {
	if comp == nil {
		return nil
	}
	if n := len(comp.Traits); n > MaxTraitsPerComponent && n > stored[comp.Name] {
		return &TraitCountError{Component: comp.Name, Count: n}
	}
	return nil
}

// Keep the existing unanchored check for adding an unmatched component.
var fallbackComponentName = regexp.MustCompile("[a-z]([a-z-]{0,61}[a-z])?")

// PatchComponents patch base components with patch and selector. A patch carrying more than
// MaxTraitsPerComponent traits, or one that takes a component past it, is refused with a
// *TraitCountError before the component is rendered (see checkPatchedTraits for the allowance a
// stored component has).
func PatchComponents(baseComponents []common.ApplicationComponent, patchComponents []v1alpha1.EnvComponentPatch, selector []string) ([]common.ApplicationComponent, error) {
	// A patch over the cap is refused before anything is merged, so the patched set it would make
	// is never built.
	for i := range patchComponents {
		if n := len(patchComponents[i].Traits); n > MaxTraitsPerComponent {
			return nil, &TraitCountError{Component: patchComponents[i].Name, Count: n, InPatch: true}
		}
	}
	// init components
	compMaps := map[string]*common.ApplicationComponent{}
	stored := map[string]int{}
	var compOrders []string
	for _, comp := range baseComponents {
		compMaps[comp.Name] = comp.DeepCopy()
		compOrders = append(compOrders, comp.Name)
		stored[comp.Name] = max(stored[comp.Name], len(comp.Traits))
	}

	// patch components
	var errs errors2.ErrorList
	var err error
	for _, comp := range patchComponents {
		if comp.Name == "" {
			// when no component name specified in the patch
			// 1. if no type name specified in the patch, it will merge all components
			// 2. if type name specified, it will merge components with the specified type
			for compName, baseComp := range compMaps {
				if comp.Type == "" || sameType(comp.Type, baseComp.Type) {
					compMaps[compName], err = MergeComponent(baseComp, comp.DeepCopy())
					if err != nil {
						errs = append(errs, errors.Wrapf(err, "failed to merge component %s", compName))
					}
					if err := checkPatchedTraits(compMaps[compName], stored); err != nil {
						return nil, err
					}
				}
			}
		} else {
			// when component name (pattern) specified in the patch, it will find the component with the matched name
			// 1. if the component type is not specified in the patch, the matched component will be merged with the patch
			// 2. if the matched component uses the same type, the matched component will be merged with the patch
			// 3. if the matched component uses a different type, the matched component will be overridden by the patch
			// 4. if no component matches, apply the fallback name check before adding it
			matched := false
			if re, err := regexp.Compile(strings.ReplaceAll(comp.Name, "*", ".*")); err == nil {
				for compName, baseComp := range compMaps {
					if re.MatchString(compName) {
						matched = true
						if comp.Type != "" && !sameType(baseComp.Type, comp.Type) {
							compMaps[compName] = comp.ToApplicationComponent()
						} else {
							compMaps[compName], err = MergeComponent(baseComp, comp.DeepCopy())
							if err != nil {
								errs = append(errs, errors.Wrapf(err, "failed to merge component %s", comp.Name))
							}
						}
						if err := checkPatchedTraits(compMaps[compName], stored); err != nil {
							return nil, err
						}
					}
				}
			}
			if !matched && fallbackComponentName.MatchString(comp.Name) {
				compMaps[comp.Name] = comp.ToApplicationComponent()
				compOrders = append(compOrders, comp.Name)
			}
		}
	}
	if errs.HasError() {
		return nil, errors.Wrapf(err, "failed to merge application components")
	}

	// if selector is enabled, filter
	compOrders = utils.FilterComponents(compOrders, selector)

	// fill in new application
	newComponents := []common.ApplicationComponent{}
	for _, compName := range compOrders {
		newComponents = append(newComponents, *compMaps[compName])
	}
	return newComponents, nil
}

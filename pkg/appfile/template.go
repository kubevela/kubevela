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

package appfile

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kubevela/pkg/multicluster"
	"github.com/pkg/errors"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/lru"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/pkg/cue/definition/health"
	"github.com/oam-dev/kubevela/pkg/cue/upgrade"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/cue/nesting"
	"github.com/oam-dev/kubevela/pkg/definition/inherit"
	oamutil "github.com/oam-dev/kubevela/pkg/oam/util"
)

const (
	// UsageTag is usage comment annotation
	UsageTag = "+usage="
	// ShortTag is the short alias annotation
	ShortTag = "+short"
	// ImmutableTag marks a parameter field as immutable
	ImmutableTag = "+immutable"
)

// Template is a helper struct for processing capability including
// ComponentDefinition, TraitDefinition.
// It mainly collects schematic and status data of a capability definition.
type Template struct {
	TemplateStr        string
	Health             string
	CustomStatus       string
	Details            string
	CapabilityCategory types.CapabilityCategory
	Reference          common.WorkloadTypeDescriptor
	Terraform          *common.Terraform

	ComponentDefinition *v1beta1.ComponentDefinition
	WorkloadDefinition  *v1beta1.WorkloadDefinition
	TraitDefinition     *v1beta1.TraitDefinition

	PolicyDefinition       *v1beta1.PolicyDefinition
	WorkflowStepDefinition *v1beta1.WorkflowStepDefinition
	SourceDefinition       *v1beta1.SourceDefinition

	// ReplacedBy is set when the type named no definition and resolved to
	// the one declaring it replaces the type: that definition as
	// Applications name it.
	ReplacedBy string

	// Ancestors are the definitions this one extends, nearest parent first, in
	// the form the render engine wants them.
	Ancestors []inherit.Level
	// AncestorComponentDefinitions and AncestorTraitDefinitions are those same
	// ancestors as objects, keyed by the name the extending definition wrote.
	//
	// They are carried so the ApplicationRevision can record them: a render that
	// went through a chain is only reproducible if every level it went through is
	// written down beside it. Keying by the written name keeps
	// `extends: webservice@v3` and a sibling component on plain `webservice` from
	// fighting over one entry.
	AncestorComponentDefinitions map[string]*v1beta1.ComponentDefinition
	AncestorTraitDefinitions     map[string]*v1beta1.TraitDefinition
	// AncestorStatus is each ancestor's status CUE, nearest parent first, so a
	// health policy composes with the one it extends.
	AncestorStatus []health.Snippets
}

// LoadTemplate gets the capability definition from cluster and resolve it.
// It returns a helper struct, Template, which will be used for further
// processing.
func LoadTemplate(ctx context.Context, cli client.Client, capName string, capType types.CapType, annotations map[string]string) (*Template, error) {
	ctx = multicluster.WithCluster(ctx, multicluster.Local)
	resolved, err := ResolveType(ctx, cli, capName, capType)
	if err != nil {
		return nil, err
	}
	tmpl, err := loadTemplate(ctx, cli, resolved.Name, capType, annotations)
	if err != nil && kerrors.IsNotFound(err) {
		if missing := missingCrateDefinition(ctx, cli, capName, capType); missing != nil {
			return nil, missing
		}
	}
	if err != nil {
		return nil, err
	}
	tmpl.ReplacedBy = resolved.ReplacedBy
	return tmpl, nil
}

// loadTemplate loads the template of the definition installed as capName.
func loadTemplate(ctx context.Context, cli client.Client, capName string, capType types.CapType, annotations map[string]string) (*Template, error) {

	// Application Controller only loads template from ComponentDefinition and TraitDefinition
	switch capType {
	case types.TypeComponentDefinition, types.TypeWorkload:
		cd := new(v1beta1.ComponentDefinition)
		err := oamutil.GetCapabilityDefinition(ctx, cli, cd, capName, annotations)
		if err != nil {
			if kerrors.IsNotFound(err) {
				wd := new(v1beta1.WorkloadDefinition)
				if err := oamutil.GetDefinition(ctx, cli, wd, capName); err != nil {
					return nil, errors.WithMessagef(err, "load template from component definition [%s] ", capName)
				}
				tmpl, err := newTemplateOfWorkloadDefinition(wd)
				if err != nil {
					return nil, err
				}
				gvk, err := oamutil.GetGVKFromDefinition(cli.RESTMapper(), wd.Spec.Reference)
				if err != nil {
					return nil, errors.WithMessagef(err, "get group version kind from component definition [%s]", capName)
				}
				tmpl.Reference = common.WorkloadTypeDescriptor{
					Definition: common.WorkloadGVK{
						APIVersion: metav1.GroupVersion{
							Group:   gvk.Group,
							Version: gvk.Version,
						}.String(),
						Kind: gvk.Kind,
					},
				}
				return tmpl, nil
			}
			return nil, errors.WithMessagef(err, "load template from component definition [%s] ", capName)
		}
		tmpl, err := newTemplateOfCompDefinition(ctx, cd, clusterComponentFetcher(cli, cd.Namespace, annotations))
		if err != nil {
			return nil, err
		}
		return tmpl, nil

	case types.TypeTrait:
		td := new(v1beta1.TraitDefinition)
		err := oamutil.GetCapabilityDefinition(ctx, cli, td, capName, annotations)
		if err != nil {
			return nil, errors.WithMessagef(err, "load template from trait definition [%s] ", capName)
		}
		tmpl, err := newTemplateOfTraitDefinition(ctx, td, clusterTraitFetcher(cli, td.Namespace, annotations))
		if err != nil {
			return nil, err
		}
		return tmpl, nil
	case types.TypePolicy:
		d := new(v1beta1.PolicyDefinition)
		err := oamutil.GetCapabilityDefinition(ctx, cli, d, capName, annotations)
		if err != nil {
			return nil, errors.WithMessagef(err, "load template from policy definition [%s] ", capName)
		}
		tmpl, err := newTemplateOfPolicyDefinition(d)
		if err != nil {
			return nil, err
		}
		return tmpl, nil
	case types.TypeWorkflowStep:
		d := new(v1beta1.WorkflowStepDefinition)
		err := oamutil.GetCapabilityDefinition(ctx, cli, d, capName, annotations)
		if err != nil {
			return nil, errors.WithMessagef(err, "load template from workflow step definition  [%s] ", capName)
		}
		tmpl, err := newTemplateOfWorkflowStepDefinition(d)
		if err != nil {
			return nil, err
		}
		return tmpl, nil
	case types.TypeSource:
		d := new(v1beta1.SourceDefinition)
		err := oamutil.GetCapabilityDefinition(ctx, cli, d, capName, annotations)
		if err != nil {
			return nil, errors.WithMessagef(err, "load template from source definition [%s] ", capName)
		}
		tmpl, err := newTemplateOfSourceDefinition(d)
		if err != nil {
			return nil, err
		}
		return tmpl, nil
	}
	return nil, fmt.Errorf("kind(%s) of %s not supported", capType, capName)
}

// LoadTemplateFromRevision will load Definition template from app revision
func LoadTemplateFromRevision(capName string, capType types.CapType, apprev *v1beta1.ApplicationRevision, mapper meta.RESTMapper) (*Template, error) {
	if apprev == nil {
		return nil, errors.Errorf("fail to find template for %s as app revision is empty", capName)
	}
	written := capName
	capName, err := resolveRevisionCapabilityName(capName, capType, apprev)
	if err != nil {
		return nil, err
	}
	if err := checkPinnedRevisionCopy(written, capName, capType, apprev); err != nil {
		return nil, err
	}
	tmpl, err := loadTemplateFromRevision(capName, capType, apprev, mapper)
	if err != nil {
		return nil, err
	}
	if capName != written {
		if def := revisionDefinitions(capType, apprev)[capName]; def != nil && ReplacesType(def, written) {
			tmpl.ReplacedBy = DefinitionReference(def)
		}
	}
	return tmpl, nil
}

// checkPinnedRevisionCopy refuses to render a pinned type "<name>@v<version>" from a copy of
// another definition. The live lookup loads only a revision of <name>; an ApplicationRevision
// recorded before it checked that may hold another definition's revision under the pin, such as
// "foo-vault" under "foo@vault-v1". A crate type "<crate>/<line>/<name>@v<version>" names the
// definition "<crate>-<line>-<name>". A recorded definition may replace the type written; that
// is kept.
func checkPinnedRevisionCopy(written, capName string, capType types.CapType, apprev *v1beta1.ApplicationRevision) error {
	base, _, pinned := strings.Cut(written, "@")
	if !pinned {
		return nil
	}
	if form, crateName, apiVersion, shortName, err := parseTypeRef(base); err == nil && form == 3 {
		base = naming.DefinitionName(crateName, apiVersion, shortName)
	}
	def := revisionDefinitions(capType, apprev)[capName]
	if def == nil || def.GetName() == "" || def.GetName() == base || ReplacesType(def, written) {
		return nil
	}
	return errors.Errorf("%s recorded in app revision %s is definition %q, not %q: a pinned type renders only a revision of the definition it names",
		written, apprev.Name, def.GetName(), base)
}

// definitionsWithinDepthSize is how many definitions are remembered as within the
// CUE nesting limit, at some 200 bytes each. Every Application using the same
// version of a definition shares its entry.
const definitionsWithinDepthSize = 4096

var definitionsWithinDepth = newDepthChecked(definitionsWithinDepthSize, func(raw []byte) error {
	return nesting.CheckJSONStrings(raw, nesting.MaxDepth)
})

// depthChecked runs a check once for each content that passes it. It goes by a
// hash of the content alone: the name, UID or resourceVersion of what holds the
// content do not say that it was checked. A refusal is not remembered.
type depthChecked struct {
	passed *lru.Cache
	run    func(raw []byte) error
}

func newDepthChecked(size int, run func(raw []byte) error) *depthChecked {
	return &depthChecked{passed: lru.New(size), run: run}
}

func (c *depthChecked) check(raw []byte) error {
	key := sha256.Sum256(raw)
	if _, ok := c.passed.Get(key); ok {
		return nil
	}
	if err := c.run(raw); err != nil {
		return err
	}
	c.passed.Add(key, struct{}{})
	return nil
}

// revisionDefinitionDepth applies the CUE nesting limit to every string of the definition apprev
// holds under capName (template, status, health and the rest), as admission does for
// definitions in the cluster. A revision's definitions are compiled from the revision, which
// its namespace's users can edit, so an over-deep one is refused here instead of overflowing
// the controller's stack.
func revisionDefinitionDepth(capName string, capType types.CapType, apprev *v1beta1.ApplicationRevision) error {
	var def interface{}
	switch capType {
	case types.TypeComponentDefinition, types.TypeWorkload:
		if cd, ok := apprev.Spec.ComponentDefinitions[capName]; ok {
			def = cd
		} else if wd, ok := apprev.Spec.WorkloadDefinitions[capName]; ok {
			def = wd
		}
	case types.TypeTrait:
		if td, ok := apprev.Spec.TraitDefinitions[capName]; ok {
			def = td
		}
	case types.TypePolicy:
		if pd, ok := apprev.Spec.PolicyDefinitions[capName]; ok {
			def = pd
		}
	case types.TypeWorkflowStep:
		if wd, ok := apprev.Spec.WorkflowStepDefinitions[capName]; ok && wd != nil {
			def = wd
		}
	case types.TypeSource:
		if sd, ok := apprev.Spec.SourceDefinitions[capName]; ok && sd != nil {
			def = sd
		}
	default:
		return nil
	}
	if def == nil {
		return nil
	}
	raw, err := json.Marshal(def)
	if err != nil {
		return errors.Wrapf(err, "encode definition [%s] of app revision %s", capName, apprev.Name)
	}
	if err := definitionsWithinDepth.check(raw); err != nil {
		return errors.Wrapf(err, "definition [%s] in app revision %s", capName, apprev.Name)
	}
	return nil
}

// loadTemplateFromRevision loads the template of the definition apprev holds
// under capName.
func loadTemplateFromRevision(capName string, capType types.CapType, apprev *v1beta1.ApplicationRevision, mapper meta.RESTMapper) (*Template, error) {
	if err := revisionDefinitionDepth(capName, capType, apprev); err != nil {
		return nil, err
	}
	switch capType {
	case types.TypeComponentDefinition, types.TypeWorkload:
		cd, ok := apprev.Spec.ComponentDefinitions[capName]
		if !ok {
			wd, ok := apprev.Spec.WorkloadDefinitions[capName]
			if !ok {
				return nil, errors.Errorf("component definition [%s] not found in app revision %s", capName, apprev.Name)
			}
			tmpl, err := newTemplateOfWorkloadDefinition(&wd)
			if err != nil {
				return nil, err
			}
			gvk, err := oamutil.GetGVKFromDefinition(mapper, wd.Spec.Reference)
			if err != nil {
				return nil, errors.WithMessagef(err, "Get group version kind from component definition [%s]", capName)
			}
			tmpl.Reference = common.WorkloadTypeDescriptor{
				Definition: common.WorkloadGVK{
					APIVersion: metav1.GroupVersion{
						Group:   gvk.Group,
						Version: gvk.Version,
					}.String(),
					Kind: gvk.Kind,
				},
			}
			return tmpl, nil
		}
		tmpl, err := newTemplateOfCompDefinition(context.Background(), cd.DeepCopy(), revisionComponentFetcher(apprev))
		if err != nil {
			return nil, err
		}
		return tmpl, nil

	case types.TypeTrait:
		td, ok := apprev.Spec.TraitDefinitions[capName]
		if !ok {
			return nil, errors.Errorf("TraitDefinition [%s] not found in app revision %s", capName, apprev.Name)
		}
		tmpl, err := newTemplateOfTraitDefinition(context.Background(), td.DeepCopy(), revisionTraitFetcher(apprev))
		if err != nil {
			return nil, err
		}
		return tmpl, nil
	case types.TypePolicy:
		d, ok := apprev.Spec.PolicyDefinitions[capName]
		if !ok {
			return nil, errors.Errorf("PolicyDefinition [%s] not found in app revision %s", capName, apprev.Name)
		}
		tmpl, err := newTemplateOfPolicyDefinition(d.DeepCopy())
		if err != nil {
			return nil, err
		}
		return tmpl, nil
	case types.TypeWorkflowStep:
		w, ok := apprev.Spec.WorkflowStepDefinitions[capName]
		if !ok {
			return nil, errors.Errorf("WorkflowStepDefinition [%s] not found in app revision %s", capName, apprev.Name)
		}
		tmpl, err := newTemplateOfWorkflowStepDefinition(w.DeepCopy())
		if err != nil {
			return nil, err
		}
		return tmpl, nil
	case types.TypeSource:
		s, ok := apprev.Spec.SourceDefinitions[capName]
		if !ok {
			return nil, errors.Errorf("SourceDefinition [%s] not found in app revision %s", capName, apprev.Name)
		}
		tmpl, err := newTemplateOfSourceDefinition(s.DeepCopy())
		if err != nil {
			return nil, err
		}
		return tmpl, nil
	default:
		return nil, fmt.Errorf("kind(%s) of %s not supported", capType, capName)
	}
}

func resolveRevisionCapabilityName(capName string, capType types.CapType, apprev *v1beta1.ApplicationRevision) (string, error) {
	capName = verifyRevisionName(capName, capType, apprev)
	// The revision records what rendered: an unpinned type that a recorded
	// definition replaces rendered that one, as it resolves on the cluster.
	if key, ok, err := revisionReplacing(capName, capType, apprev); err != nil || ok {
		return key, err
	}
	if revisionCapabilityExists(capName, capType, apprev) {
		return capName, nil
	}
	form, crateName, apiVersion, shortName, err := parseTypeRef(capName)
	if err != nil {
		return "", err
	}
	if form == 3 {
		resolved := naming.DefinitionName(crateName, apiVersion, shortName)
		if revisionCapabilityExists(resolved, capType, apprev) {
			return resolved, nil
		}
	}
	return capName, nil
}

// revisionPolicyDefinition returns the policy definition an application
// revision snapshotted for policyType, by its name or its crate reference.
func revisionPolicyDefinition(apprev *v1beta1.ApplicationRevision, policyType string) (v1beta1.PolicyDefinition, bool) {
	name, err := resolveRevisionCapabilityName(policyType, types.TypePolicy, apprev)
	if err != nil {
		return v1beta1.PolicyDefinition{}, false
	}
	def, ok := apprev.Spec.PolicyDefinitions[name]
	return def, ok
}

func revisionCapabilityExists(capName string, capType types.CapType, apprev *v1beta1.ApplicationRevision) bool {
	switch capType {
	case types.TypeComponentDefinition, types.TypeWorkload:
		if _, ok := apprev.Spec.ComponentDefinitions[capName]; ok {
			return true
		}
		if _, ok := apprev.Spec.WorkloadDefinitions[capName]; ok {
			return true
		}
	case types.TypeTrait:
		_, ok := apprev.Spec.TraitDefinitions[capName]
		return ok
	case types.TypePolicy:
		_, ok := apprev.Spec.PolicyDefinitions[capName]
		return ok
	case types.TypeWorkflowStep:
		_, ok := apprev.Spec.WorkflowStepDefinitions[capName]
		return ok
	case types.TypeSource:
		_, ok := apprev.Spec.SourceDefinitions[capName]
		return ok
	}
	return false
}

// IsNotFoundInAppRevision check if the error is `not found in app revision`
func IsNotFoundInAppRevision(err error) bool {
	return err != nil && strings.Contains(err.Error(), "not found in app revision")
}

// verifyRevisionName returns the key a revision holds capName's definition
// under: the reference itself when the revision recorded it, or the bare
// definition name for a revision written before references were recorded.
func verifyRevisionName(capName string, capType types.CapType, apprev *v1beta1.ApplicationRevision) string {
	if revisionCapabilityExists(capName, capType, apprev) {
		return capName
	}
	if strings.Contains(capName, "@") {
		splitName := capName[0:strings.LastIndex(capName, "@")]
		ok := false

		switch capType {
		case types.TypeComponentDefinition:
			_, ok = apprev.Spec.ComponentDefinitions[splitName]
			if !ok {
				_, ok = apprev.Spec.WorkloadDefinitions[splitName]
			}
		case types.TypeWorkload:
			_, ok = apprev.Spec.WorkloadDefinitions[splitName]
		case types.TypeTrait:
			_, ok = apprev.Spec.TraitDefinitions[splitName]
		case types.TypePolicy:
			_, ok = apprev.Spec.PolicyDefinitions[splitName]
		case types.TypeWorkflowStep:
			_, ok = apprev.Spec.WorkflowStepDefinitions[splitName]
		case types.TypeSource:
			_, ok = apprev.Spec.SourceDefinitions[splitName]
		default:
			return capName
		}

		if ok {
			return splitName
		}
	}

	return capName
}

// DryRunTemplateLoader return a function that do the same work as
// LoadTemplate, but load template from provided ones before loading from
// cluster through LoadTemplate
func DryRunTemplateLoader(defs []*unstructured.Unstructured) TemplateLoaderFn {
	return func(ctx context.Context, r client.Client, capName string, capType types.CapType, annotations map[string]string) (*Template, error) {
		// retrieve provided cap definitions
		for _, def := range defs {
			if def.GetKind() == v1beta1.ComponentDefinitionKind &&
				capType == types.TypeComponentDefinition && def.GetName() == capName {
				compDef := &v1beta1.ComponentDefinition{}
				if err := runtime.DefaultUnstructuredConverter.FromUnstructured(def.Object, compDef); err != nil {
					return nil, errors.Wrap(err, "invalid component definition")
				}
				tmpl, err := newTemplateOfCompDefinition(ctx, compDef, localComponentFetcher(defs, r, compDef.Namespace, annotations))
				if err != nil {
					return nil, errors.WithMessagef(err, "cannot load template of component definition %q", capName)
				}
				return tmpl, nil
			}
			if def.GetKind() == v1beta1.TraitDefinitionKind &&
				capType == types.TypeTrait && def.GetName() == capName {
				traitDef := &v1beta1.TraitDefinition{}
				if err := runtime.DefaultUnstructuredConverter.FromUnstructured(def.Object, traitDef); err != nil {
					return nil, errors.Wrap(err, "invalid trait definition")
				}
				tmpl, err := newTemplateOfTraitDefinition(ctx, traitDef, localTraitFetcher(defs, r, traitDef.Namespace, annotations))
				if err != nil {
					return nil, errors.WithMessagef(err, "cannot load template of trait definition %q", capName)
				}
				return tmpl, nil
			}
			if def.GetKind() == v1beta1.PolicyDefinitionKind &&
				capType == types.TypePolicy && def.GetName() == capName {
				policyDef := &v1beta1.PolicyDefinition{}
				if err := runtime.DefaultUnstructuredConverter.FromUnstructured(def.Object, policyDef); err != nil {
					return nil, errors.Wrap(err, "invalid policy definition")
				}
				tmpl, err := newTemplateOfPolicyDefinition(policyDef)
				if err != nil {
					return nil, errors.WithMessagef(err, "cannot load template of policy definition %q", capName)
				}
				return tmpl, nil
			}
		}
		// not found in provided cap definitions
		// then try to retrieve from cluster
		tmpl, err := LoadTemplate(ctx, r, capName, capType, annotations)
		if err != nil {
			return nil, errors.WithMessagef(err, "cannot load template %q from cluster and provided ones", capName)
		}
		return tmpl, nil
	}
}

func newTemplateOfCompDefinition(ctx context.Context, compDef *v1beta1.ComponentDefinition, fetch componentFetcher) (*Template, error) {
	tmpl := &Template{
		Reference:           compDef.Spec.Workload,
		ComponentDefinition: compDef,
	}
	if err := loadSchematicToTemplate(tmpl, compDef.Spec.Status, compDef.Spec.Schematic, compDef.Spec.Extension); err != nil {
		return nil, errors.WithMessage(err, "cannot load template")
	}
	if err := resolveComponentChain(ctx, tmpl, compDef, fetch); err != nil {
		return nil, err
	}
	if compDef.Annotations["type"] == string(types.TerraformCategory) {
		tmpl.CapabilityCategory = types.TerraformCategory
	}
	return tmpl, nil
}

func newTemplateOfTraitDefinition(ctx context.Context, traitDef *v1beta1.TraitDefinition, fetch traitFetcher) (*Template, error) {
	tmpl := &Template{
		TraitDefinition: traitDef,
	}
	if err := loadSchematicToTemplate(tmpl, traitDef.Spec.Status, traitDef.Spec.Schematic, traitDef.Spec.Extension); err != nil {
		return nil, errors.WithMessage(err, "cannot load template")
	}
	if err := resolveTraitChain(ctx, tmpl, traitDef, fetch); err != nil {
		return nil, err
	}
	return tmpl, nil
}

func newTemplateOfWorkloadDefinition(wlDef *v1beta1.WorkloadDefinition) (*Template, error) {
	tmpl := &Template{
		Reference:          common.WorkloadTypeDescriptor{Type: wlDef.Spec.Reference.Name},
		WorkloadDefinition: wlDef,
	}
	if err := loadSchematicToTemplate(tmpl, wlDef.Spec.Status, wlDef.Spec.Schematic, wlDef.Spec.Extension); err != nil {
		return nil, errors.WithMessage(err, "cannot load template")
	}
	return tmpl, nil
}

func newTemplateOfPolicyDefinition(def *v1beta1.PolicyDefinition) (*Template, error) {
	tmpl := &Template{
		PolicyDefinition: def,
	}
	if err := loadSchematicToTemplate(tmpl, nil, def.Spec.Schematic, nil); err != nil {
		return nil, errors.WithMessage(err, "cannot load template")
	}
	return tmpl, nil
}

func newTemplateOfWorkflowStepDefinition(def *v1beta1.WorkflowStepDefinition) (*Template, error) {
	tmpl := &Template{
		WorkflowStepDefinition: def,
	}
	if err := loadSchematicToTemplate(tmpl, nil, def.Spec.Schematic, nil); err != nil {
		return nil, errors.WithMessage(err, "cannot load template")
	}
	return tmpl, nil
}

func newTemplateOfSourceDefinition(def *v1beta1.SourceDefinition) (*Template, error) {
	tmpl := &Template{
		SourceDefinition: def,
	}
	if err := loadSchematicToTemplate(tmpl, nil, def.Spec.Schematic, nil); err != nil {
		return nil, errors.WithMessage(err, "cannot load template")
	}
	return tmpl, nil
}

// loadSchematicToTemplate loads common data that all kind definitions have.
func loadSchematicToTemplate(tmpl *Template, status *common.Status, schematic *common.Schematic, ext *runtime.RawExtension) error {
	if status != nil {
		tmpl.CustomStatus = status.CustomStatus
		tmpl.Health = status.HealthPolicy
		tmpl.Details = status.Details
	}

	if schematic != nil {
		if schematic.CUE != nil {
			tmpl.CapabilityCategory = types.CUECategory
			tmpl.TemplateStr = schematic.CUE.Template
		}
		if schematic.Terraform != nil {
			tmpl.CapabilityCategory = types.TerraformCategory
			tmpl.Terraform = schematic.Terraform
			return nil
		}
	}

	if tmpl.TemplateStr == "" && ext != nil {
		tmpl.CapabilityCategory = types.CUECategory
		extension := map[string]interface{}{}
		if err := json.Unmarshal(ext.Raw, &extension); err != nil {
			return errors.Wrap(err, "cannot parse capability extension")
		}
		if extTemplate, ok := extension["template"]; ok {
			if tmpStr, ok := extTemplate.(string); ok {
				tmpl.TemplateStr = tmpStr
			}
		}
	}
	return nil
}

// ConvertTemplateJSON2Object convert spec.extension or spec.schematic to object
func ConvertTemplateJSON2Object(capabilityName string, in *runtime.RawExtension, schematic *common.Schematic) (types.Capability, error) {
	var t types.Capability
	t.Name = capabilityName
	if in != nil && in.Raw != nil {
		err := json.Unmarshal(in.Raw, &t)
		if err != nil {
			return t, errors.Wrapf(err, "parse extension fail")
		}
	}
	capTemplate := &Template{}
	if err := loadSchematicToTemplate(capTemplate, nil, schematic, in); err != nil {
		return t, errors.WithMessage(err, "cannot resolve schematic")
	}
	if capTemplate.TemplateStr != "" {
		t.CueTemplate = capTemplate.TemplateStr
	}
	return t, nil
}

// definitionKind returns the upgrade.DefinitionKind for this template, derived from
// whichever definition pointer is populated. Defaults to ComponentKind.
func (t *Template) definitionKind() upgrade.DefinitionKind {
	switch {
	case t.TraitDefinition != nil:
		return upgrade.TraitKind
	case t.PolicyDefinition != nil:
		return upgrade.PolicyKind
	case t.WorkflowStepDefinition != nil:
		return upgrade.WorkflowStepKind
	default:
		return upgrade.ComponentKind
	}
}

func (t *Template) AsStatusRequest(parameter map[string]interface{}) *health.StatusRequest {
	kind := t.definitionKind()
	healthCUE, _ := upgrade.EnsureCueVersionCompatibility(t.Health, "health", kind, upgrade.TemplateAreaHealth)
	customCUE, _ := upgrade.EnsureCueVersionCompatibility(t.CustomStatus, "customStatus", kind, upgrade.TemplateAreaCustomStatus)
	detailsCUE, _ := upgrade.EnsureCueVersionCompatibility(t.Details, "statusDetails", kind, upgrade.TemplateAreaStatusDetail)
	return &health.StatusRequest{
		Health:    healthCUE,
		Custom:    customCUE,
		Details:   detailsCUE,
		Parameter: parameter,
		Ancestors: upgradedAncestors(t.AncestorStatus, kind),
	}
}

// upgradedAncestors puts what a definition inherits through the same CUE
// compatibility pass as its own. A parent was written against whatever CUE
// shipped when it was authored, and extending it must not mean inheriting a
// syntax error.
func upgradedAncestors(ancestors []health.Snippets, kind upgrade.DefinitionKind) []health.Snippets {
	if len(ancestors) == 0 {
		return nil
	}
	out := make([]health.Snippets, 0, len(ancestors))
	for _, a := range ancestors {
		h, _ := upgrade.EnsureCueVersionCompatibility(a.Health, "health", kind, upgrade.TemplateAreaHealth)
		c, _ := upgrade.EnsureCueVersionCompatibility(a.Custom, "customStatus", kind, upgrade.TemplateAreaCustomStatus)
		d, _ := upgrade.EnsureCueVersionCompatibility(a.Details, "statusDetails", kind, upgrade.TemplateAreaStatusDetail)
		out = append(out, health.Snippets{Health: h, Custom: c, Details: d})
	}
	return out
}

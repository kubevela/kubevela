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

package docgen

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	"github.com/Masterminds/semver"
	"github.com/pkg/errors"
	kerrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	commontypes "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/appfile"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/cue"
	"github.com/oam-dev/kubevela/pkg/definition"
	"github.com/oam-dev/kubevela/pkg/definition/cachekey"
	"github.com/oam-dev/kubevela/pkg/definition/propexpr"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/sources"
	"github.com/oam-dev/kubevela/pkg/utils"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/pkg/webhook/core.oam.dev/v1beta1/sourcedefinition"
	"github.com/oam-dev/kubevela/references/docgen/fix"
)

// DescriptionUndefined indicates the description is not defined
const DescriptionUndefined = "description not defined"

// GetCapabilitiesFromCluster will get capability from K8s cluster
func GetCapabilitiesFromCluster(ctx context.Context, namespace string, c common.Args, selector labels.Selector) ([]types.Capability, error) {
	caps, erl, err := GetComponentsFromCluster(ctx, namespace, c, selector)
	for _, er := range erl {
		klog.Infof("get component capability %v", er)
	}
	if err != nil {
		return nil, err
	}

	traits, erl, err := GetTraitsFromCluster(ctx, namespace, c, selector)
	if err != nil {
		return nil, err
	}
	for _, er := range erl {
		klog.Infof("get trait capability %v", er)
	}
	caps = append(caps, traits...)

	plcs, erl, err := GetPolicies(ctx, namespace, c)
	if err != nil {
		return nil, err
	}
	for _, er := range erl {
		klog.Infof("get policy capability %v", er)
	}
	caps = append(caps, plcs...)

	wfs, erl, err := GetWorkflowSteps(ctx, namespace, c)
	if err != nil {
		return nil, err
	}
	for _, er := range erl {
		klog.Infof("get workflow step %v", er)
	}
	caps = append(caps, wfs...)

	srcs, erl, err := GetSources(ctx, namespace, c)
	if err != nil {
		return nil, err
	}
	for _, er := range erl {
		klog.Infof("get source capability %v", er)
	}
	caps = append(caps, srcs...)

	return caps, nil
}

// GetNamespacedCapabilitiesFromCluster will get capability from K8s cluster in the specified namespace and default namespace
// If the definition could be found from `namespace`, try to find in namespace `types.DefaultKubeVelaNS`
func GetNamespacedCapabilitiesFromCluster(ctx context.Context, namespace string, c common.Args, selector labels.Selector) ([]types.Capability, error) {
	var capabilities []types.Capability

	if workloads, _, err := GetComponentsFromClusterWithValidateOption(ctx, namespace, c, selector, false); err == nil {
		capabilities = append(capabilities, workloads...)
	}

	if traits, _, err := GetTraitsFromClusterWithValidateOption(ctx, namespace, c, selector, false); err == nil {
		capabilities = append(capabilities, traits...)
	}

	if workflowSteps, _, err := GetWorkflowSteps(ctx, namespace, c); err == nil {
		capabilities = append(capabilities, workflowSteps...)
	}

	if policies, _, err := GetPolicies(ctx, namespace, c); err == nil {
		capabilities = append(capabilities, policies...)
	}

	if sources, _, err := GetSources(ctx, namespace, c); err == nil {
		capabilities = append(capabilities, sources...)
	}

	if namespace != types.DefaultKubeVelaNS {
		// get components from default namespace
		if workloads, _, err := GetComponentsFromClusterWithValidateOption(ctx, types.DefaultKubeVelaNS, c, selector, false); err == nil {
			capabilities = append(capabilities, workloads...)
		}

		// get traits from default namespace
		if traits, _, err := GetTraitsFromClusterWithValidateOption(ctx, types.DefaultKubeVelaNS, c, selector, false); err == nil {
			capabilities = append(capabilities, traits...)
		}

		if workflowSteps, _, err := GetWorkflowSteps(ctx, types.DefaultKubeVelaNS, c); err == nil {
			capabilities = append(capabilities, workflowSteps...)
		}

		if policies, _, err := GetPolicies(ctx, types.DefaultKubeVelaNS, c); err == nil {
			capabilities = append(capabilities, policies...)
		}

		if sources, _, err := GetSources(ctx, types.DefaultKubeVelaNS, c); err == nil {
			capabilities = append(capabilities, sources...)
		}
	}

	if len(capabilities) > 0 {
		return capabilities, nil
	}
	if namespace == types.DefaultKubeVelaNS {
		return nil, fmt.Errorf("could not find any components, traits, workflowSteps, policies or sources from namespace %s", namespace)
	}
	return nil, fmt.Errorf("could not find any components, traits, workflowSteps, policies or sources from namespace %s and %s", namespace, types.DefaultKubeVelaNS)
}

// GetComponentsFromCluster will get capability from K8s cluster
func GetComponentsFromCluster(ctx context.Context, namespace string, c common.Args, selector labels.Selector) ([]types.Capability, []error, error) {
	return GetComponentsFromClusterWithValidateOption(ctx, namespace, c, selector, true)
}

// GetComponentsFromClusterWithValidateOption will get capability from K8s cluster with an option whether to valid Components
func GetComponentsFromClusterWithValidateOption(ctx context.Context, namespace string, c common.Args, selector labels.Selector, validateFlag bool) ([]types.Capability, []error, error) {
	newClient, err := c.GetClient()
	if err != nil {
		return nil, nil, err
	}

	var templates []types.Capability
	var componentsDefs v1beta1.ComponentDefinitionList
	err = newClient.List(ctx, &componentsDefs, &client.ListOptions{Namespace: namespace, LabelSelector: selector})
	if err != nil {
		return nil, nil, fmt.Errorf("list ComponentDefinition err: %w", err)
	}

	var templateErrors []error
	for _, cd := range componentsDefs.Items {
		defRef := commontypes.DefinitionReference{
			Name: cd.Spec.Workload.Type,
		}
		if cd.Spec.Workload.Type != types.AutoDetectWorkloadDefinition {
			defRef, err = util.ConvertWorkloadGVK2Definition(newClient.RESTMapper(), cd.Spec.Workload.Definition)
			if err != nil {
				return nil, nil, err
			}
		}

		tmp, err := GetCapabilityByComponentDefinitionObject(cd, defRef.Name)
		if err != nil {
			templateErrors = append(templateErrors, err)
			continue
		}
		if validateFlag && defRef.Name != types.AutoDetectWorkloadDefinition {
			if err = validateCapabilities(newClient.RESTMapper(), cd.Name, defRef); err != nil {
				return nil, nil, err
			}
		}
		templates = append(templates, *tmp)
	}
	return templates, templateErrors, nil
}

// GetTraitsFromCluster will get capability from K8s cluster
func GetTraitsFromCluster(ctx context.Context, namespace string, c common.Args, selector labels.Selector) ([]types.Capability, []error, error) {
	return GetTraitsFromClusterWithValidateOption(ctx, namespace, c, selector, true)
}

// GetTraitsFromClusterWithValidateOption will get capability from K8s cluster with an option whether to valid Traits
func GetTraitsFromClusterWithValidateOption(ctx context.Context, namespace string, c common.Args, selector labels.Selector, validateFlag bool) ([]types.Capability, []error, error) {
	newClient, err := c.GetClient()
	if err != nil {
		return nil, nil, err
	}
	var templates []types.Capability
	var traitDefs v1beta1.TraitDefinitionList
	err = newClient.List(ctx, &traitDefs, &client.ListOptions{Namespace: namespace, LabelSelector: selector})
	if err != nil {
		return nil, nil, fmt.Errorf("list TraitDefinition err: %w", err)
	}

	var templateErrors []error
	for _, td := range traitDefs.Items {
		var tmp *types.Capability
		var err error
		// FIXME: remove this temporary fix when https://github.com/cue-lang/cue/issues/2047 is fixed
		if td.Name == "container-image" {
			tmp = fix.CapContainerImage
		} else {
			tmp, err = GetCapabilityByTraitDefinitionObject(td)
			if err != nil {
				templateErrors = append(templateErrors, errors.Wrapf(err, "handle trait template `%s` failed", td.Name))
				continue
			}
		}
		tmp.Namespace = namespace
		if validateFlag {
			if err = validateCapabilities(newClient.RESTMapper(), td.Name, td.Spec.Reference); err != nil {
				return nil, nil, err
			}
		}
		templates = append(templates, *tmp)
	}
	return templates, templateErrors, nil
}

// GetWorkflowSteps will get WorkflowStepDefinition list
func GetWorkflowSteps(ctx context.Context, namespace string, c common.Args) ([]types.Capability, []error, error) {
	newClient, err := c.GetClient()
	if err != nil {
		return nil, nil, err
	}

	var templates []types.Capability
	var workflowStepDefs v1beta1.WorkflowStepDefinitionList
	err = newClient.List(ctx, &workflowStepDefs, &client.ListOptions{Namespace: namespace})
	if err != nil {
		return nil, nil, fmt.Errorf("list WorkflowStepDefinition err: %w", err)
	}

	var templateErrors []error
	for _, def := range workflowStepDefs.Items {
		tmp, err := GetCapabilityByWorkflowStepDefinitionObject(def)
		if err != nil {
			templateErrors = append(templateErrors, errors.WithMessage(err, def.Name))
			continue
		}
		templates = append(templates, *tmp)
	}
	return templates, templateErrors, nil
}

// GetPolicies will get Policy from K8s cluster
func GetPolicies(ctx context.Context, namespace string, c common.Args) ([]types.Capability, []error, error) {
	newClient, err := c.GetClient()
	if err != nil {
		return nil, nil, err
	}

	var templates []types.Capability
	var defs v1beta1.PolicyDefinitionList
	err = newClient.List(ctx, &defs, &client.ListOptions{Namespace: namespace})
	if err != nil {
		return nil, nil, fmt.Errorf("list PolicyDefinition err: %w", err)
	}

	var templateErrors []error
	for _, def := range defs.Items {
		tmp, err := GetCapabilityByPolicyDefinitionObject(def)
		if err != nil {
			templateErrors = append(templateErrors, err)
			continue
		}
		templates = append(templates, *tmp)
	}
	return templates, templateErrors, nil
}

// GetSources gets SourceDefinitions from cluster
func GetSources(ctx context.Context, namespace string, c common.Args) ([]types.Capability, []error, error) {
	newClient, err := c.GetClient()
	if err != nil {
		return nil, nil, err
	}

	var templates []types.Capability
	var defs v1beta1.SourceDefinitionList
	err = newClient.List(ctx, &defs, &client.ListOptions{Namespace: namespace})
	if err != nil {
		return nil, nil, fmt.Errorf("list SourceDefinition err: %w", err)
	}

	var templateErrors []error
	for _, def := range defs.Items {
		tmp, err := GetCapabilityBySourceDefinitionObject(def)
		if err != nil {
			templateErrors = append(templateErrors, err)
			continue
		}
		templates = append(templates, *tmp)
	}
	return templates, templateErrors, nil
}

// validateCapabilities validates whether GVK are successfully retrieved.
func validateCapabilities(mapper meta.RESTMapper, definitionName string, reference commontypes.DefinitionReference) error {
	_, err := util.GetGVKFromDefinition(mapper, reference)
	if err != nil {
		errMsg := err.Error()
		var substr = "no matches for "
		if strings.Contains(errMsg, substr) {
			return fmt.Errorf("expected provider: %s", strings.Split(errMsg, substr)[1])
		}
		return fmt.Errorf("installing capability '%s'... %w", definitionName, err)
	}
	return nil
}

// HandleDefinition will handle definition to capability
func HandleDefinition(name, crdName string, annotation, labels map[string]string, extension *runtime.RawExtension, tp types.CapType,
	applyTo []string, schematic *commontypes.Schematic) (types.Capability, error) {
	var tmp types.Capability
	tmp, err := HandleTemplate(extension, schematic, name)
	if err != nil {
		return types.Capability{}, err
	}
	tmp.Type = tp
	if tp == types.TypeTrait {
		tmp.AppliesTo = applyTo
	}
	tmp.CrdName = crdName
	tmp.Description = GetDescription(annotation)
	tmp.Example = GetExample(annotation)
	tmp.Labels = labels
	return tmp, nil
}

// GetDescription get description from annotation
func GetDescription(annotation map[string]string) string {
	if annotation == nil {
		return DescriptionUndefined
	}
	desc, ok := annotation[types.AnnoDefinitionDescription]
	if !ok {
		return DescriptionUndefined
	}
	desc = strings.ReplaceAll(desc, "\n", " ")
	return desc
}

// GetExample get example markdown from annotation specified url
func GetExample(annotation map[string]string) string {
	if annotation == nil {
		return ""
	}
	examplePath, ok := annotation[types.AnnoDefinitionExampleURL]
	if !ok {
		return ""
	}
	if !utils.IsValidURL(examplePath) {
		return ""
	}
	data, err := common.HTTPGetWithOption(context.Background(), examplePath, nil)
	if err != nil {
		return ""
	}
	if strings.HasSuffix(examplePath, ".yaml") {
		return fmt.Sprintf("```yaml\n%s\n```", string(data))
	}
	return string(data)
}

// HandleTemplate will handle definition template to capability
func HandleTemplate(in *runtime.RawExtension, schematic *commontypes.Schematic, name string) (types.Capability, error) {
	tmp, err := appfile.ConvertTemplateJSON2Object(name, in, schematic)
	if err != nil {
		return types.Capability{}, err
	}
	tmp.Name = name
	// if spec.template is not empty it should has the highest priority
	if schematic != nil {
		if schematic.CUE != nil {
			tmp.CueTemplate = schematic.CUE.Template
			tmp.CueTemplateURI = ""
		}
		if schematic.Terraform != nil {
			tmp.Category = types.TerraformCategory
			tmp.TerraformConfiguration = schematic.Terraform.Configuration
			tmp.ConfigurationType = schematic.Terraform.Type
			tmp.Path = schematic.Terraform.Path
			return tmp, nil
		}
	}
	if tmp.CueTemplateURI != "" {
		b, err := common.HTTPGetWithOption(context.Background(), tmp.CueTemplateURI, nil)
		if err != nil {
			return types.Capability{}, err
		}
		tmp.CueTemplate = string(b)
	}
	if tmp.CueTemplate == "" {
		return types.Capability{}, errors.New("template not exist in definition")
	}
	// TODO: Accept context parameter for proper cancellation/timeout support
	// Currently using Background() to avoid breaking changes to function
	tmp.Parameters, err = cue.GetParametersWithCuex(context.Background(), tmp.CueTemplate)
	if err != nil && !errors.Is(err, cue.ErrParameterNotExist) {
		return types.Capability{}, err
	}
	tmp.Category = types.CUECategory
	return tmp, nil
}

// GetCapabilityByName gets capability by definition name: a crate-backed
// definition by its Form 3 reference (crate/v<N>/name), any definition by its
// object name. It looks in ns, then vela-system.
func GetCapabilityByName(ctx context.Context, c common.Args, capabilityName string, ns string) (*types.Capability, error) {
	newClient, err := c.GetClient()
	if err != nil {
		return nil, err
	}
	defCtx := util.SetNamespaceInCtx(ctx, ns)
	_, _, _, isRef := naming.ParseReference(capabilityName)
	// get reads the definition of capType that capabilityName names into obj,
	// reporting whether it exists.
	get := func(obj client.Object, capType types.CapType) (bool, error) {
		name := capabilityName
		if isRef {
			resolved, rerr := appfile.ResolveCrateType(defCtx, newClient, capabilityName, capType)
			if rerr != nil {
				return false, rerr
			}
			name = resolved
		}
		gerr := newClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, obj)
		if kerrors.IsNotFound(gerr) {
			gerr = newClient.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: name}, obj)
		}
		// Any failure leaves the name to the next kind.
		return gerr == nil, nil
	}

	var componentDef v1beta1.ComponentDefinition
	if found, err := get(&componentDef, types.TypeComponentDefinition); err != nil {
		return nil, err
	} else if found {
		var refName string

		// if workload type of ComponentDefinition is unclear,
		// set the DefinitionReference's Name to AutoDetectWorkloadDefinition
		if componentDef.Spec.Workload.Type == types.AutoDetectWorkloadDefinition {
			refName = types.AutoDetectWorkloadDefinition
		} else {
			ref, err := util.ConvertWorkloadGVK2Definition(newClient.RESTMapper(), componentDef.Spec.Workload.Definition)
			if err != nil {
				return nil, err
			}
			refName = ref.Name
		}
		return GetCapabilityByComponentDefinitionObject(componentDef, refName)
	}

	var traitDef v1beta1.TraitDefinition
	if found, err := get(&traitDef, types.TypeTrait); err != nil {
		return nil, err
	} else if found {
		return GetCapabilityByTraitDefinitionObject(traitDef)
	}

	var wfStepDef v1beta1.WorkflowStepDefinition
	if found, err := get(&wfStepDef, types.TypeWorkflowStep); err != nil {
		return nil, err
	} else if found {
		return GetCapabilityByWorkflowStepDefinitionObject(wfStepDef)
	}

	var policyDef v1beta1.PolicyDefinition
	if found, err := get(&policyDef, types.TypePolicy); err != nil {
		return nil, err
	} else if found {
		return GetCapabilityByPolicyDefinitionObject(policyDef)
	}

	var sourceDef v1beta1.SourceDefinition
	if found, err := get(&sourceDef, types.TypeSource); err != nil {
		return nil, err
	} else if found {
		return GetCapabilityBySourceDefinitionObject(sourceDef)
	}

	if hint := appfile.CrateNameHint(defCtx, newClient, capabilityName,
		types.TypeComponentDefinition, types.TypeTrait, types.TypeWorkflowStep, types.TypePolicy, types.TypeSource); hint != nil {
		return nil, hint
	}
	if ns == types.DefaultKubeVelaNS {
		return nil, fmt.Errorf("could not find %s in namespace %s", capabilityName, ns)
	}
	return nil, fmt.Errorf("could not find %s in namespace %s, or %s", capabilityName, ns, types.DefaultKubeVelaNS)
}

// GetCapabilityFromDefinitionRevision gets capabilities from the underlying Definition in DefinitionRevisions
func GetCapabilityFromDefinitionRevision(ctx context.Context, c common.Args, ns, defName string, r int64) (*types.Capability, error) {
	k8sClient, err := c.GetClient()
	if err != nil {
		return nil, err
	}

	revs, err := definition.SearchDefinitionRevisions(ctx, k8sClient, ns, defName, "", r)
	if err != nil {
		return nil, err
	}
	// `ns` defaults to `default` in `vela show`, if user doesn't specify anything,
	// which often is not the desired behavior.
	// So we need to search again in the vela-system namespace, if no revisions found.
	// This behavior is consistent with the code above in GetCapabilityByName(), which also does double-search.
	if len(revs) == 0 && ns == "default" {
		revs, err = definition.SearchDefinitionRevisions(ctx, k8sClient, types.DefaultKubeVelaNS, defName, "", r)
		if err != nil {
			return nil, err
		}
	}
	if len(revs) == 0 {
		return nil, fmt.Errorf("no %s with revision %d found in namespace %s", defName, r, searchedNamespaces(ns))
	}

	return capabilityFromDefinitionRevision(revs[0], defName, k8sClient.RESTMapper())
}

// GetCapabilityFromDefinitionVersion gets capabilities from the underlying Definition of the
// DefinitionRevision whose embedded definition matches the given semantic version (spec.version).
// A full version (1.2.3) must match exactly; a partial one (3, 3.1) matches every version with
// those leading numbers, and the highest matching version wins.
func GetCapabilityFromDefinitionVersion(ctx context.Context, c common.Args, ns, defName, version string) (*types.Capability, error) {
	return getCapabilityFromRevisionFlag(ctx, c, ns, defName, 0, version)
}

// GetCapabilityFromRevisionNumber gets capabilities for a bare --revision number. Each definition
// type of defName is resolved on its own: for a type whose revisions set spec.version the number
// is its major version, otherwise it is the DefinitionRevision number. Definitions of different
// types share names, so a number that matches in more than one type is an error.
func GetCapabilityFromRevisionNumber(ctx context.Context, c common.Args, ns, defName string, rev int64) (*types.Capability, error) {
	return getCapabilityFromRevisionFlag(ctx, c, ns, defName, rev, "")
}

func getCapabilityFromRevisionFlag(ctx context.Context, c common.Args, ns, defName string, rev int64, version string) (*types.Capability, error) {
	k8sClient, err := c.GetClient()
	if err != nil {
		return nil, err
	}
	best, err := findDefinitionRevision(ctx, k8sClient, ns, defName, rev, version)
	if err != nil {
		return nil, err
	}
	return capabilityFromDefinitionRevision(*best, defName, k8sClient.RESTMapper())
}

// VersionPageName is the docs site page of one version (or revision number) of a definition,
// named like the DefinitionRevision object: <name>-v<version>. The name becomes a file name
// and a link, so only pass versions accepted by isSafePageVersion.
func VersionPageName(defName, version string) string {
	return defName + "-v" + strings.TrimPrefix(version, "v")
}

// safePageVersion matches the characters of a semantic version. spec.version is not
// validated everywhere (the webhook is optional), so anything else, path separators
// in particular, must not reach a page file name.
var safePageVersion = regexp.MustCompile(`^[0-9A-Za-z.+_-]+$`)

func isSafePageVersion(version string) bool {
	return safePageVersion.MatchString(version)
}

// VersionDocs describes the per-version pages CreateVersionMarkdown wrote for one definition.
type VersionDocs struct {
	Name string
	Type types.CapType
	// Versions are the definition's spec.version values, highest first; each has a page named
	// VersionPageName(Name, version). Versions that are not safe as a page name are left out.
	Versions []string
	// Page is the page (without .md) the requested revision or version resolves to, empty if none was requested.
	Page string
	// PageType is the type directory of Page. It differs from Type when the requested revision
	// resolves to a definition of another type with the same name.
	PageType types.CapType
}

// CreateVersionMarkdown writes one page per spec.version of the definition defName of type capType
// into baseRefPath/<type>/<name>-v<version>.md. When rev or version is set it also resolves the page
// to open across all definition types named defName, as GetCapabilityFromDefinitionVersion and
// GetCapabilityFromRevisionNumber do, and writes that page: <name>-v<version>.md for a revision
// that sets spec.version, <name>-v<rev>.md otherwise.
func (ref *MarkdownReference) CreateVersionMarkdown(ctx context.Context, c common.Args, ns, defName string, capType types.CapType, baseRefPath string, rev int64, version string) (*VersionDocs, error) {
	docs := &VersionDocs{Name: defName, Type: capType}
	defType, ok := capTypeToDefinitionType[capType]
	if !ok {
		if rev != 0 || version != "" {
			return nil, fmt.Errorf("type %s of %s has no revisions", capType, defName)
		}
		return docs, nil
	}
	k8sClient, err := c.GetClient()
	if err != nil {
		return nil, err
	}
	revs, err := listDefinitionRevisions(ctx, k8sClient, ns, defName, defType)
	if err != nil {
		return nil, err
	}
	write := func(r v1beta1.DefinitionRevision, pageType types.CapType, page string) error {
		capability, err := capabilityFromDefinitionRevision(r, defName, k8sClient.RESTMapper())
		if err != nil {
			return err
		}
		doc, err := ref.GenerateMarkdownForCap(ctx, *capability, false)
		if err != nil {
			return err
		}
		dir := filepath.Join(baseRefPath, string(pageType))
		if err := os.MkdirAll(dir, 0750); err != nil {
			return err
		}
		return writeFileReplacing(filepath.Join(dir, page+".md"), doc)
	}

	for _, v := range definitionVersions(revs) {
		if !isSafePageVersion(v) {
			klog.Warningf("skipping the docs page of version %q of %s: not a valid page name", v, defName)
			continue
		}
		docs.Versions = append(docs.Versions, v)
		// The highest revision carrying exactly this spec.version.
		var latest *v1beta1.DefinitionRevision
		for i := range revs {
			if definitionRevisionVersion(revs[i]) == v && (latest == nil || revs[i].Spec.Revision > latest.Spec.Revision) {
				latest = &revs[i]
			}
		}
		if err := write(*latest, capType, VersionPageName(defName, v)); err != nil {
			return nil, err
		}
	}

	if rev == 0 && version == "" {
		return docs, nil
	}
	best, err := findDefinitionRevision(ctx, k8sClient, ns, defName, rev, version)
	if err != nil {
		return nil, err
	}
	pageType, ok := capTypeOf(best.Spec.DefinitionType)
	if !ok {
		return nil, fmt.Errorf("%s %s has no docs page", best.Spec.DefinitionType, defName)
	}
	pageVersion := definitionRevisionVersion(*best)
	if pageVersion == "" {
		pageVersion = strconv.FormatInt(best.Spec.Revision, 10)
	}
	if !isSafePageVersion(pageVersion) {
		return nil, fmt.Errorf("version %q of %s is not a valid docs page name", pageVersion, defName)
	}
	docs.Page = VersionPageName(defName, pageVersion)
	docs.PageType = pageType
	if err := write(*best, pageType, docs.Page); err != nil {
		return nil, err
	}
	return docs, nil
}

var capTypeToDefinitionType = map[types.CapType]commontypes.DefinitionType{
	types.TypeComponentDefinition: commontypes.ComponentType,
	types.TypeTrait:               commontypes.TraitType,
	types.TypePolicy:              commontypes.PolicyType,
	types.TypeWorkflowStep:        commontypes.WorkflowStepType,
}

func capTypeOf(defType commontypes.DefinitionType) (types.CapType, bool) {
	for capType, t := range capTypeToDefinitionType {
		if t == defType {
			return capType, true
		}
	}
	return "", false
}

// versionNotFound is the error for a version that no revision of a definition with spec.version
// has. It is its own type so callers can word their message in terms of "version", not "revision".
type versionNotFound struct{ msg string }

func (e *versionNotFound) Error() string { return e.msg }

func versionNotFoundError(defName, version, ns string) error {
	return &versionNotFound{msg: fmt.Sprintf("no %s with version %s found in namespace %s", defName, version, searchedNamespaces(ns))}
}

// searchedNamespaces names the namespaces findDefinitionRevision searched for ns. It searches
// vela-system as well only when ns is default, so it names vela-system only then (and never twice).
func searchedNamespaces(ns string) string {
	if ns == "default" {
		return ns + " or " + types.DefaultKubeVelaNS
	}
	return ns
}

// VersionsMarkdown returns the "## Versions" section for the main page of the definition: a link
// to each version page, newest first. It is empty for a definition without spec.version.
func (d *VersionDocs) VersionsMarkdown() string {
	if d == nil || len(d.Versions) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Versions\n\n")
	for _, v := range d.Versions {
		// The docs site resolves links from its root (as the sidebar's do), so include the type folder.
		fmt.Fprintf(&b, "- [%s](%s/%s.md)\n", v, d.Type, VersionPageName(d.Name, v))
	}
	return b.String()
}

// listDefinitionRevisions lists all DefinitionRevisions of defName in ns, or in vela-system
// when ns is default and has none.
func listDefinitionRevisions(ctx context.Context, k8sClient client.Client, ns, defName string, defType commontypes.DefinitionType) ([]v1beta1.DefinitionRevision, error) {
	revs, err := definition.SearchDefinitionRevisions(ctx, k8sClient, ns, defName, defType, 0)
	if err != nil {
		return nil, err
	}
	if len(revs) == 0 && ns == "default" {
		return definition.SearchDefinitionRevisions(ctx, k8sClient, types.DefaultKubeVelaNS, defName, defType, 0)
	}
	return revs, nil
}

// findDefinitionRevision returns the DefinitionRevision of defName, of any definition type, that
// --revision selects (see resolveDefinitionRevision). Like GetCapabilityFromDefinitionRevision, it
// searches vela-system when ns is default and nothing matches there.
func findDefinitionRevision(ctx context.Context, k8sClient client.Client, ns, defName string, rev int64, version string) (*v1beta1.DefinitionRevision, error) {
	namespaces := []string{ns}
	if ns == "default" {
		namespaces = append(namespaces, types.DefaultKubeVelaNS)
	}
	var versioned, unversioned bool
	for _, searchNS := range namespaces {
		revs, err := definition.SearchDefinitionRevisions(ctx, k8sClient, searchNS, defName, "", 0)
		if err != nil {
			return nil, err
		}
		best, err := resolveDefinitionRevision(revs, defName, rev, version)
		if err != nil || best != nil {
			return best, err
		}
		for _, group := range groupByDefinitionType(revs) {
			if len(definitionVersions(group)) > 0 {
				versioned = true
			} else {
				unversioned = true
			}
		}
	}
	switch {
	case version != "":
		return nil, versionNotFoundError(defName, version, ns)
	case versioned && unversioned:
		return nil, fmt.Errorf("no %s with revision %d or version %d found in namespace %s", defName, rev, rev, searchedNamespaces(ns))
	case versioned:
		return nil, versionNotFoundError(defName, strconv.FormatInt(rev, 10), ns)
	default:
		return nil, fmt.Errorf("no %s with revision %d found in namespace %s", defName, rev, searchedNamespaces(ns))
	}
}

// resolveDefinitionRevision returns the revision in revs that --revision selects, or nil without
// an error when none matches. Each definition type in revs is resolved on its own: a version
// matches spec.version; a bare rev is the major version of a type whose revisions set spec.version
// and the revision number of a type that does not. Definition names are shared across types, so
// a match in more than one type is an error instead of a guess.
func resolveDefinitionRevision(revs []v1beta1.DefinitionRevision, defName string, rev int64, version string) (*v1beta1.DefinitionRevision, error) {
	var matches []v1beta1.DefinitionRevision
	for _, group := range groupByDefinitionType(revs) {
		want := version
		if want == "" && len(definitionVersions(group)) > 0 {
			want = strconv.FormatInt(rev, 10)
		}
		var m *v1beta1.DefinitionRevision
		if want != "" {
			m = pickVersionedRevision(group, want)
		} else if i := slices.IndexFunc(group, func(r v1beta1.DefinitionRevision) bool { return r.Spec.Revision == rev }); i >= 0 {
			m = &group[i]
		}
		if m != nil {
			matches = append(matches, *m)
		}
	}
	switch len(matches) {
	case 0:
		return nil, nil
	case 1:
		return &matches[0], nil
	}
	kinds := make([]string, 0, len(matches))
	for _, m := range matches {
		kinds = append(kinds, string(m.Spec.DefinitionType))
	}
	sort.Strings(kinds)
	requested := "version " + version
	if version == "" {
		requested = "revision " + strconv.FormatInt(rev, 10)
	}
	return nil, fmt.Errorf("%s of %s matches more than one definition type (%s)", requested, defName, strings.Join(kinds, ", "))
}

// groupByDefinitionType splits revs by definition type, in order of first appearance.
func groupByDefinitionType(revs []v1beta1.DefinitionRevision) [][]v1beta1.DefinitionRevision {
	var groups [][]v1beta1.DefinitionRevision
	index := map[commontypes.DefinitionType]int{}
	for _, r := range revs {
		i, ok := index[r.Spec.DefinitionType]
		if !ok {
			i = len(groups)
			index[r.Spec.DefinitionType] = i
			groups = append(groups, nil)
		}
		groups[i] = append(groups[i], r)
	}
	return groups
}

// definitionVersions returns the distinct non-empty spec.version values of revs, highest first.
func definitionVersions(revs []v1beta1.DefinitionRevision) []string {
	var versions []string
	for _, r := range revs {
		if v := definitionRevisionVersion(r); v != "" && !slices.Contains(versions, v) {
			versions = append(versions, v)
		}
	}
	sort.SliceStable(versions, func(i, j int) bool { return compareDefinitionVersions(versions[i], versions[j]) > 0 })
	return versions
}

// pickVersionedRevision returns the revision in revs (all of one definition type) whose
// spec.version matches version: the highest matching spec.version, and among equal versions
// the highest revision number. It returns nil when nothing matches.
func pickVersionedRevision(revs []v1beta1.DefinitionRevision, version string) *v1beta1.DefinitionRevision {
	var best *v1beta1.DefinitionRevision
	for i := range revs {
		m := &revs[i]
		if !definitionVersionMatches(definitionRevisionVersion(*m), version) {
			continue
		}
		if best == nil {
			best = m
			continue
		}
		cmp := compareDefinitionVersions(definitionRevisionVersion(*m), definitionRevisionVersion(*best))
		if cmp > 0 || (cmp == 0 && m.Spec.Revision > best.Spec.Revision) {
			best = m
		}
	}
	return best
}

// definitionRevisionVersion returns spec.version of the definition embedded in rev.
func definitionRevisionVersion(rev v1beta1.DefinitionRevision) string {
	switch rev.Spec.DefinitionType {
	case commontypes.ComponentType:
		return rev.Spec.ComponentDefinition.Spec.Version
	case commontypes.TraitType:
		return rev.Spec.TraitDefinition.Spec.Version
	case commontypes.PolicyType:
		return rev.Spec.PolicyDefinition.Spec.Version
	case commontypes.WorkflowStepType:
		return rev.Spec.WorkflowStepDefinition.Spec.Version
	case commontypes.SourceType:
		return rev.Spec.SourceDefinition.Spec.Version
	default:
		return ""
	}
}

// definitionVersionMatches reports whether the spec.version have matches the requested want.
// A want with fewer than three numeric parts (3, 3.1) matches every version with those leading
// numbers. A full want (1.2.3) matches semantically equal versions, falling back to a plain
// comparison (ignoring a leading "v") when either side is not a valid semver.
func definitionVersionMatches(have, want string) bool {
	if have == "" || want == "" {
		return false
	}
	want = strings.TrimPrefix(want, "v")
	if prefix, ok := partialVersion(want); ok {
		hv, err := semver.NewVersion(have)
		if err != nil || hv.Major() != prefix[0] {
			return false
		}
		return len(prefix) == 1 || hv.Minor() == prefix[1]
	}
	hv, herr := semver.NewVersion(have)
	wv, werr := semver.NewVersion(want)
	if herr == nil && werr == nil {
		return hv.Equal(wv)
	}
	return strings.TrimPrefix(have, "v") == want
}

// partialVersion parses a version made of one or two numbers (3, 3.1).
func partialVersion(v string) ([]int64, bool) {
	parts := strings.Split(v, ".")
	if len(parts) > 2 {
		return nil, false
	}
	nums := make([]int64, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.ParseUint(p, 10, 63)
		if err != nil {
			return nil, false
		}
		nums = append(nums, int64(n))
	}
	return nums, true
}

// compareDefinitionVersions compares two spec.version values semantically, or as plain
// strings (ignoring a leading "v") when either is not a valid semver.
func compareDefinitionVersions(a, b string) int {
	av, aerr := semver.NewVersion(a)
	bv, berr := semver.NewVersion(b)
	if aerr == nil && berr == nil {
		return av.Compare(bv)
	}
	return strings.Compare(strings.TrimPrefix(a, "v"), strings.TrimPrefix(b, "v"))
}

// embeddedDefinitionName returns a pointer to metadata.name of the definition embedded in rev.
func embeddedDefinitionName(rev *v1beta1.DefinitionRevision) *string {
	switch rev.Spec.DefinitionType {
	case commontypes.ComponentType:
		return &rev.Spec.ComponentDefinition.Name
	case commontypes.TraitType:
		return &rev.Spec.TraitDefinition.Name
	case commontypes.WorkflowStepType:
		return &rev.Spec.WorkflowStepDefinition.Name
	case commontypes.PolicyType:
		return &rev.Spec.PolicyDefinition.Name
	case commontypes.SourceType:
		return &rev.Spec.SourceDefinition.Name
	default:
		return nil
	}
}

// capabilityFromDefinitionRevision converts the definition embedded in rev to a capability.
// defName is the definition name the revision was looked up by. The embedded definition's
// metadata.name is not validated by the CRD and becomes the capability name (and so a file
// name and a link), so it must equal defName; an embedded definition with no name takes defName.
// A crate reference (crate/v<N>/name) is compared as the installed name it stands for, the
// name SearchDefinitionRevisions looks it up by.
func capabilityFromDefinitionRevision(rev v1beta1.DefinitionRevision, defName string, mapper meta.RESTMapper) (*types.Capability, error) {
	defName = naming.DefinitionNameOf(defName)
	if name := embeddedDefinitionName(&rev); name != nil {
		switch *name {
		case defName:
		case "":
			*name = defName
		default:
			return nil, fmt.Errorf("DefinitionRevision %s/%s embeds definition %q, not %q", rev.Namespace, rev.Name, *name, defName)
		}
	}
	switch rev.Spec.DefinitionType {
	case commontypes.ComponentType:
		var refName string
		componentDef := rev.Spec.ComponentDefinition
		// if workload type of ComponentDefinition is unclear,
		// set the DefinitionReference's Name to AutoDetectWorkloadDefinition
		if componentDef.Spec.Workload.Type == types.AutoDetectWorkloadDefinition {
			refName = types.AutoDetectWorkloadDefinition
		} else {
			ref, err := util.ConvertWorkloadGVK2Definition(mapper, componentDef.Spec.Workload.Definition)
			if err != nil {
				return nil, err
			}
			refName = ref.Name
		}
		return GetCapabilityByComponentDefinitionObject(componentDef, refName)
	case commontypes.TraitType:
		return GetCapabilityByTraitDefinitionObject(rev.Spec.TraitDefinition)
	case commontypes.WorkflowStepType:
		return GetCapabilityByWorkflowStepDefinitionObject(rev.Spec.WorkflowStepDefinition)
	case commontypes.PolicyType:
		return GetCapabilityByPolicyDefinitionObject(rev.Spec.PolicyDefinition)
	case commontypes.SourceType:
		return GetCapabilityBySourceDefinitionObject(rev.Spec.SourceDefinition)
	default:
		return nil, fmt.Errorf("unsupported type %s", rev.Spec.DefinitionType)
	}
}

// GetCapabilityByComponentDefinitionObject gets capability by ComponentDefinition object
func GetCapabilityByComponentDefinitionObject(componentDef v1beta1.ComponentDefinition, referenceName string) (*types.Capability, error) {
	capability, err := HandleDefinition(componentDef.Name, referenceName, componentDef.Annotations, componentDef.Labels,
		componentDef.Spec.Extension, types.TypeComponentDefinition, nil, componentDef.Spec.Schematic)
	if err != nil {
		return nil, errors.Wrap(err, "failed to handle ComponentDefinition")
	}
	capability.Namespace = componentDef.Namespace
	capability.Extends = componentDef.Spec.Extends
	return &capability, nil
}

// GetCapabilityByTraitDefinitionObject gets capability by TraitDefinition object
func GetCapabilityByTraitDefinitionObject(traitDef v1beta1.TraitDefinition) (*types.Capability, error) {
	var (
		capability types.Capability
		err        error
	)
	capability, err = HandleDefinition(traitDef.Name, traitDef.Spec.Reference.Name, traitDef.Annotations, traitDef.Labels,
		traitDef.Spec.Extension, types.TypeTrait, nil, traitDef.Spec.Schematic)
	if err != nil {
		return nil, errors.Wrap(err, "failed to handle TraitDefinition")
	}
	capability.Namespace = traitDef.Namespace
	capability.Extends = traitDef.Spec.Extends
	return &capability, nil
}

// GetCapabilityByWorkflowStepDefinitionObject gets capability by WorkflowStepDefinition object
func GetCapabilityByWorkflowStepDefinitionObject(wfStepDef v1beta1.WorkflowStepDefinition) (*types.Capability, error) {
	capability, err := HandleDefinition(wfStepDef.Name, wfStepDef.Spec.Reference.Name, wfStepDef.Annotations, wfStepDef.Labels,
		nil, types.TypeWorkflowStep, nil, wfStepDef.Spec.Schematic)
	if err != nil {
		return nil, errors.Wrap(err, "failed to handle WorkflowStepDefinition")
	}
	capability.Namespace = wfStepDef.Namespace
	return &capability, nil
}

// GetCapabilityByPolicyDefinitionObject gets capability by PolicyDefinition object
func GetCapabilityByPolicyDefinitionObject(def v1beta1.PolicyDefinition) (*types.Capability, error) {
	capability, err := HandleDefinition(def.Name, def.Spec.Reference.Name, def.Annotations, def.Labels,
		nil, types.TypePolicy, nil, def.Spec.Schematic)
	if err != nil {
		return nil, errors.Wrap(err, "failed to handle PolicyDefinition")
	}
	capability.Namespace = def.Namespace
	return &capability, nil
}

// GetCapabilityBySourceDefinitionObject gets capability by SourceDefinition object
func GetCapabilityBySourceDefinitionObject(def v1beta1.SourceDefinition) (*types.Capability, error) {
	// SourceDefinitionSpec has no Reference field, so the CRD reference name is empty.
	capability, err := HandleDefinition(def.Name, "", def.Annotations, def.Labels,
		nil, types.TypeSource, nil, def.Spec.Schematic)
	if err != nil {
		return nil, errors.Wrap(err, "failed to handle SourceDefinition")
	}
	capability.Namespace = def.Namespace
	// Surface the source-specific output contract (schema:) and caching (storage:)
	// so `vela def show` can tell users what data the source provides and how it
	// is cached. Failures here are non-fatal: the capability is still usable.
	if capability.CueTemplate != "" {
		if outputs, err := extractSourceOutputs(capability.CueTemplate); err != nil {
			klog.Warningf("parse source outputs for %s: %v", def.Name, err)
		} else {
			capability.SourceOutputs = outputs
		}
		if storage, err := extractStorageFields(capability.CueTemplate); err != nil {
			klog.Warningf("parse source storage for %s: %v", def.Name, err)
		} else {
			capability.SourceStorage = storage
		}
		// The cache key moved into $internal: when it became generated rather than
		// authored, and this extractor read only storage: - so `vela def show`
		// stopped printing the one field an operator needs to correlate a source
		// with its cache entry. Prepended rather than appended: the key is the
		// identity, the TTL is a policy about it.
		capability.SourceStorage = append(internalCacheFields(capability.CueTemplate), capability.SourceStorage...)

		capability.SourceSurfaces = sourceSurfaces(capability.CueTemplate)
	}
	return &capability, nil
}

// internalCacheFields reads the generated $internal: block - the cache key and
// the context fields it is built from.
//
// Non-fatal on any failure, like every other extractor here: a definition that
// predates the generated block simply has nothing to show.
func internalCacheFields(template string) []types.SourceStorageField {
	fields, err := extractBlockFields(template, "$internal")
	if err != nil {
		klog.Warningf("parse source $internal block: %v", err)
		return nil
	}
	var out []types.SourceStorageField
	for _, f := range fields {
		switch f.Name {
		case "key":
			out = append(out, f)
		case "keyInputs":
			out = append(out, types.SourceStorageField{
				Name: "keyInputs", Value: formatKeyInputs(f.Value)})
		}
	}
	return out
}

// formatKeyInputs renders the generated keyInputs list as the context reads an
// author would recognise: `["cluster","namespace"]` becomes
// `context.cluster, context.namespace`.
//
// The stored form is a CUE list because that is what the generator writes and
// what admission re-derives; it is not what anyone wants to read in a table.
func formatKeyInputs(raw string) string {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.TrimPrefix(trimmed, "[")
	trimmed = strings.TrimSuffix(trimmed, "]")
	var names []string
	for _, part := range strings.Split(trimmed, ",") {
		part = strings.Trim(strings.TrimSpace(part), `"`)
		if part != "" {
			names = append(names, "context."+part)
		}
	}
	if len(names) == 0 {
		// Not a gap: a source that reads no context resolves to one entry shared
		// by the whole cluster, which is worth stating rather than leaving blank.
		return "(none - one cache entry for the whole cluster)"
	}
	return strings.Join(names, ", ")
}

// sourceSurfaces reports, for every surface, whether this source can be consumed
// there and why not when it cannot.
//
// Derived, never authored. A source is restricted by the context its template
// reads - one keyed on context.componentName cannot resolve in a workflow step,
// because no component is being rendered there - and optionally narrowed further
// by the definition's own consumableFrom. Both are already enforced at admission;
// the only thing missing was telling the author before an Application is rejected.
//
// Every surface is returned, the reachable ones included, so the caller can show a
// row each: "workflow steps: no, reads context.componentName" answers a question
// that a list quietly omitting workflow steps does not.
func sourceSurfaces(template string) []types.SourceSurface {
	fields, err := cachekey.RequiredContext(template)
	if err != nil {
		klog.Warningf("infer source context reads: %v", err)
		return nil
	}

	// Absent consumableFrom means every surface; present means only those named.
	declared, derr := sourcedefinition.ParseConsumableFrom(template)
	if derr != nil {
		klog.Warningf("parse source consumableFrom: %v", derr)
		declared = nil
	}

	out := make([]types.SourceSurface, 0, len(sources.ConsumableSurfaces))
	for _, surface := range sources.ConsumableSurfaces {
		row := types.SourceSurface{Name: propexpr.SurfacePlural(surface), Consumable: true}

		// The two exclusions are reported together because they are independent
		// and have different fixes: what a template reads can only change by
		// changing the reads, while consumableFrom is a deliberate choice.
		var reasons []string
		if missing := cachekey.MissingOn(fields, surface); len(missing) > 0 {
			reasons = append(reasons, "reads "+strings.Join(missing, ", "))
		}
		if len(declared) > 0 && !slices.Contains(declared, surface) {
			reasons = append(reasons, "not in consumableFrom")
		}
		if len(reasons) > 0 {
			row.Consumable, row.Reason = false, strings.Join(reasons, "; ")
		}
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// extractSourceOutputs parses the `schema:` block of a SourceDefinition template
// into displayable parameters. The schema block is a plain set of type
// declarations (e.g. `value: int`), so it compiles standalone once relabeled as
// a parameter block and reuses the same extractor as inputs.
func extractSourceOutputs(template string) ([]types.Parameter, error) {
	schema, err := extractTopLevelCUEBlock(template, "schema")
	if err != nil || schema == "" {
		return nil, err
	}
	params, err := cue.GetParameters("parameter: " + schema)
	if err != nil {
		if errors.Is(err, cue.ErrParameterNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return params, nil
}

// extractStorageFields parses the `storage:` block of a SourceDefinition
// template into ordered name/value pairs (storageTTL, onStaleFailure, ...).
// Values are the authored CUE expressions kept verbatim; interpolations like
// \(parameter.min) are NOT evaluated.
func extractStorageFields(template string) ([]types.SourceStorageField, error) {
	return extractBlockFields(template, "storage")
}

// extractBlockFields returns the named top-level block's fields as ordered
// name/value pairs. Used for both the authored `storage:` block and the
// generated `$internal:` one, which have the same shape and are read the same
// way - the difference between them is who writes them, not how they parse.
func extractBlockFields(template, blockName string) ([]types.SourceStorageField, error) {
	file, err := parser.ParseFile("-", template, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	for _, decl := range file.Decls {
		field, ok := decl.(*ast.Field)
		if !ok {
			continue
		}
		name, _, err := ast.LabelName(field.Label)
		if err != nil || name != blockName {
			continue
		}
		lit, ok := field.Value.(*ast.StructLit)
		if !ok {
			return nil, nil
		}
		var fields []types.SourceStorageField
		for _, el := range lit.Elts {
			sub, ok := el.(*ast.Field)
			if !ok {
				continue
			}
			subName, _, err := ast.LabelName(sub.Label)
			if err != nil {
				continue
			}
			bt, err := format.Node(sub.Value)
			if err != nil {
				return nil, err
			}
			fields = append(fields, types.SourceStorageField{
				Name:  subName,
				Value: strings.Trim(string(bt), `"`),
			})
		}
		return fields, nil
	}
	return nil, nil
}

// extractTopLevelCUEBlock returns the formatted value of the named top-level
// field from a CUE template (e.g. "schema"), or "" if absent.
func extractTopLevelCUEBlock(template, fieldName string) (string, error) {
	file, err := parser.ParseFile("-", template, parser.ParseComments)
	if err != nil {
		return "", err
	}
	for _, decl := range file.Decls {
		field, ok := decl.(*ast.Field)
		if !ok {
			continue
		}
		name, _, err := ast.LabelName(field.Label)
		if err != nil || name != fieldName {
			continue
		}
		bt, err := format.Node(field.Value)
		if err != nil {
			return "", err
		}
		return string(bt), nil
	}
	return "", nil
}

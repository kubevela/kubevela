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

package addon

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/pkg/errors"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	errors2 "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	velacache "github.com/oam-dev/kubevela/pkg/cache"
	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/defkitcrate"
	"github.com/oam-dev/kubevela/pkg/definition"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/util"
	"github.com/oam-dev/kubevela/pkg/utils"
	"github.com/oam-dev/kubevela/pkg/utils/addon"
)

const (
	compDefAnnotation         = "addon.oam.dev/componentDefinitions"
	traitDefAnnotation        = "addon.oam.dev/traitDefinitions"
	workflowStepDefAnnotation = "addon.oam.dev/workflowStepDefinitions"
	policyDefAnnotation       = "addon.oam.dev/policyDefinitions"
	sourceDefAnnotation       = "addon.oam.dev/sourceDefinitions"
	defKeytemplate            = "addon-%s-%s"
	compMapKey                = "comp"
	traitMapKey               = "trait"
	wfStepMapKey              = "wfStep"
	policyMapKey              = "policy"
	sourceMapKey              = "source"
)

// addonDefKind is one definition kind an addon can ship: the annotation on the
// addon's Application that lists the names it created, and the key prefix the
// in-use check matches an Application's types against.
type addonDefKind struct {
	kind       string
	annotation string
	mapKey     string
}

// addonDefKinds are the definition kinds an addon can ship.
var addonDefKinds = []addonDefKind{
	{kind: v1beta1.ComponentDefinitionKind, annotation: compDefAnnotation, mapKey: compMapKey},
	{kind: v1beta1.TraitDefinitionKind, annotation: traitDefAnnotation, mapKey: traitMapKey},
	{kind: v1beta1.WorkflowStepDefinitionKind, annotation: workflowStepDefAnnotation, mapKey: wfStepMapKey},
	{kind: v1beta1.PolicyDefinitionKind, annotation: policyDefAnnotation, mapKey: policyMapKey},
	{kind: v1beta1.SourceDefinitionKind, annotation: sourceDefAnnotation, mapKey: sourceMapKey},
}

// addonDefKindOf returns the addonDefKind for a definition's Kubernetes kind.
func addonDefKindOf(kind string) (addonDefKind, bool) {
	for _, k := range addonDefKinds {
		if k.kind == kind {
			return k, true
		}
	}
	return addonDefKind{}, false
}

// parse addon's created x-defs in addon-app's annotation, this will be used to check whether app still using it while disabling.
func passDefInAppAnnotation(defs []*unstructured.Unstructured, app *v1beta1.Application) error {
	names := map[string][]string{}
	for _, def := range defs {
		if !checkBondComponentExist(*def, *app) {
			// if the definition binding a component, and the component not exist, skip recording.
			continue
		}
		kind := def.GetObjectKind().GroupVersionKind().Kind
		k, ok := addonDefKindOf(kind)
		if !ok {
			return fmt.Errorf("cannot handle definition types %s, name %s", kind, def.GetName())
		}
		names[k.annotation] = append(names[k.annotation], def.GetName())
	}
	for _, k := range addonDefKinds {
		if len(names[k.annotation]) != 0 {
			app.SetAnnotations(util.MergeMapOverrideWithDst(app.GetAnnotations(), map[string]string{k.annotation: strings.Join(names[k.annotation], ",")}))
		}
	}
	return nil
}

// checkAddonHasBeenUsed lists the Applications using a definition the addon
// installed: one its Application lists, one it keeps deprecated, or one its
// crate Applications install. Each type an Application writes is resolved to
// the installed name it names, as admission does.
func checkAddonHasBeenUsed(ctx context.Context, k8sClient client.Client, name string, addonApp v1beta1.Application, config *rest.Config) ([]v1beta1.Application, error) {
	apps := v1beta1.ApplicationList{}
	if err := k8sClient.List(ctx, &apps, client.InNamespace("")); err != nil {
		return nil, err
	}

	if len(apps.Items) == 0 {
		return nil, nil
	}

	createdDefs := make(map[string]bool)
	for key, defNames := range addonApp.GetAnnotations() {
		merge2DefMap(key, defNames, createdDefs)
	}
	crates := crateComponentsOf(&addonApp)
	for _, crateName := range sortedKeys(crates) {
		defs, err := crateDefinitions(ctx, k8sClient, client.MatchingLabels{velatypes.LabelDefinitionCrate: crateName})
		if err != nil {
			return nil, err
		}
		for _, d := range defs {
			if key := addonDefKey(d.GetKind(), d.GetName()); key != "" {
				createdDefs[key] = true
			}
		}
	}

	deprecated, err := deprecatedDefinitionsShippedBy(ctx, k8sClient, addonApp.Name)
	if err != nil {
		return nil, err
	}

	if len(createdDefs) == 0 && len(deprecated) == 0 {
		if err := findLegacyAddonDefs(ctx, k8sClient, name, addonApp.GetLabels()[oam.LabelAddonRegistry], config, createdDefs); err != nil {
			return nil, err
		}
	}
	for _, ref := range deprecated {
		if key := addonDefKey(ref.Kind, ref.Name); key != "" {
			createdDefs[key] = true
		}
	}

	resolver := newDefinitionResolver(k8sClient)
	var res []v1beta1.Application
	for i := range apps.Items {
		app := &apps.Items[i]
		if isAddonOwnApp(app, &addonApp, crates) {
			continue
		}
		for _, ref := range definitionReferences(app) {
			installed, err := resolver.name(ctx, app.Namespace, ref)
			if err != nil {
				return nil, err
			}
			if installed == "" {
				installed = velacache.BaseTypeName(ref.typ)
			}
			if createdDefs[addonDefKey(ref.kind, installed)] {
				res = append(res, *app)
				break
			}
		}

	}
	return res, nil
}

// isAddonOwnApp reports whether app is the addon's own Application or one of
// the crate Applications it installs, which use the addon's definitions
// without being users of the addon.
func isAddonOwnApp(app, addonApp *v1beta1.Application, crates map[string]string) bool {
	if app.Namespace == addonApp.Namespace && app.Name == addonApp.Name {
		return true
	}
	_, ok := crates[app.Labels[velatypes.LabelDefinitionCrate]]
	return ok && app.Namespace == velatypes.DefaultKubeVelaNS
}

// addonDefKey is how the definitions an addon installed are keyed for
// checkAddonHasBeenUsed; empty for a kind an addon does not install.
func addonDefKey(kind, name string) string {
	k, ok := addonDefKindOf(kind)
	if !ok {
		return ""
	}
	return fmt.Sprintf(defKeytemplate, k.mapKey, name)
}

// merge2DefMap will parse annotation in addon's app to 'created x-definition'. Then stroe them in defMap
func merge2DefMap(defType string, defNames string, defMap map[string]bool) {
	var mapKey string
	for _, k := range addonDefKinds {
		if k.annotation == defType {
			mapKey = k.mapKey
		}
	}
	if mapKey == "" {
		return
	}
	for _, defName := range strings.Split(defNames, ",") {
		defMap[fmt.Sprintf(defKeytemplate, mapKey, defName)] = true
	}
}

// for old addon's app no 'created x-definitions' annotation, fetch the definitions from alive addon registry. Put them in defMap
func findLegacyAddonDefs(ctx context.Context, k8sClient client.Client, addonName string, registryName string, config *rest.Config, defs map[string]bool) error {
	// if the addon enable by local we cannot fetch the source definitions yet, so skip the check
	if registryName == "local" {
		return nil
	}

	registryDS := NewRegistryDataStore(k8sClient)
	registries, err := registryDS.ListRegistries(ctx)
	if err != nil {
		return err
	}
	var defObjects []*unstructured.Unstructured
	for i, registry := range registries {
		if registry.Name == registryName {
			var uiData *UIData
			// Chart-backed registries have no AsyncReader. Sending one down the
			// reader path fails with "registry don't have enough info to build a
			// reader", which would block disabling an addon installed from it.
			if !IsVersionRegistry(registry) {
				installer := NewAddonInstaller(ctx, k8sClient, nil, nil, config, &registries[i], nil, nil, nil)
				metas, err := installer.getAddonMeta()
				if err != nil {
					return err
				}
				meta := metas[addonName]
				// only fetch definition files from registry.
				uiData, err = GetUIData(&registry, &meta, UnInstallOptions)
				if err != nil {
					return errors.Wrapf(err, "cannot fetch addon difinition files from registry")
				}
			} else {
				versionedRegistry, err := ToVersionedRegistry(registry)
				if err != nil {
					return errors.Wrapf(err, "cannot read addon registry")
				}
				uiData, err = versionedRegistry.GetAddonUIData(ctx, addonName, "")
				if err != nil {
					return errors.Wrapf(err, "cannot fetch addon difinition files from registry")
				}
			}

			for _, defYaml := range uiData.Definitions {
				def, err := renderObject(defYaml)
				if err != nil {
					// don't let one error defined definition block whole disable process
					continue
				}
				defObjects = append(defObjects, def)
			}
			for _, cueDef := range uiData.CUEDefinitions {
				def := definition.Definition{Unstructured: unstructured.Unstructured{}}
				err := def.FromCUEString(cueDef.Data, config)
				if err != nil {
					// don't let one error defined cue definition block whole disable process
					continue
				}
				defObjects = append(defObjects, &def.Unstructured)
			}
		}
	}
	addonDefsFromObjects(defObjects, defs)
	return nil
}

// addonDefsFromObjects records each rendered definition in defs under the key
// the in-use check matches an Application's types against.
func addonDefsFromObjects(defObjects []*unstructured.Unstructured, defs map[string]bool) {
	for _, defObject := range defObjects {
		if k, ok := addonDefKindOf(defObject.GetObjectKind().GroupVersionKind().Kind); ok {
			defs[fmt.Sprintf(defKeytemplate, k.mapKey, defObject.GetName())] = true
		}
	}
}

func appsDependsOnAddonErrInfo(apps []v1beta1.Application) string {
	var appsNamespaceNameList []string
	i := 0
	for _, app := range apps {
		appsNamespaceNameList = append(appsNamespaceNameList, app.Namespace+"/"+app.Name)
		i++
		if i > 2 && len(apps) > i {
			appsNamespaceNameList = append(appsNamespaceNameList, fmt.Sprintf("and other %d more", len(apps)-i))
			break
		}
	}
	return fmt.Sprintf("this addon is being used by: %s applications. Please delete all of them before removing.", strings.Join(appsNamespaceNameList, ", "))
}

// addonDependent is an enabled addon whose recorded plan depends on another,
// with the scenarios that dependency applies under.
type addonDependent struct {
	name      string
	scenarios []string
	deleting  bool
}

// addonDependents lists the other addons whose recorded plan depends on
// name, including those still being deleted. Only a plan records an addon's
// dependencies, so an addon without metadata.cue never counts.
func addonDependents(ctx context.Context, cli client.Client, name string) ([]addonDependent, error) {
	apps := v1beta1.ApplicationList{}
	if err := cli.List(ctx, &apps, client.InNamespace(velatypes.DefaultKubeVelaNS), client.HasLabels{oam.LabelAddonName}); err != nil {
		return nil, fmt.Errorf("list the enabled addons: %w", err)
	}
	var out []addonDependent
	for i := range apps.Items {
		app := &apps.Items[i]
		other := app.Labels[oam.LabelAddonName]
		if other == name {
			continue
		}
		plan, err := ReadPlan(app)
		if err != nil {
			return nil, err
		}
		if plan == nil {
			continue
		}
		for _, d := range plan.Dependencies {
			if d.Name != name {
				continue
			}
			var held []string
			for _, s := range d.Scenarios {
				if plan.Scenarios[s] {
					held = append(held, s)
				}
			}
			if len(d.Scenarios) > 0 && len(held) == 0 {
				continue
			}
			out = append(out, addonDependent{name: other, scenarios: held, deleting: app.DeletionTimestamp != nil})
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

func addonDependentsErrInfo(name string, dependents []addonDependent) string {
	lines := make([]string, 0, len(dependents))
	for _, d := range dependents {
		on := name
		switch len(d.scenarios) {
		case 0:
		case 1:
			on += fmt.Sprintf(" (scenario %s)", d.scenarios[0])
		default:
			on += fmt.Sprintf(" (scenarios %s)", strings.Join(d.scenarios, ", "))
		}
		if d.deleting {
			lines = append(lines, fmt.Sprintf("addon %s depends on %s and is still being deleted; wait for it to go, or use --force", d.name, on))
			continue
		}
		lines = append(lines, fmt.Sprintf("addon %s depends on %s; disable %s first, or use --force", d.name, on, d.name))
	}
	return strings.Join(lines, "\n")
}

// IsLocalRegistry reports whether r is the directory pseudo-registry used when
// an addon is enabled from a folder. The name "local" alone is not enough: a
// Helm, Git, OSS, Gitee or Gitlab registry may be registered under that name.
func IsLocalRegistry(r Registry) bool {
	return r.Name == LocalAddonRegistryName &&
		r.Helm == nil && r.Git == nil && r.OSS == nil && r.Gitee == nil && r.Gitlab == nil
}

// IsVersionRegistry check the repo source if support multi-version addon. Both
// an indexed HTTP Helm repository and an OCI registry are Helm sources; the URL
// scheme decides which transport reads it.
func IsVersionRegistry(r Registry) bool {
	return r.Helm != nil
}

// InstallOption define additional option for installation
type InstallOption func(installer *Installer)

// SkipValidateVersion means skip validating system version
func SkipValidateVersion(installer *Installer) {
	installer.skipVersionValidate = true
}

// SkipSystemVersion skips validating metadata.yaml's system requirements
// only; the requirements metadata.cue makes are still checked.
func SkipSystemVersion(installer *Installer) {
	installer.skipSystemVersion = true
}

// AcknowledgeBreaking accepts crossing the named breaking upgrade
// boundaries of the addon's upgrade rules.
func AcknowledgeBreaking(names ...string) InstallOption {
	return func(installer *Installer) {
		installer.acknowledged = append(installer.acknowledged, names...)
	}
}

// DependencySource is a dependency about to be installed from a registry
// other than its addon's own.
type DependencySource struct {
	Addon       string
	Dependency  string
	Version     string
	Registry    string
	OwnRegistry string
	// AlsoIn names the other registries that have a matching version.
	AlsoIn []string
	// OwnRegistryUnread is why the own registry could not be asked whether it
	// has the dependency; empty when it answered that it does not.
	OwnRegistryUnread string
}

// DependencySourceConfirmer is asked before a dependency is installed from a
// registry other than its addon's own; false stops the install.
type DependencySourceConfirmer func(DependencySource) (bool, error)

// ConfirmDependencySource sets the confirmer for dependencies from other
// registries. Without one they are installed, as before.
func ConfirmDependencySource(confirm DependencySourceConfirmer) InstallOption {
	return func(installer *Installer) {
		installer.confirmDependencySource = confirm
	}
}

// DryRunAddon means only generate yaml for addon instead of installing it
func DryRunAddon(installer *Installer) {
	installer.dryRun = true
}

// OverrideDefinitions means override definitions within this addon if some of them already exist
func OverrideDefinitions(installer *Installer) {
	installer.overrideDefs = true
}

// AllowGoDefOverride is a marker option indicating that Go definitions can override CUE definitions
// within the same addon. This is used when enabling local addons that have both definitions/ and godef/ folders.
type AllowGoDefOverride struct{}

// OverrideGoDefConflicts allows Go definitions to override CUE definitions when conflicts are detected
// within the same addon. Use this when you have intentionally defined the same definition in both
// definitions/ (CUE) and godef/ (Go) folders.
func OverrideGoDefConflicts() AllowGoDefOverride {
	return AllowGoDefOverride{}
}

// IsAddonDir validates an addon directory.
// It checks required files like metadata.yaml and template.yaml
func IsAddonDir(dirName string) (bool, error) {
	if fi, err := os.Stat(dirName); err != nil {
		return false, err
	} else if !fi.IsDir() {
		return false, errors.Errorf("%q is not a directory", dirName)
	}

	// Load metadata.yaml
	metadataYaml := filepath.Join(dirName, MetadataFileName)
	if _, err := os.Stat(metadataYaml); os.IsNotExist(err) {
		return false, errors.Errorf("no %s exists in directory %q", MetadataFileName, dirName)
	}
	metadataYamlContent, err := os.ReadFile(filepath.Clean(metadataYaml))
	if err != nil {
		return false, errors.Errorf("cannot read %s in directory %q", MetadataFileName, dirName)
	}

	// Check metadata.yaml contents
	metadataContent := new(Meta)
	if err := yaml.Unmarshal(metadataYamlContent, &metadataContent); err != nil {
		return false, err
	}
	if metadataContent == nil {
		return false, errors.Errorf("metadata (%s) missing", MetadataFileName)
	}
	if metadataContent.Name == "" {
		return false, errors.Errorf("addon name is empty")
	}
	if metadataContent.Version == "" {
		return false, errors.Errorf("addon version is empty")
	}

	// Load template.yaml/cue
	var errYAML error
	var errCUE error
	templateYAML := filepath.Join(dirName, TemplateFileName)
	templateCUE := filepath.Join(dirName, AppTemplateCueFileName)
	_, errYAML = os.Stat(templateYAML)
	_, errCUE = os.Stat(templateCUE)
	if os.IsNotExist(errYAML) && os.IsNotExist(errCUE) {
		return false, fmt.Errorf("no %s or %s exists in directory %q", TemplateFileName, AppTemplateCueFileName, dirName)
	}
	if errYAML != nil && errCUE != nil {
		return false, errors.Errorf("cannot stat %s or %s", TemplateFileName, AppTemplateCueFileName)
	}

	// template.cue have higher priority
	if errCUE == nil {
		templateContent, err := os.ReadFile(filepath.Clean(templateCUE))
		if err != nil {
			return false, fmt.Errorf("cannot read %s: %w", AppTemplateCueFileName, err)
		}
		// Just look for `output` field is enough.
		// No need to load the whole addon package to render the Application.
		if !strings.Contains(string(templateContent), renderOutputCuePath) {
			return false, fmt.Errorf("no %s field in %s", renderOutputCuePath, AppTemplateCueFileName)
		}
		return true, nil
	}

	// then check template.yaml
	templateYamlContent, err := os.ReadFile(filepath.Clean(templateYAML))
	if err != nil {
		return false, errors.Errorf("cannot read %s in directory %q", TemplateFileName, dirName)
	}
	// Check template.yaml contents
	template := new(v1beta1.Application)
	if err := yaml.Unmarshal(templateYamlContent, &template); err != nil {
		return false, err
	}
	if template == nil {
		return false, errors.Errorf("template (%s) missing", TemplateFileName)
	}

	return true, nil
}

// MakeChartCompatible makes an addon directory compatible with Helm Charts.
// It essentially creates a Chart.yaml file in it (if it doesn't already have one).
// If overwrite is true, a Chart.yaml will always be created.
func MakeChartCompatible(addonDir string, overwrite bool) error {
	// Check if it is an addon dir
	isAddonDir, err := IsAddonDir(addonDir)
	if !isAddonDir {
		return fmt.Errorf("%s is not an addon dir: %w", addonDir, err)
	}

	// Check if the addon dir has valid Chart.yaml in it.
	// No need to handle error here.
	// If it doesn't contain a valid Chart.yaml (thus errors), we will create it later.
	isChartDir, _ := chartutil.IsChartDir(addonDir)

	// Only when it is already a Helm Chart, and we don't want to overwrite Chart.yaml,
	// we do nothing.
	if isChartDir && !overwrite {
		return nil
	}

	// Creating Chart.yaml.
	chartMeta, err := generateChartMetadata(addonDir)
	if err != nil {
		return err
	}

	err = chartutil.SaveChartfile(filepath.Join(addonDir, chartutil.ChartfileName), chartMeta)
	if err != nil {
		return err
	}

	return nil
}

// addonChart loads an addon as a Helm chart without writing to it: a packaged
// chart is loaded as it is, and a directory is loaded from a copy without its
// tests, each inline DefKit crate compiled to CUE, with a Chart.yaml generated
// from its metadata.yaml unless keepChartMetadata is set and it already has a
// valid one.
func addonChart(name string, keepChartMetadata bool) (*chart.Chart, error) {
	if info, err := os.Stat(name); err != nil || !info.IsDir() {
		return loader.Load(name)
	}
	if isAddonDir, err := IsAddonDir(name); !isAddonDir {
		return nil, fmt.Errorf("%s is not an addon dir: %w", name, err)
	}
	var chartMeta *chart.Metadata
	if isChartDir, _ := chartutil.IsChartDir(name); !isChartDir || !keepChartMetadata {
		var err error
		if chartMeta, err = generateChartMetadata(name); err != nil {
			return nil, err
		}
	}
	tmp, err := os.MkdirTemp("", "vela-addon-chart-")
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = os.RemoveAll(tmp)
	}()
	dir := filepath.Join(tmp, filepath.Base(filepath.Clean(name)))
	if err := copyAddonTree(name, dir); err != nil {
		return nil, fmt.Errorf("copy the addon in %s: %w", name, err)
	}
	if err := compileInlineDefKitCrates(context.Background(), name, dir); err != nil {
		return nil, fmt.Errorf("addon %s: %w", name, err)
	}
	if chartMeta != nil {
		if err := chartutil.SaveChartfile(filepath.Join(dir, chartutil.ChartfileName), chartMeta); err != nil {
			return nil, err
		}
	}
	return loader.LoadDir(dir)
}

// compileInlineDefKitCrates replaces each inline DefKit crate of the addon
// copied from src to dst with its compiled CUE crate, since vela-core builds
// no Go.
func compileInlineDefKitCrates(ctx context.Context, src, dst string) error {
	entries, err := os.ReadDir(filepath.Join(src, CratesDirName))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		crateDir := filepath.Join(src, CratesDirName, e.Name())
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(crateDir, "_crate.cue")); err != nil {
			continue
		}
		h, err := pkgcrate.ReadHeader(os.DirFS(crateDir))
		if err != nil {
			return fmt.Errorf("inline crate %s: %w", e.Name(), err)
		}
		if h.Type != pkgcrate.TypeDefKit {
			continue
		}
		built, _, cleanup, err := defkitcrate.BuildTemp(ctx, crateDir)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, CratesDirName, e.Name())
		err = os.RemoveAll(target)
		if err == nil {
			err = copyAddonTree(built, target)
		}
		cleanup()
		if err != nil {
			return fmt.Errorf("inline crate %s: %w", e.Name(), err)
		}
	}
	return nil
}

// copyAddonTree copies the addon at src into dst, leaving out the tests of
// the addon and of each inline crate, which vela def test runs from the
// source.
func copyAddonTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if isAddonTestPath(rel, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o750)
		case !d.Type().IsRegular():
			return fmt.Errorf("%s is not a regular file", rel)
		}
		data, err := os.ReadFile(filepath.Clean(p))
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
}

// isAddonTestPath reports whether rel, relative to an addon's root, is test
// content of the addon or of one of its inline crates.
func isAddonTestPath(rel string, isDir bool) bool {
	if utils.IsCUETestPath(rel, isDir) {
		return true
	}
	parts := strings.SplitN(filepath.ToSlash(rel), "/", 3)
	return len(parts) == 3 && parts[0] == CratesDirName && utils.IsCUETestPath(parts[2], isDir)
}

// generateChartMetadata generates a Chart.yaml file (chart.Metadata) from an addon metadata file (metadata.yaml).
// It is mostly used to package an addon into a Helm Chart.
func generateChartMetadata(addonDirPath string) (*chart.Metadata, error) {
	// Load addon metadata.yaml
	meta := &Meta{}
	metaData, err := os.ReadFile(filepath.Clean(filepath.Join(addonDirPath, MetadataFileName)))
	if err != nil {
		return nil, err
	}

	err = yaml.Unmarshal(metaData, meta)
	if err != nil {
		return nil, err
	}

	// Generate Chart.yaml from metadata.yaml
	chartMeta := &chart.Metadata{
		Name:        meta.Name,
		Description: meta.Description,
		// Define Vela addon's type to be library in order to prevent installation of a common chart.
		// Please refer to https://helm.sh/docs/topics/library_charts/
		Type:       "library",
		Version:    meta.Version,
		AppVersion: meta.Version,
		APIVersion: chart.APIVersionV2,
		Icon:       meta.Icon,
		Home:       meta.URL,
		Keywords:   meta.Tags,
	}
	annotation := generateAnnotation(meta)
	if len(annotation) != 0 {
		chartMeta.Annotations = annotation
	}
	return chartMeta, nil
}

// generateAnnotation generate addon annotation info for chart.yaml, will recorded in index.yaml in helm repo
func generateAnnotation(meta *Meta) map[string]string {
	res := map[string]string{}
	if meta.SystemRequirements != nil {
		if len(meta.SystemRequirements.VelaVersion) != 0 {
			res[velaSystemRequirement] = meta.SystemRequirements.VelaVersion
		}
		if len(meta.SystemRequirements.KubernetesVersion) != 0 {
			res[kubernetesSystemRequirement] = meta.SystemRequirements.KubernetesVersion
		}
		if len(meta.SystemRequirements.FeatureGates) != 0 {
			res[featureGatesSystemRequirement] = strings.Join(meta.SystemRequirements.FeatureGates, ",")
		}
	}
	res[addonSystemRequirement] = meta.Name
	return res
}

func checkConflictDefs(ctx context.Context, k8sClient client.Client, defs []*unstructured.Unstructured, appName string) (map[string]string, error) {
	res := map[string]string{}
	for _, def := range defs {
		checkDef := def.DeepCopy()
		err := k8sClient.Get(ctx, client.ObjectKeyFromObject(checkDef), checkDef)
		if err == nil {
			owner := metav1.GetControllerOf(checkDef)
			if owner == nil && checkDef.GetLabels()[oam.LabelAddonPending] == appName {
				// Left pending by an earlier attempt to enable this addon.
				continue
			}
			if owner == nil || owner.Kind != v1beta1.ApplicationKind {
				res[checkDef.GetName()] = fmt.Sprintf("definition: %s already exist and not belong to any addon \n", checkDef.GetName())
				continue
			}
			if owner.Name != appName {
				// if addon not belong to an addon or addon name is another one, we should put them in result
				addonName := addon.AppName2Addon(owner.Name)
				// If owner.Name isn't an addon app name, show the owner's name directly as the addon name
				if addonName == "" {
					addonName = owner.Name
				}
				res[checkDef.GetName()] = fmt.Sprintf("definition: %s in this addon already exist in %s \n", checkDef.GetName(), addonName)
			}
		}
		if err != nil && !errors2.IsNotFound(err) {
			return nil, errors.Wrapf(err, "check definition %s", checkDef.GetName())
		}
	}
	return res, nil
}

func produceDefConflictError(conflictDefs map[string]string) error {
	if len(conflictDefs) == 0 {
		return nil
	}
	var errorInfo string
	for _, s := range conflictDefs {
		errorInfo += s
	}
	errorInfo += "if you want override them, please use argument '--override-definitions' to enable \n"
	return errors.New(errorInfo)
}

// checkBondComponentExist will check the ready-to-apply object(def or auxiliary outputs) whether bind to a component
// if the target component not exist, return false.
func checkBondComponentExist(u unstructured.Unstructured, app v1beta1.Application) bool {
	var comp string
	var existKey bool
	comp, existKey = u.GetAnnotations()[oam.AnnotationAddonDefinitionBondCompKey]
	if !existKey {
		// this is compatibility logic for deprecated annotation
		comp, existKey = u.GetAnnotations()[oam.AnnotationIgnoreWithoutCompKey]
		if !existKey {
			// if an object(def or auxiliary outputs ) binding no components return true
			return true
		}
	}
	for _, component := range app.Spec.Components {
		if component.Name == comp {
			// the bond component exists, return true
			return true
		}
	}
	return false
}

func validateAddonPackage(addonPkg *InstallPackage) error {
	if reflect.DeepEqual(addonPkg.Meta, Meta{}) {
		return fmt.Errorf("the addon package doesn't have `metadata.yaml`")
	}
	if addonPkg.Name == "" {
		return fmt.Errorf("`metadata.yaml` must define the name of addon")
	}
	if addonPkg.Version == "" {
		return fmt.Errorf("`metadata.yaml` must define the version of addon")
	}
	return nil
}

// FilterDependencyRegistries will return all registries besides the target registry itself
func FilterDependencyRegistries(i int, rs []Registry) []Registry {
	if i >= len(rs) {
		return rs
	}
	if i < 0 {
		return rs
	}
	ret := make([]Registry, len(rs)-1)
	copy(ret, rs[:i])
	copy(ret[i:], rs[i+1:])
	return ret
}

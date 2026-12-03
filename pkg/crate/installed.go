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

package crate

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1alpha1"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	velatypes "github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	pkgdef "github.com/oam-dev/kubevela/pkg/definition"
	"github.com/oam-dev/kubevela/pkg/oam"
	addonutil "github.com/oam-dev/kubevela/pkg/utils/addon"
)

// LineState is the state of one of a crate's lines. A line on a hub is
// installed, pending, deprecated, retired or off; a line in a crate source is
// on, off or conditional. Off matches a plan's lines entry of false.
type LineState string

const (
	// LineInstalled has definitions on the hub.
	LineInstalled LineState = "installed"
	// LinePending is recorded as installing and has no definitions yet.
	LinePending LineState = "pending"
	// LineDeprecated has only deprecated or retired definitions, at least one
	// of them deprecated.
	LineDeprecated LineState = "deprecated"
	// LineRetired has only retired definitions.
	LineRetired LineState = "retired"
	// LineOff does not install.
	LineOff LineState = "off"
	// LineOn is a source line that installs.
	LineOn LineState = "on"
	// LineConditional is a source line an expression decides, over the
	// installer's cluster and parameters.
	LineConditional LineState = "conditional"
)

// runtimePolicyName is the topology policy the render service gives an owned
// Application for the installer's placement.
const runtimePolicyName = "crate-runtime"

// OwnedApplicationName is the name of the Application the render service
// writes for a crate, in the system namespace.
func OwnedApplicationName(crateName string) string {
	return naming.OwnedApplicationName(crateName)
}

// InstalledCrate is a crate on a hub, read from its owned Application and the
// definitions stamped with its name. A crate whose definitions were applied
// without an owned Application has no version, registry or installer.
type InstalledCrate struct {
	Name string `json:"name"`
	// Version is the exact version installed.
	Version string `json:"version,omitempty"`
	// Registry is the crate registry it was read from.
	Registry string `json:"registry,omitempty"`
	// Range is the range Version was resolved from, empty for an exact one.
	Range string `json:"range,omitempty"`
	// Revision is the registry revision it was read at: an OCI tag and
	// digest, or a git commit.
	Revision string `json:"revision,omitempty"`
	// Placement is where the crate's runtime objects go. Nil keeps them on
	// the hub; definitions always stay there.
	Placement *v1alpha1.Placement `json:"placement,omitempty"`
	// InstalledBy is the Application that applies the owned Application.
	InstalledBy *Installer `json:"installedBy,omitempty"`
	// Lines are every line the hub records or holds definitions of, by
	// apiVersion.
	Lines []InstalledLine `json:"lines"`
}

// Installer is the Application that installs a crate, and the addon when
// that Application is an addon's.
type Installer struct {
	Application string `json:"application"`
	Namespace   string `json:"namespace"`
	Addon       string `json:"addon,omitempty"`
}

// InstalledLine is one line of an installed crate.
type InstalledLine struct {
	APIVersion string    `json:"apiVersion"`
	State      LineState `json:"state"`
	// Source is the module the line's definitions were read from.
	Source      *Source               `json:"source,omitempty"`
	Definitions []InstalledDefinition `json:"definitions,omitempty"`
}

// InstalledDefinition is one definition an installed crate's line holds.
type InstalledDefinition struct {
	// Name is the crate/line/name an Application uses.
	Name       string `json:"name"`
	ObjectName string `json:"objectName"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitempty"`
	Deprecated bool   `json:"deprecated,omitempty"`
	// DeprecatedBy is what deprecated it, addon:<addon>@<version> or
	// crate:<crate>@<version>.
	DeprecatedBy string `json:"deprecatedBy,omitempty"`
	// Permitted admits a new use while it is deprecated.
	Permitted bool `json:"permitted,omitempty"`
	Retired   bool `json:"retired,omitempty"`
}

// Lifecycle is the definition's lifecycle as oam.LifecycleOf reads it.
func (d InstalledDefinition) Lifecycle() oam.DefinitionLifecycle {
	return oam.DefinitionLifecycle{Deprecated: d.Deprecated, Permitted: d.Permitted, Retired: d.Retired, By: d.DeprecatedBy}
}

// ActiveLines are the apiVersions of the lines that are not off, in order.
func (c *InstalledCrate) ActiveLines() []string {
	var out []string
	for _, l := range c.Lines {
		if l.State != LineOff {
			out = append(out, l.APIVersion)
		}
	}
	return out
}

// DefinitionCount is how many definitions the crate's lines hold.
func (c *InstalledCrate) DefinitionCount() int {
	n := 0
	for _, l := range c.Lines {
		n += len(l.Definitions)
	}
	return n
}

// NotInstalledError is returned for a crate the hub holds nothing of.
type NotInstalledError struct {
	Name string
}

func (e *NotInstalledError) Error() string {
	return fmt.Sprintf("crate %s is not installed", e.Name)
}

// GetInstalled reads one crate from the hub cli reads.
func GetInstalled(ctx context.Context, cli client.Client, name string) (*InstalledCrate, error) {
	crates, err := ListInstalled(ctx, cli)
	if err != nil {
		return nil, err
	}
	for i := range crates {
		if crates[i].Name == name {
			return &crates[i], nil
		}
	}
	return nil, &NotInstalledError{Name: name}
}

// ListInstalled reads every crate on the hub cli reads, by name: owned
// Applications in the system namespace, and crate-stamped definitions in
// every namespace, counted for a crate with an owned Application only when
// it applied them in a line it records. A record on an owned Application
// that does not parse is read as absent.
func ListInstalled(ctx context.Context, cli client.Client) ([]InstalledCrate, error) {
	crates := map[string]*installedCrate{}
	get := func(name string) *installedCrate {
		if crates[name] == nil {
			crates[name] = &installedCrate{InstalledCrate: InstalledCrate{Name: name}, lines: map[string]*installedLine{}}
		}
		return crates[name]
	}
	apps := &v1beta1.ApplicationList{}
	if err := cli.List(ctx, apps, client.InNamespace(velatypes.DefaultKubeVelaNS), client.HasLabels{velatypes.LabelDefinitionCrate}); err != nil {
		return nil, fmt.Errorf("list crate Applications: %w", err)
	}
	for i := range apps.Items {
		app := &apps.Items[i]
		name := app.Labels[velatypes.LabelDefinitionCrate]
		if app.Name != OwnedApplicationName(name) {
			continue
		}
		get(name).readOwnedApp(app)
		get(name).owned = true
	}
	defs, err := pkgdef.SearchDefinition(cli, "", "", func(obj unstructured.Unstructured) bool {
		return obj.GetLabels()[velatypes.LabelDefinitionCrate] != "" && obj.GetLabels()[velatypes.LabelDefinitionCrateAPIVersion] != ""
	})
	if err != nil {
		return nil, err
	}
	for i := range defs {
		d := &defs[i]
		name, v := d.GetLabels()[velatypes.LabelDefinitionCrate], d.GetLabels()[velatypes.LabelDefinitionCrateAPIVersion]
		if c := crates[name]; c != nil && c.owned && !c.applied(d, v) {
			continue
		}
		l := get(name).line(v)
		l.definitions = append(l.definitions, installedDefinition(d))
	}

	names := make([]string, 0, len(crates))
	for name := range crates {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]InstalledCrate, 0, len(names))
	for _, name := range names {
		out = append(out, crates[name].build())
	}
	return out, nil
}

// SourceLineState is a source line's state: off when the crate or the line
// is a literal false, conditional when an expression decides either, and on
// otherwise.
func SourceLineState(c *Crate, l Line) LineState {
	switch {
	case c.Disabled || (!l.Enabled && l.Condition == nil):
		return LineOff
	case l.Condition != nil || c.Condition != nil:
		return LineConditional
	}
	return LineOn
}

// installedCrate collects one crate's records before its lines are built.
type installedCrate struct {
	InstalledCrate
	lines map[string]*installedLine
	// owned is whether the crate has an owned Application.
	owned bool
	// recordsLines is whether its owned Application records its lines.
	recordsLines bool
}

type installedLine struct {
	// recorded is whether the owned Application records the line as
	// installing, nil when it records nothing for the line.
	recorded    *bool
	source      *Source
	definitions []InstalledDefinition
}

// applied reports a definition of a crate with an owned Application that
// the Application applied, in a line it records: the crate stamp alone is
// anyone's to write.
func (c *installedCrate) applied(d *unstructured.Unstructured, line string) bool {
	labels := d.GetLabels()
	if labels[oam.LabelAppName] != OwnedApplicationName(c.Name) || labels[oam.LabelAppNamespace] != velatypes.DefaultKubeVelaNS {
		return false
	}
	// Deprecated: a crate Application written by 1.12.0-alpha.3 records no
	// lines, so only who applied the definition is checked; removed in v1.13.
	if !c.recordsLines {
		return true
	}
	l := c.lines[line]
	return l != nil && l.recorded != nil
}

func (c *installedCrate) line(v string) *installedLine {
	if c.lines[v] == nil {
		c.lines[v] = &installedLine{}
	}
	return c.lines[v]
}

// RecordedVersion is the crate version an owned Application records it
// installed, read from the 1.12.0-alpha.3 annotation when only that is set.
func RecordedVersion(annotations map[string]string) string {
	if v := annotations[velatypes.AnnoCrateVersion]; v != "" {
		return v
	}
	// Deprecated: alpha.3's spelling, read for 1.12 only, removed in v1.13.
	return annotations[velatypes.AnnoDefinitionCrateVersion]
}

func (c *installedCrate) readOwnedApp(app *v1beta1.Application) {
	annotations := app.Annotations
	c.Version = RecordedVersion(annotations)
	var origin Source
	if json.Unmarshal([]byte(annotations[velatypes.AnnoCrateOrigin]), &origin) == nil {
		c.Registry, c.Range, c.Revision = origin.Registry, origin.Range, origin.Revision
	}
	_, c.recordsLines = annotations[velatypes.AnnoCrateLines]
	var lines map[string]bool
	if json.Unmarshal([]byte(annotations[velatypes.AnnoCrateLines]), &lines) == nil {
		for v, on := range lines {
			c.line(v).recorded = &on
		}
	}
	var sources map[string]Source
	if json.Unmarshal([]byte(annotations[velatypes.AnnoCrateLineSources]), &sources) == nil {
		for v, src := range sources {
			c.line(v).source = &src
		}
	}
	if owner := app.Labels[oam.LabelAppName]; owner != "" {
		in := &Installer{Application: owner, Namespace: app.Labels[oam.LabelAppNamespace]}
		if in.Namespace == velatypes.DefaultKubeVelaNS {
			in.Addon = addonutil.AppName2Addon(owner)
		}
		c.InstalledBy = in
	}
	for _, p := range app.Spec.Policies {
		if p.Name != runtimePolicyName || p.Type != v1alpha1.TopologyPolicyType || p.Properties == nil {
			continue
		}
		place := &v1alpha1.Placement{}
		if json.Unmarshal(p.Properties.Raw, place) == nil {
			c.Placement = place
		}
	}
}

func (c *installedCrate) build() InstalledCrate {
	out := c.InstalledCrate
	versions := make([]string, 0, len(c.lines))
	for v := range c.lines {
		versions = append(versions, v)
	}
	sort.Strings(versions)
	out.Lines = make([]InstalledLine, 0, len(versions))
	for _, v := range versions {
		l := c.lines[v]
		sort.Slice(l.definitions, func(i, j int) bool { return l.definitions[i].Name < l.definitions[j].Name })
		out.Lines = append(out.Lines, InstalledLine{APIVersion: v, State: l.state(), Source: l.source, Definitions: l.definitions})
	}
	return out
}

// state is installed, deprecated or retired from the line's definitions;
// pending when it is recorded as installing and has none yet; off otherwise.
func (l *installedLine) state() LineState {
	if len(l.definitions) == 0 {
		if l.recorded != nil && *l.recorded {
			return LinePending
		}
		return LineOff
	}
	deprecated, retired := 0, 0
	for _, d := range l.definitions {
		if d.Retired {
			retired++
		} else if d.Deprecated {
			deprecated++
		}
	}
	switch {
	case retired == len(l.definitions):
		return LineRetired
	case retired+deprecated == len(l.definitions):
		return LineDeprecated
	}
	return LineInstalled
}

func installedDefinition(d *unstructured.Unstructured) InstalledDefinition {
	name, ok := pkgdef.CrateReference(d)
	if !ok {
		name = d.GetName()
	}
	lc := oam.LifecycleOf(d.GetLabels(), d.GetAnnotations())
	return InstalledDefinition{
		Name:         name,
		ObjectName:   d.GetName(),
		Kind:         d.GetKind(),
		Namespace:    d.GetNamespace(),
		Deprecated:   lc.Deprecated,
		DeprecatedBy: lc.By,
		Permitted:    lc.Permitted,
		Retired:      lc.Retired,
	}
}

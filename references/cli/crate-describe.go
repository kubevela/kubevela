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

package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/defkitcrate"
	"github.com/oam-dev/kubevela/pkg/crate/naming"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

// crateDescribeOptions holds one run of vela crate describe. crate is an
// installed crate's name or a crate directory.
type crateDescribeOptions struct {
	crate string
}

// NewCrateDescribeCommand returns the vela crate describe command.
func NewCrateDescribeCommand(c common.Args, ioStreams cmdutil.IOStreams) *cobra.Command {
	o := &crateDescribeOptions{}
	cmd := &cobra.Command{
		Use:   "describe <crate | dir>",
		Short: "Show a crate's lines and definitions.",
		Long:  "Show an installed crate's version, registry, lines and the definitions each line installed, by the <crate>/<line>/<name> an Application uses, with their lifecycle. Given a crate directory, show what it declares instead: each line's state, module and requirements, and its definitions.",
		Example: `  Describe an installed crate:
	vela crate describe s3

  Describe a crate from its source:
	vela crate describe ./crates/s3`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			o.crate = args[0]
			return o.run(cmd.Context(), c.GetClient, cmd.OutOrStdout())
		},
	}
	cmd.SetOut(ioStreams.Out)
	return cmd
}

// run describes a crate directory without a cluster, or an installed crate.
func (o *crateDescribeOptions) run(ctx context.Context, getClient func() (client.Client, error), out io.Writer) error {
	if isCrateDir(o.crate) {
		parsed, err := pkgcrate.ParseCrateDir(o.crate)
		if err != nil {
			return err
		}
		if parsed, err = pkgcrate.ResolveDefKit(ctx, parsed, defkitcrate.Local()); err != nil {
			return err
		}
		printLocalCrate(out, parsed)
		return nil
	}
	cli, err := getClient()
	if err != nil {
		return err
	}
	installed, err := pkgcrate.GetInstalled(ctx, cli, o.crate)
	if err != nil {
		return err
	}
	printInstalledCrate(out, installed)
	return nil
}

func printInstalledCrate(out io.Writer, c *pkgcrate.InstalledCrate) {
	fmt.Fprintf(out, "%s: installed", c.Name)
	if c.Version != "" {
		fmt.Fprintf(out, " (%s)", c.Version)
	}
	fmt.Fprintln(out)
	printField(out, "Registry", c.Registry)
	printField(out, "Range", c.Range)
	fmt.Fprintln(out)

	lines := newUITable()
	lines.AddRow("LINE", "STATE", "SOURCE")
	defs := newUITable()
	defs.AddRow("DEFINITION", "TYPE", "NAMESPACE", "LIFECYCLE")
	for _, l := range c.Lines {
		lines.AddRow(l.APIVersion, string(l.State), sourceRef(l.Source))
		for _, d := range l.Definitions {
			defs.AddRow(d.Name, d.Kind, d.Namespace, lifecycleText(d.Lifecycle()))
		}
	}
	fmt.Fprintln(out, lines.String())
	fmt.Fprintln(out)
	fmt.Fprintln(out, defs.String())
}

func printLocalCrate(out io.Writer, c *pkgcrate.Crate) {
	fmt.Fprintf(out, "%s: local (%s)\n", c.Name, c.Version)
	printField(out, "Type", c.Type)
	printField(out, "Requires", requirementsText(c.Requirements))
	fmt.Fprintln(out)

	lines := newUITable()
	lines.AddRow("LINE", "STATE", "SOURCE", "REQUIRES")
	defs := newUITable()
	defs.AddRow("DEFINITION", "TYPE", "LIFECYCLE")
	for _, v := range sortedLines(c.Lines) {
		l := c.Lines[v]
		lines.AddRow(v, string(pkgcrate.SourceLineState(c, l)), sourceRef(l.Source), requirementsText(l.Requirements))
		for _, d := range l.Definitions {
			u := unstructured.Unstructured{Object: d}
			defs.AddRow(naming.Reference(c.Name, v, u.GetName()), u.GetKind(), lifecycleOf(u))
		}
	}
	fmt.Fprintln(out, lines.String())
	fmt.Fprintln(out)
	fmt.Fprintln(out, defs.String())
}

func printField(out io.Writer, name, value string) {
	if value != "" {
		fmt.Fprintf(out, "%s: %s\n", name, value)
	}
}

func sourceRef(src *pkgcrate.Source) string {
	if src == nil {
		return ""
	}
	return src.Name + "@" + src.Version
}

// requirementsText is a system block on one line: vela, kubernetes and
// gates, each where set.
func requirementsText(r pkgcrate.Requirements) string {
	var parts []string
	if r.Vela != "" {
		parts = append(parts, "vela "+r.Vela)
	}
	if r.Kubernetes != "" {
		parts = append(parts, "kubernetes "+r.Kubernetes)
	}
	if len(r.FeatureGates) > 0 {
		parts = append(parts, "gates "+strings.Join(r.FeatureGates, ","))
	}
	return strings.Join(parts, ", ")
}

// isCrateDir reports whether p is a directory holding a _crate.cue.
func isCrateDir(p string) bool {
	if p == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(p, "_crate.cue"))
	return err == nil && !info.IsDir()
}

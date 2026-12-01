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
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"sigs.k8s.io/controller-runtime/pkg/client"

	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	cratesvc "github.com/oam-dev/kubevela/pkg/crate/service"
	"github.com/oam-dev/kubevela/pkg/utils"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

func sortedLines[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// crateListOptions holds one run of vela crate list. versions lists a
// crate's published versions; nil reads the cluster's crate registries.
type crateListOptions struct {
	showVersions bool
	versions     func(ctx context.Context, registry, name string) ([]string, error)
}

// NewCrateListCommand returns the vela crate list command.
func NewCrateListCommand(c common.Args, ioStreams cmdutil.IOStreams) *cobra.Command {
	o := &crateListOptions{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List installed crates.",
		Long:  "List the crates installed on the cluster: their version, the lines with definitions installed, the registry they came from and how many definitions they installed. With --show-versions, also list the versions published in the crate registries.",
		Example: `  List installed crates:
	vela crate list

  Include the versions published in the crate registries:
	vela crate list --show-versions`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cli, err := c.GetClient()
			if err != nil {
				return err
			}
			if o.showVersions && o.versions == nil {
				o.versions = cratesvc.NewService(pkgcrate.NewStore(cli)).ListVersions
			}
			return o.run(cmd.Context(), cli, cmd.OutOrStdout())
		},
	}
	cmd.Flags().BoolVar(&o.showVersions, "show-versions", false, "List the versions published in the crate registries.")
	cmd.SetOut(ioStreams.Out)
	return cmd
}

func (o *crateListOptions) run(ctx context.Context, cli client.Client, out io.Writer) error {
	crates, err := pkgcrate.ListInstalled(ctx, cli)
	if err != nil {
		return err
	}
	if len(crates) == 0 {
		fmt.Fprintln(out, "No crate found.")
		return nil
	}
	header := []interface{}{"NAME", "VERSION", "LINES", "REGISTRY", "DEFINITIONS"}
	if o.showVersions {
		header = append(header, "AVAILABLE-VERSIONS")
	}
	table := newUITable()
	table.AddRow(header...)
	var warnings []string
	for i := range crates {
		c := &crates[i]
		row := []interface{}{c.Name, c.Version, strings.Join(c.ActiveLines(), ","), c.Registry, strconv.Itoa(c.DefinitionCount())}
		if o.showVersions {
			// A crate applied from local files has no registry; the default
			// registry's crate of that name may be another one.
			available := "-"
			if c.Registry != "" {
				versions, err := o.versions(ctx, c.Registry, c.Name)
				if err != nil {
					warnings = append(warnings, utils.RedactURLUserinfo(fmt.Sprintf("crate %s: %v", c.Name, err)))
				}
				if len(versions) > 0 {
					available = genAvailableVersionInfo(versions, c.Version, 3)
				}
			}
			row = append(row, available)
		}
		table.AddRow(row...)
	}
	fmt.Fprintln(out, table.String())
	for _, w := range warnings {
		fmt.Fprintf(out, "Warning: %s\n", w)
	}
	return nil
}

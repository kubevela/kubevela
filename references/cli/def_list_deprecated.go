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
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/types"
	pkgdef "github.com/oam-dev/kubevela/pkg/definition"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/utils/common"
)

// NewDefinitionListDeprecatedCommand returns the vela def list-deprecated
// command.
func NewDefinitionListDeprecatedCommand(c common.Args) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list-deprecated",
		Short: "List deprecated and retired definitions.",
		Long: "List the definitions marked deprecated or retired, in every namespace unless one is given. " +
			"A crate-backed definition is named by the <crate>/<line>/<name> an Application uses. " +
			"DEPRECATED-BY is the addon or crate version that deprecated it. NEW-USES says whether a new Application may use it: " +
			"allowed (with a warning), opt-in (only with the definition named in the Application's " + oam.AnnotationAllowDeprecated + " annotation), or refused.",
		Example: "  vela def list-deprecated\n  vela def list-deprecated --type trait --namespace vela-system",
		Args:    cobra.NoArgs,
		Annotations: map[string]string{
			types.TagCommandType:  types.TypeDefManagement,
			types.TagCommandOrder: "3",
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			definitionType, err := cmd.Flags().GetString(FlagType)
			if err != nil {
				return err
			}
			namespace, err := cmd.Flags().GetString(Namespace)
			if err != nil {
				return err
			}
			k8sClient, err := c.GetClient()
			if err != nil {
				return err
			}
			return listDeprecatedDefinitions(k8sClient, definitionType, namespace, cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringP(FlagType, "t", "", "Specify which definition type to list. If empty, all types will be searched. Valid types: "+strings.Join(pkgdef.ValidDefinitionTypes(), ", "))
	cmd.Flags().StringP(Namespace, "n", "", "Specify which namespace to list. Defaults to every namespace.")
	return cmd
}

// listDeprecatedDefinitions prints the deprecated and retired definitions
// of a type in a namespace; empty means every type or namespace.
func listDeprecatedDefinitions(k8sClient client.Client, definitionType, namespace string, out io.Writer) error {
	definitions, err := pkgdef.SearchDefinition(k8sClient, definitionType, namespace, func(obj unstructured.Unstructured) bool {
		l := oam.LifecycleOf(obj.GetLabels(), obj.GetAnnotations())
		return l.Deprecated || l.Retired
	})
	if err != nil {
		return err
	}
	if len(definitions) == 0 {
		fmt.Fprintln(out, "No deprecated or retired definition found.")
		return nil
	}
	sort.Slice(definitions, func(i, j int) bool {
		a, b := definitionDisplayName(&definitions[i]), definitionDisplayName(&definitions[j])
		if a != b {
			return a < b
		}
		if a, b := definitions[i].GetNamespace(), definitions[j].GetNamespace(); a != b {
			return a < b
		}
		return definitions[i].GetKind() < definitions[j].GetKind()
	})
	table := newUITable()
	table.AddRow("NAME", "TYPE", "NAMESPACE", "STATE", "DEPRECATED-BY", "NEW-USES")
	for i := range definitions {
		d := &definitions[i]
		l := oam.LifecycleOf(d.GetLabels(), d.GetAnnotations())
		table.AddRow(definitionDisplayName(d), d.GetKind(), d.GetNamespace(), deprecationState(l), l.ByText(), newUses(l))
	}
	fmt.Fprintln(out, table.String())
	return nil
}

func deprecationState(l oam.DefinitionLifecycle) string {
	if l.Retired {
		return "retired"
	}
	return "deprecated"
}

// newUses is whether the admission webhook admits a new use of the
// definition.
func newUses(l oam.DefinitionLifecycle) string {
	switch {
	case l.Retired:
		return "refused"
	case l.Permitted:
		return "allowed"
	}
	return "opt-in"
}

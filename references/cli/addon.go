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

package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/fatih/color"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/gosuri/uitable"
	"github.com/pkg/errors"
	"github.com/spf13/cobra"
	"helm.sh/helm/v3/pkg/strvals"
	types2 "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kubevela/pkg/cue/cuex"

	common2 "github.com/oam-dev/kubevela/apis/core.oam.dev/common"
	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/oam"
	addonutil "github.com/oam-dev/kubevela/pkg/utils/addon"
	"github.com/oam-dev/kubevela/pkg/utils/apply"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

const (
	statusEnabled  = "enabled"
	statusDisabled = "disabled"
	statusSuspend  = "suspend"
)

var enabledAddonColor = color.New(color.Bold, color.FgGreen)

var (
	forceDisable        bool
	addonRegistry       string
	addonVersion        string
	addonClusters       string
	verboseStatus       bool
	skipValidate        bool
	overrideDefs        bool
	acknowledged        []string
	dryRun              bool
	yes2all             bool
	upgradeYes          bool
	addonNodeSelector   map[string]string
	addonSchedulingFile string
)

// NewAddonCommand create `addon` command
func NewAddonCommand(c common.Args, order string, ioStreams cmdutil.IOStreams) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "addon",
		Short: "Manage addons for extension.",
		Long:  "Manage addons for extension.",
		Annotations: map[string]string{
			types.TagCommandOrder: order,
			types.TagCommandType:  types.TypeApp,
		},
	}
	cmd.AddCommand(
		NewAddonListCommand(c),
		NewAddonEnableCommand(c, ioStreams),
		NewAddonDisableCommand(c, ioStreams),
		NewAddonStatusCommand(c, ioStreams),
		NewAddonRegistryCommand(c, ioStreams),
		NewAddonUpgradeCommand(c, ioStreams),
		NewAddonPackageCommand(c),
		NewAddonInitCommand(),
		NewAddonPushCommand(c, ioStreams),
		NewAddonPlanCommand(c),
	)
	return cmd
}

// NewAddonListCommand create addon list command
func NewAddonListCommand(c common.Args) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List addons",
		Long:    "List addons in KubeVela",
		Example: `  List addon by:
	vela addon ls
  List addons in a specific registry, useful to reveal addons with duplicated names:
    vela addon ls --registry <registry-name>
`,
		RunE: func(cmd *cobra.Command, args []string) error {
			k8sClient, err := c.GetClient()
			if err != nil {
				return err
			}
			table, err := listAddons(context.Background(), k8sClient, addonRegistry)
			if err != nil {
				return err
			}
			// Cells are escaped as they are added; this keeps colours and
			// catches anything else that reached the table.
			fmt.Println(cmdutil.SanitizeTerminalKeepSGR(table.String()))
			return nil
		},
	}
	cmd.Flags().StringVarP(&addonRegistry, "registry", "r", "", "specify the registry name to list")
	return cmd
}

// NewAddonEnableCommand create addon enable command
func NewAddonEnableCommand(c common.Args, ioStream cmdutil.IOStreams) *cobra.Command {
	ctx := context.Background()
	cmd := &cobra.Command{
		Use:     "enable",
		Aliases: []string{"install"},
		Short:   "enable an addon",
		Long:    "enable an addon in cluster.",
		Example: `  Enable addon by:
	vela addon enable <addon-name>
  Enable addon with specify version:
	vela addon enable <addon-name> --version <addon-version>
  Enable addon for specific clusters, (local means control plane):
	vela addon enable <addon-name> --clusters={local,cluster1,cluster2}
  Enable addon locally:
	vela addon enable <your-local-addon-path>
  Enable addon with specified args (the args should be defined in addon's parameters):
	vela addon enable <addon-name> <my-parameter-of-addon>=<my-value>
  Enable addon with specified registry:
    vela addon enable <registryName>/<addonName>
  Enable addon with pod scheduling (nodeSelector / affinity / tolerations):
	vela addon enable <addon-name> --nodeSelector disktype=ssd
	vela addon enable <addon-name> --scheduling-file scheduling.yaml
`,
		RunE: func(cmd *cobra.Command, args []string) error {
			var additionalInfo string
			var suspended bool
			if len(args) < 1 {
				return fmt.Errorf("must specify addon name")
			}
			addonArgs, err := parseAddonArgsToMap(args[1:])
			if err != nil {
				return err
			}
			if err := injectSchedulingArgs(addonArgs); err != nil {
				return err
			}
			clusterArgs := transClusters(addonClusters)
			if len(clusterArgs) != 0 {
				addonArgs[types.ClustersArg] = clusterArgs
			}
			config, err := c.GetConfig()
			if err != nil {
				return err
			}
			k8sClient, err := c.GetClient()
			if err != nil {
				return err
			}
			dc, err := c.GetDiscoveryClient()
			if err != nil {
				return err
			}
			addonOrDir := args[0]
			var name = addonOrDir
			// inject runtime info
			addonArgs[pkgaddon.InstallerRuntimeOption] = map[string]interface{}{
				"upgrade": false,
			}
			var addonName string
			if file, err := os.Stat(addonOrDir); err == nil {
				if !file.IsDir() {
					return fmt.Errorf("%s is not addon dir", addonOrDir)
				}
				ioStream.Infof("%s", color.New(color.FgYellow).Sprintf("enabling addon by local dir: %s \n", addonOrDir))
				// args[0] is a local path install with local dir, use base dir name as addonName
				abs, err := filepath.Abs(addonOrDir)
				if err != nil {
					return errors.Wrapf(err, "directory %s is invalid", addonOrDir)
				}
				addonName = filepath.Base(abs)
				if !yes2all {
					if err := checkUninstallFromClusters(ctx, k8sClient, addonName, addonArgs); err != nil {
						return err
					}
				}
				additionalInfo, err = enableAddonByLocal(ctx, addonName, addonOrDir, k8sClient, dc, config, addonArgs)
				if err != nil && !isSuspended(err) {
					return err
				}
				suspended = isSuspended(err)
			} else {
				if filepath.IsAbs(addonOrDir) || strings.HasPrefix(addonOrDir, ".") || strings.HasSuffix(addonOrDir, "/") {
					return fmt.Errorf("addon directory %s not found in local file system", addonOrDir)
				}
				_, addonName, err = splitSpecifyRegistry(name)
				if err != nil {
					return fmt.Errorf("failed to split addonName and addonRegistry: %w", err)
				}
				if !yes2all {
					if err := checkUninstallFromClusters(ctx, k8sClient, addonName, addonArgs); err != nil {
						return err
					}
				}
				additionalInfo, err = enableAddon(ctx, k8sClient, dc, config, name, addonVersion, addonArgs)
				if err != nil && !isSuspended(err) {
					return err
				}
				suspended = isSuspended(err)
			}
			if dryRun {
				return nil
			}
			fmt.Println(enabledMessage(addonName, suspended))
			fmt.Print(cmdutil.SanitizeTerminalKeepSGR(enableReport(ctx, k8sClient, addonName, ioStream.ErrOut)))
			AdditionalEndpointPrinter(ctx, c, k8sClient, addonName, additionalInfo, false)
			return nil
		},
	}

	cmd.Flags().StringVarP(&addonVersion, "version", "v", "", "specify the addon version to enable")
	cmd.Flags().StringVarP(&addonClusters, types.ClustersArg, "c", "", "specify the runtime-clusters to enable")
	cmd.Flags().BoolVarP(&skipValidate, "skip-version-validating", "s", false, "skip validating system version requirement")
	cmd.Flags().BoolVarP(&overrideDefs, "override-definitions", "", false, "override existing definitions if conflict with those contained in this addon")
	cmd.Flags().StringArrayVar(&acknowledged, "acknowledge", nil, "accept crossing a breaking upgrade boundary the addon names; repeat for more than one")
	cmd.Flags().BoolVarP(&dryRun, FlagDryRun, "", false, "render all yaml files out without real execute it")
	cmd.Flags().BoolVarP(&yes2all, "yes", "y", false, "answer yes to every prompt and skip the system version check; metadata.cue requirements are still checked (skip them with -s)")
	cmd.Flags().StringToStringVar(&addonNodeSelector, "nodeSelector", nil, "pod nodeSelector key=value pairs (affinity trait (overlays chart values))")
	cmd.Flags().StringVar(&addonSchedulingFile, "scheduling-file", "", "YAML file with Kubernetes pod scheduling fields (nodeSelector, affinity, tolerations, ...)")
	return cmd
}

// AdditionalEndpointPrinter will print endpoints
func AdditionalEndpointPrinter(ctx context.Context, c common.Args, _ client.Client, name, info string, _ bool) {
	err := printAppEndpoints(ctx, addonutil.Addon2AppName(name), types.DefaultKubeVelaNS, Filter{}, c, true)
	if err != nil {
		fmt.Println("Get application endpoints error:", tb(err.Error()))
		return
	}
	if len(info) > 0 {
		// The addon's NOTES.cue, rendered from what the registry served.
		fmt.Println(tb(info))
	}
}

// NewAddonUpgradeCommand create addon upgrade command
func NewAddonUpgradeCommand(c common.Args, ioStream cmdutil.IOStreams) *cobra.Command {
	ctx := context.Background()
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "upgrade an addon",
		Long:  "upgrade an addon in cluster.",
		Example: `
  Upgrade addon by:
	vela addon upgrade <addon-name>
  Upgrade addon with specify version:
	vela addon upgrade <addon-name> --version <addon-version>
  Upgrade addon for specific clusters, (local means control plane):
	vela addon upgrade <addon-name> --clusters={local,cluster1,cluster2}
  Upgrade addon locally:
	vela addon upgrade <your-local-addon-path>
  Upgrade addon with specified args (the args should be defined in addon's parameters):
	vela addon upgrade <addon-name> <my-parameter-of-addon>=<my-value>
  The specified args will be merged with legacy args, what user specified in 'vela addon enable', and non-empty legacy arg will be overridden by
non-empty new arg
  Upgrade addon scheduling:
	vela addon upgrade <addon-name> --nodeSelector disktype=ssd
	vela addon upgrade <addon-name> --scheduling-file scheduling.yaml
  Upgrade addon across a breaking boundary it names:
	vela addon upgrade <addon-name> --version <addon-version> --acknowledge <boundary>
  Upgrade addon without being asked which registry a new dependency comes from:
	vela addon upgrade <addon-name> --yes
`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) < 1 {
				return fmt.Errorf("must specify addon name")
			}
			config, err := c.GetConfig()
			if err != nil {
				return err
			}
			k8sClient, err := c.GetClient()
			if err != nil {
				return err
			}
			dc, err := c.GetDiscoveryClient()
			if err != nil {
				return err
			}
			addonInputArgs, err := parseAddonArgsToMap(args[1:])
			if err != nil {
				return err
			}
			if err := injectSchedulingArgs(addonInputArgs); err != nil {
				return err
			}
			clusterArgs := transClusters(addonClusters)
			if len(clusterArgs) != 0 {
				addonInputArgs[types.ClustersArg] = clusterArgs
			}
			addonOrDir := args[0]

			// inject runtime info
			addonInputArgs[pkgaddon.InstallerRuntimeOption] = map[string]interface{}{
				"upgrade": true,
			}

			var name, additionalInfo string
			var suspended bool
			if file, err := os.Stat(addonOrDir); err == nil {
				if !file.IsDir() {
					return fmt.Errorf("%s is not addon dir", addonOrDir)
				}
				ioStream.Infof("%s", color.New(color.FgYellow).Sprintf("enabling addon by local dir: %s \n", addonOrDir))
				// args[0] is a local path install with local dir
				abs, err := filepath.Abs(addonOrDir)
				if err != nil {
					return errors.Wrapf(err, "cannot open directory %s", addonOrDir)
				}
				name = filepath.Base(abs)
				_, err = pkgaddon.FetchAddonRelatedApp(context.Background(), k8sClient, name)
				if err != nil {
					return errors.Wrapf(err, "cannot fetch addon related addon %s", name)
				}
				addonArgs, err := pkgaddon.MergeAddonInstallArgs(ctx, k8sClient, name, addonInputArgs)
				if err != nil {
					return err
				}
				additionalInfo, err = enableAddonByLocal(ctx, name, addonOrDir, k8sClient, dc, config, addonArgs)
				if err != nil && !isSuspended(err) {
					return err
				}
				suspended = isSuspended(err)
			} else {
				if filepath.IsAbs(addonOrDir) || strings.HasPrefix(addonOrDir, ".") || strings.HasSuffix(addonOrDir, "/") {
					return fmt.Errorf("addon directory %s not found in local", addonOrDir)
				}
				_, name, err = splitSpecifyRegistry(addonOrDir)
				if err != nil {
					return fmt.Errorf("failed to split addonName and addonRegistry: %w", err)
				}
				_, err = pkgaddon.FetchAddonRelatedApp(context.Background(), k8sClient, name)
				if err != nil {
					return errors.Wrapf(err, "cannot fetch addon related addon %s", name)
				}
				addonArgs, err := pkgaddon.MergeAddonInstallArgs(ctx, k8sClient, name, addonInputArgs)
				if err != nil {
					return err
				}
				additionalInfo, err = enableAddon(ctx, k8sClient, dc, config, addonOrDir, addonVersion, addonArgs)
				if err != nil && !isSuspended(err) {
					return err
				}
				suspended = isSuspended(err)
			}

			fmt.Println(enabledMessage(name, suspended))
			fmt.Print(cmdutil.SanitizeTerminalKeepSGR(enableReport(ctx, k8sClient, name, ioStream.ErrOut)))
			AdditionalEndpointPrinter(ctx, c, k8sClient, name, additionalInfo, true)
			return nil
		},
	}
	cmd.Flags().StringVarP(&addonVersion, "version", "v", "", "specify the addon version to upgrade")
	cmd.Flags().StringVarP(&addonClusters, types.ClustersArg, "c", "", "specify the runtime-clusters to upgrade")
	cmd.Flags().BoolVarP(&skipValidate, "skip-version-validating", "s", false, "skip validating system version requirement")
	cmd.Flags().BoolVarP(&overrideDefs, "override-definitions", "", false, "override existing definitions if conflict with those contained in this addon")
	cmd.Flags().StringArrayVar(&acknowledged, "acknowledge", nil, "accept crossing a breaking upgrade boundary the addon names; repeat for more than one")
	cmd.Flags().BoolVarP(&upgradeYes, "yes", "y", false, "answer yes to the prompt that asks before a dependency is installed from a registry other than the addon's own")
	cmd.Flags().StringToStringVar(&addonNodeSelector, "nodeSelector", nil, "pod nodeSelector key=value pairs (affinity trait (overlays chart values))")
	cmd.Flags().StringVar(&addonSchedulingFile, "scheduling-file", "", "YAML file with Kubernetes pod scheduling fields (nodeSelector, affinity, tolerations, ...)")
	return cmd
}

// injectSchedulingArgs loads --scheduling-file and merges --nodeSelector into reserved addon args.
// Flags are read once and cleared so a reused cobra command cannot leak prior scheduling settings.
func injectSchedulingArgs(addonArgs map[string]interface{}) error {
	file := addonSchedulingFile
	ns := addonNodeSelector
	addonSchedulingFile = ""
	// An empty map, not nil: pflag writes into this map when the flag is
	// parsed again on a reused command, and writing to a nil map panics.
	addonNodeSelector = map[string]string{}
	props, err := pkgaddon.LoadSchedulingFile(file)
	if err != nil {
		return err
	}
	props.MergeNodeSelector(ns)
	if props.Empty() {
		return nil
	}
	pkgaddon.InjectSchedulingIntoArgs(addonArgs, props)
	return nil
}

func parseAddonArgsToMap(args []string) (map[string]interface{}, error) {
	res := map[string]interface{}{}
	for _, arg := range args {
		if err := strvals.ParseInto(arg, res); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// NewAddonDisableCommand create addon disable command
func NewAddonDisableCommand(c common.Args, _ cmdutil.IOStreams) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "disable",
		Aliases: []string{"uninstall"},
		Short:   "disable an addon",
		Long:    "disable an addon in cluster.",
		Example: "vela addon disable <addon-name>",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) < 1 {
				return fmt.Errorf("must specify addon name")
			}
			_, name, err := splitSpecifyRegistry(args[0])
			if err != nil {
				return fmt.Errorf("failed to split addonName and addonRegistry: %w", err)
			}
			k8sClient, err := c.GetClient()
			if err != nil {
				return err
			}
			config, err := c.GetConfig()
			if err != nil {
				return err
			}
			err = disableAddon(k8sClient, name, config, forceDisable)
			if err != nil {
				return err
			}
			fmt.Printf("Successfully disable addon:%s\n", name)
			return nil
		},
	}
	cmd.Flags().BoolVarP(&forceDisable, "force", "f", false, "skip checking if applications are still using this addon, or other addons depend on it")
	return cmd
}

// NewAddonStatusCommand create addon status command
func NewAddonStatusCommand(c common.Args, ioStream cmdutil.IOStreams) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "status",
		Short:   "get an addon's status.",
		Long:    "get an addon's status from cluster.",
		Example: "vela addon status <addon-name>",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) < 1 {
				return fmt.Errorf("must specify addon name")
			}
			_, name, err := splitSpecifyRegistry(args[0])
			if err != nil {
				return fmt.Errorf("failed to split addonName and addonRegistry: %w", err)
			}
			err = statusAddon(name, ioStream, cmd, c)
			if err != nil {
				return err
			}
			return nil
		},
	}
	cmd.Flags().BoolVarP(&verboseStatus, "verbose", "v", false, "show addon descriptions and parameters in addition to status")
	return cmd
}

// NewAddonInitCommand creates an addon scaffold
func NewAddonInitCommand() *cobra.Command {
	var path string
	initCmd := pkgaddon.InitCmd{}

	cmd := &cobra.Command{
		Use:   "init",
		Short: "create an addon scaffold",
		Long:  "Create an addon scaffold for quick starting.",
		Example: `  Store the scaffold in a different directory:
	vela addon init mongodb -p path/to/addon

  Add a Helm component:
	vela addon init mongodb --helm-repo https://marketplace.azurecr.io/helm/v1/repo --chart mongodb --chart-version 12.1.16

  Add resources from URL using ref-objects component
	vela addon init my-addon --url https://domain.com/resource.yaml

  Use --no-samples options to skip creating sample files
	vela addon init my-addon --no-sample

  Create addon with Go-based definition scaffolding (defkit)
	vela addon init my-addon --godef

  Create addon with specific Go-based definitions
	vela addon init my-addon --godef --components webservice,worker --traits scaler

  You can combine all the options together.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) < 1 {
				return fmt.Errorf("an addon name is required")
			}

			addonName := args[0]

			// Scaffold will be created in ./addonName, unless the user specifies a path
			// validity of addon names will be checked later
			addonPath := addonName
			if len(path) > 0 {
				addonPath = path
			}

			if addonName == "" || addonPath == "" {
				return fmt.Errorf("addon name or path should not be empty")
			}

			initCmd.AddonName = addonName
			initCmd.Path = addonPath

			// Validate that godef-specific flags require --godef
			hasGoDefFlags := initCmd.GoDefComponents != "" || initCmd.GoDefTraits != "" ||
				initCmd.GoDefPolicies != "" || initCmd.GoDefWorkflowSteps != ""
			if hasGoDefFlags && !initCmd.EnableGoDef {
				return fmt.Errorf("--components, --traits, --policies, and --workflowsteps flags require --godef to be set")
			}

			return initCmd.CreateScaffold()
		},
	}

	f := cmd.Flags()
	f.StringVar(&initCmd.HelmRepoURL, "helm-repo", "", "URL that points to a Helm repo")
	f.StringVar(&initCmd.HelmChartName, "chart", "", "Helm Chart name")
	f.StringVar(&initCmd.HelmChartVersion, "chart-version", "", "version of the Chart")
	f.StringVarP(&path, "path", "p", "", "path to the addon directory (default is ./<addon-name>)")
	f.StringArrayVarP(&initCmd.RefObjURLs, "url", "u", []string{}, "add URL resources using ref-object component")
	f.BoolVarP(&initCmd.NoSamples, "no-samples", "", false, "do not generate sample files")
	f.BoolVarP(&initCmd.Overwrite, "force", "f", false, "overwrite existing addon files")
	f.BoolVar(&initCmd.EnableGoDef, "godef", false, "generate Go-based definition scaffolding in godef/ folder")
	f.StringVar(&initCmd.GoDefComponents, "components", "", "comma-separated list of component names to scaffold (requires --godef)")
	f.StringVar(&initCmd.GoDefTraits, "traits", "", "comma-separated list of trait names to scaffold (requires --godef)")
	f.StringVar(&initCmd.GoDefPolicies, "policies", "", "comma-separated list of policy names to scaffold (requires --godef)")
	f.StringVar(&initCmd.GoDefWorkflowSteps, "workflowsteps", "", "comma-separated list of workflow step names to scaffold (requires --godef)")

	return cmd
}

// NewAddonPushCommand pushes an addon dir/package to a Helm or OCI registry.
func NewAddonPushCommand(c common.Args, ioStreams cmdutil.IOStreams) *cobra.Command {
	p := &pkgaddon.PushCmd{}
	cmd := &cobra.Command{
		Use:   "push",
		Short: "uploads an addon package to a Helm or OCI registry",
		Long: `Uploads an addon package to a Helm or OCI registry.

Two arguments are needed ` + "`<addon directory/package>`" + ` and ` + "`<registry name/URL>`" + `.

The first argument ` + "`<addon directory/package>`" + ` can be:
	- your conventional addon directory (containing metadata.yaml). We will package it for you, leaving out its tests as 'vela addon package' does.
	- packaged addon (.tgz) generated by 'vela addon package' command

The second argument ` + "`<registry name/URL>`" + ` can be:
	- registry name (helm type). You can add your ChartMuseum registry using 'vela addon registry add'.
	- registry name (oci type). OCI pushes also update the portable addon catalog.
	- ChartMuseum URL, e.g. http://localhost:8080
	- OCI URL, e.g. oci://registry.example.com/addons`,
		Example: `# Push the addon in directory <your-addon> to a ChartMuseum registry named <localcm>
$ vela addon push your-addon localcm

# Push packaged addon mongo-1.0.0.tgz to a ChartMuseum registry at http://localhost:8080
$ vela addon push mongo-1.0.0.tgz http://localhost:8080

# Force push, overwriting existing ones
$ vela addon push your-addon localcm -f

# If you already written your own Chart.yaml and don't want us to generate it for you:
$ vela addon push your-addon localcm --keep-chartmeta
# Note: when using .tgz packages, we will always keep the original Chart.yaml

# Push to an OCI registry using a password from stdin
$ printf '%s' "$REGISTRY_PASSWORD" | vela addon push your-addon oci://registry.example.com/addons --username myuser --password-stdin

# Push to an OCI registry using credentials previously saved by Helm or Docker
$ vela addon push your-addon oci://registry.example.com/addons

# In addition to cli flags, you can also use environment variables
$ HELM_REPO_USERNAME=name HELM_REPO_PASSWORD=pswd vela addon push mongo-1.0.0.tgz http://localhost:8080`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 2 {
				return fmt.Errorf("two arguments are needed: addon directory/package, name/URL of Chart repository")
			}
			// The lint renders the addon offline, never with CUE packages from the current cluster.
			cuex.EnableExternalPackageForDefaultCompiler = false

			p.Out = cmd.OutOrStdout()
			p.ChartName = args[0]
			p.RepoName = args[1]
			p.SetFieldsFromEnv()
			if err := setPushPasswordFromStdin(cmd, p); err != nil {
				return err
			}

			offline, err := cmd.Flags().GetBool(offlineFlag)
			if err != nil {
				return err
			}
			p.Modules = moduleFetcher(offline, c.GetClient)

			if !pkgaddon.IsDirectAddonPushTarget(p.RepoName) {
				kubeClient, err := c.GetClient()
				if err != nil {
					return err
				}
				p.Client = kubeClient
			}

			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			return p.Push(ctx)
		},
	}

	f := cmd.Flags()
	f.StringVarP(&p.ChartVersion, "version", "v", "", "override chart version pre-push")
	f.StringVarP(&p.AppVersion, "app-version", "a", "", "override app version pre-push")
	f.StringVarP(&p.Username, "username", "u", "", "override registry basic auth username [$HELM_REPO_USERNAME]")
	f.StringVarP(&p.Password, "password", "p", "", "override registry basic auth password [$HELM_REPO_PASSWORD]")
	f.BoolVar(&p.PasswordStdin, "password-stdin", false, "read the registry basic auth password from stdin")
	f.StringVarP(&p.AccessToken, "access-token", "", "", "send a ChartMuseum token in the Authorization header [$HELM_REPO_ACCESS_TOKEN]")
	f.StringVarP(&p.AuthHeader, "auth-header", "", "", "alternative header to use for token auth [$HELM_REPO_AUTH_HEADER]")
	f.StringVarP(&p.ContextPath, "context-path", "", "", "ChartMuseum context path [$HELM_REPO_CONTEXT_PATH]")
	f.StringVarP(&p.CaFile, "ca-file", "", "", "verify certificates of HTTPS-enabled servers using this CA bundle [$HELM_REPO_CA_FILE]")
	f.StringVarP(&p.CertFile, "cert-file", "", "", "identify HTTPS client using this SSL certificate file [$HELM_REPO_CERT_FILE]")
	f.StringVarP(&p.KeyFile, "key-file", "", "", "identify HTTPS client using this SSL key file [$HELM_REPO_KEY_FILE]")
	f.BoolVarP(&p.InsecureSkipVerify, "insecure", "", false, "connect to server with an insecure way by skipping certificate verification [$HELM_REPO_INSECURE]")
	f.BoolVarP(&p.ForceUpload, "force", "f", false, "force upload even if chart version exists")
	f.BoolVarP(&p.UseHTTP, "use-http", "", false, "use HTTP")
	f.BoolVarP(&p.KeepChartMetadata, "keep-chartmeta", "", false, "do not update Chart.yaml automatically according to addon metadata (only when addon dir provided)")
	f.BoolVar(&p.SkipLint, "skip-lint", false, "push an addon directory without linting it first")
	f.Bool(offlineFlag, false, "lint without fetching the definition modules crate lines name; an addon naming one is refused")
	f.Int64VarP(&p.Timeout, "timeout", "t", 30, "The duration (in seconds) vela cli will wait to get response from ChartMuseum")

	useIOStreamsInput(cmd, ioStreams)
	return cmd
}

func setPushPasswordFromStdin(cmd *cobra.Command, p *pkgaddon.PushCmd) error {
	if !p.PasswordStdin {
		return nil
	}
	password, err := readPasswordFromStdin(cmd, cmd.Flags().Changed("password"), "registry")
	if err != nil {
		return err
	}
	p.Password = password
	return nil
}

// readPasswordFromStdin reads and validates a password piped via --password-stdin,
// rejecting it if --password was also set. label names the credential in error
// messages (e.g. "registry", "addon registry").
func readPasswordFromStdin(cmd *cobra.Command, passwordFlagChanged bool, label string) (string, error) {
	if passwordFlagChanged {
		return "", errors.New("--password and --password-stdin cannot be used together")
	}
	password, err := io.ReadAll(cmd.InOrStdin())
	if err != nil {
		return "", errors.Wrapf(err, "failed to read %s password from stdin", label)
	}
	value := strings.TrimRight(string(password), "\r\n")
	if value == "" {
		return "", errors.Errorf("%s password read from stdin is empty", label)
	}
	return value, nil
}

func enableAddon(ctx context.Context, k8sClient client.Client, dc *discovery.DiscoveryClient, config *rest.Config, name string, version string, args map[string]interface{}) (string, error) {
	var err error
	var additionalInfo string
	registryDS := pkgaddon.NewRegistryDataStore(k8sClient)
	registries, err := registryDS.ListRegistries(ctx)
	if err != nil {
		return "", err
	}
	registryName, addonName, err := splitSpecifyRegistry(name)
	if err != nil {
		return "", err
	}
	if len(registryName) != 0 {
		foundRegistry := false
		for _, registry := range registries {
			if registry.Name == registryName {
				foundRegistry = true
			}
		}
		if !foundRegistry {
			return "", fmt.Errorf("specified registry %s not exist", registryName)
		}
	}
	// Registries that could not be read at all, kept apart from the ones that
	// answered "no such addon". Only the latter justifies telling the user the
	// addon does not exist.
	var unreadable []string
	for i, registry := range registries {
		opts := append(addonOptions(), dependencySourceOption())
		if len(registryName) != 0 && registryName != registry.Name {
			continue
		}
		additionalInfo, err = pkgaddon.EnableAddon(ctx, addonName, version, k8sClient, dc, apply.NewAPIApplicator(k8sClient), config, registry, args, nil, pkgaddon.FilterDependencyRegistries(i, registries), opts...)
		if errors.Is(err, pkgaddon.ErrFetch) {
			klog.Warningf("skip registry %s: %v", registry.Name, err)
			unreadable = append(unreadable, fmt.Sprintf("%s: %v", registry.Name, err))
			continue
		}
		if errors.Is(err, pkgaddon.ErrNotExist) {
			continue
		}
		if unMatchErr := new(pkgaddon.VersionUnMatchError); errors.As(err, unMatchErr) {
			// Get available version of the addon
			availableVersion, err := unMatchErr.GetAvailableVersion()
			if err != nil {
				return "", err
			}
			input := NewUserInput()
			if input.AskBool(unMatchErr.Error(), &UserInputOptions{AssumeYes: false}) {
				return pkgaddon.EnableAddon(ctx, addonName, availableVersion, k8sClient, dc, apply.NewAPIApplicator(k8sClient), config, registry, args, nil, pkgaddon.FilterDependencyRegistries(i, registries), dependencySourceOption())
			}
			// The user does not agree to use the version provided by us
			return "", fmt.Errorf("you can try another version by command: \"vela addon enable %s --version <version> \" ", addonName)
		}
		if err != nil {
			return "", err
		}
		if err = waitApplicationRunning(k8sClient, addonName); err != nil {
			return additionalInfo, err
		}
		return additionalInfo, nil
	}
	// A registry that could not be read never said the addon is absent, so
	// folding its failure into a "not found" message points the user at the
	// addon name when the actual cause is an unreachable registry, a rejected
	// credential, or a malformed package -- none of which appear in that
	// message. Report those registries as what they are.
	if len(unreadable) > 0 {
		return "", fmt.Errorf("addon: %s was not found in the registries that answered, and %d could not be read, so it may exist in one of those: %s",
			addonName, len(unreadable), strings.Join(unreadable, "; "))
	}
	if len(registryName) != 0 {
		return "", fmt.Errorf("addon: %s not found in registry %s", addonName, registryName)
	}
	return "", fmt.Errorf("addon: %s not found in all candidate registries", addonName)
}

func addonOptions() []pkgaddon.InstallOption {
	var opts []pkgaddon.InstallOption
	switch {
	case skipValidate:
		opts = append(opts, pkgaddon.SkipValidateVersion)
	case yes2all:
		opts = append(opts, pkgaddon.SkipSystemVersion)
	}
	if overrideDefs || yes2all {
		opts = append(opts, pkgaddon.OverrideDefinitions)
	}
	if dryRun {
		opts = append(opts, pkgaddon.DryRunAddon)
	}
	if len(acknowledged) > 0 {
		opts = append(opts, pkgaddon.AcknowledgeBreaking(acknowledged...))
	}
	return opts
}

// dependencySourceOption names the registry a dependency comes from when it is
// not the addon's own, and asks when another registry has it too.
func dependencySourceOption() pkgaddon.InstallOption {
	return pkgaddon.ConfirmDependencySource(dependencySourceConfirmer(os.Stdout, stdinReader(), yes2all || upgradeYes))
}

// dependencySourceConfirmer prints where a dependency comes from. When more
// than one registry has it, or the addon's own registry could not be asked, it
// asks, unless assumeYes; no answer is a no.
func dependencySourceConfirmer(out io.Writer, in io.Reader, assumeYes bool) pkgaddon.DependencySourceConfirmer {
	var reader *bufio.Reader
	return func(s pkgaddon.DependencySource) (bool, error) {
		if s.OwnRegistryUnread != "" {
			_, _ = fmt.Fprintf(out, "Registry %s could not be asked for dependency %s of addon %s (%s); it comes from registry %s.\n",
				printable(s.OwnRegistry), printable(s.Dependency), printable(s.Addon), printable(s.OwnRegistryUnread), printable(s.Registry))
		} else {
			_, _ = fmt.Fprintf(out, "Dependency %s %s of addon %s is not in registry %s; it comes from registry %s.\n",
				printable(s.Dependency), printable(s.Version), printable(s.Addon), printable(s.OwnRegistry), printable(s.Registry))
		}
		if len(s.AlsoIn) == 0 && s.OwnRegistryUnread == "" {
			return true, nil
		}
		if len(s.AlsoIn) > 0 {
			also := make([]string, 0, len(s.AlsoIn))
			for _, r := range s.AlsoIn {
				also = append(also, printable(r))
			}
			_, _ = fmt.Fprintf(out, "Also in: %s.\n", strings.Join(also, ", "))
		}
		_, _ = fmt.Fprintf(out, "Install %s from registry %s? (y/n)", printable(s.Dependency), printable(s.Registry))
		if assumeYes {
			_, _ = fmt.Fprintln(out, "y")
			return true, nil
		}
		if reader == nil {
			// NewReader returns in itself when it is already a *bufio.Reader, so
			// the CLI's prompts share stdinReader() and no answer is buffered away.
			reader = bufio.NewReader(in)
		}
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		answer := strings.ToLower(strings.TrimSpace(line))
		return answer == "y" || answer == "yes", nil
	}
}

// printable replaces control characters, so names and versions a registry
// supplies cannot drive the terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '?'
		}
		return r
	}, s)
}

// enableAddonByLocal enable addon in local dir and return the addon name
func enableAddonByLocal(ctx context.Context, name string, dir string, k8sClient client.Client, dc *discovery.DiscoveryClient, config *rest.Config, args map[string]interface{}) (string, error) {
	opts := append(addonOptions(), dependencySourceOption())
	if pkgaddon.HasGoDefFolder(dir) {
		noticeModuleCodeRuns(cmdutil.NewDefaultIOStreams(), filepath.Join(dir, "godef"), "")
	}
	// overrideDefs flag also allows Go definitions to override CUE definitions within the same addon
	info, err := pkgaddon.EnableAddonByLocalDir(ctx, name, dir, k8sClient, dc, apply.NewAPIApplicator(k8sClient), config, args, overrideDefs, opts...)
	if err != nil {
		return "", err
	}
	if err = waitApplicationRunning(k8sClient, name); err != nil {
		return info, err
	}
	return info, nil
}

func disableAddon(client client.Client, name string, config *rest.Config, force bool) error {
	return pkgaddon.DisableAddon(context.Background(), client, name, config, force)
}

func statusAddon(name string, ioStreams cmdutil.IOStreams, cmd *cobra.Command, c common.Args) error {
	k8sClient, err := c.GetClient()
	if err != nil {
		return err
	}

	config, err := c.GetConfig()
	if err != nil {
		return err
	}
	ctx := context.Background()
	// Whether the addon's Application follows definition changes depends on vela-core's default,
	// published in the namespace the addon commands treat as vela-core's.
	if err := useControllerSettings(ctx, k8sClient, types.DefaultKubeVelaNS, nil); err != nil {
		ioStreams.Errorf("Warning: %v; render triggers assume vela-core's defaults\n", err)
	}
	statusString, status, err := generateAddonInfo(k8sClient, name, pkgaddon.WithRenderDrift(pkgaddon.DriftInputs{
		Hub: pkgaddon.NewCLIHubReader(ctx, k8sClient, config)}))
	if err != nil {
		return err
	}

	// Registry and cluster strings in these reports are escaped where they
	// are formatted; the output-layer check keeps the CLI's colours and
	// catches anything else.
	fmt.Print(cmdutil.SanitizeTerminalKeepSGR(statusString))
	fmt.Print(cmdutil.SanitizeTerminalKeepSGR(formatRenderDrift(name, status)))
	if status.AddonPhase == statusEnabled || status.AddonPhase == statusSuspend {
		deprecated, err := deprecatedDefinitionsReport(ctx, k8sClient, name)
		if err != nil {
			return err
		}
		fmt.Print(cmdutil.SanitizeTerminalKeepSGR(deprecated))
		if verboseStatus {
			app, err := pkgaddon.FetchAddonRelatedApp(ctx, k8sClient, name)
			if err != nil {
				return err
			}
			plan, err := formatRecordedPlan(app)
			if err != nil {
				return err
			}
			fmt.Print(cmdutil.SanitizeTerminalKeepSGR(plan))
		}
	}

	if status.AddonPhase != statusEnabled && status.AddonPhase != statusDisabled {
		fmt.Printf("diagnose addon info from application %s", addonutil.Addon2AppName(name))
		err := printAppStatus(context.Background(), k8sClient, ioStreams, addonutil.Addon2AppName(name), types.DefaultKubeVelaNS, cmd, c, false)
		if err != nil {
			return err
		}
	}
	return nil
}

func addonNotExist(err error) bool {
	if errors.Is(err, pkgaddon.ErrNotExist) || errors.Is(err, pkgaddon.ErrRegistryNotExist) {
		return true
	}
	if strings.Contains(err.Error(), "not found") {
		return true
	}
	return false
}

// generateAddonInfo will get addon status, description, version, dependencies (and whether they are installed),
// and parameters (and their current values).
// The first return value is the formatted string for printing.
// The second return value is just for diagnostic purposes, as it is needed in statusAddon to print diagnostic info.
func generateAddonInfo(c client.Client, name string, opts ...pkgaddon.StatusOption) (string, pkgaddon.Status, error) {
	var res string
	var phase string
	var installed bool
	var addonPackage *pkgaddon.WholeAddonPackage

	// Check current addon status
	status, err := pkgaddon.GetAddonStatus(context.Background(), c, name, opts...)
	if err != nil {
		return res, status, err
	}

	// Get addon install package
	if verboseStatus || status.AddonPhase == statusDisabled {
		// We need the metadata to get descriptions about parameters
		addonPackages, err := pkgaddon.FindAddonPackagesDetailFromRegistry(context.Background(), c, []string{name}, nil)
		// If the state of addon is not disabled, we don't check the error, because it could be installed from local.
		if status.AddonPhase == statusDisabled && err != nil {
			if addonNotExist(err) {
				return "", pkgaddon.Status{}, fmt.Errorf("addon '%s' not found in cluster or any registry", name)
			}
			return "", pkgaddon.Status{}, err
		}
		if len(addonPackages) != 0 {
			addonPackage = addonPackages[0]
			if status.InstalledRegistry != "" {
				for _, ap := range addonPackages {
					if ap.RegistryName == status.InstalledRegistry {
						addonPackage = ap
						break
					}
				}
			}
		}
	}

	switch status.AddonPhase {
	case statusEnabled:
		installed = true
		c := color.New(color.FgGreen)
		phase = c.Sprintf("%s", tl(status.AddonPhase))
	case statusSuspend:
		installed = true
		c := color.New(color.FgRed)
		phase = c.Sprintf("%s", tl(status.AddonPhase))
	case statusDisabled:
		c := color.New(color.Faint)
		phase = c.Sprintf("%s", tl(status.AddonPhase))
		// If the addon is
		// 1. disabled,
		// 2. does not exist in the registry,
		// 3. verbose is on (when off, it is not possible to know whether the addon is in registry or not),
		// means the addon does not exist at all.
		// So, no need to go further, we return error message saying that we can't find it.
		if addonPackage == nil && verboseStatus {
			return res, pkgaddon.Status{}, fmt.Errorf("addon %s is not found in registries nor locally installed", name)
		}
	default:
		c := color.New(color.Faint)
		phase = c.Sprintf("%s", tl(status.AddonPhase))
	}

	// Everything below the addon name comes from the cluster or from the
	// registry that serves the addon, so it is escaped for the terminal before
	// it is coloured.
	// Addon name
	res += color.New(color.Bold).Sprintf("%s", tl(name))
	res += fmt.Sprintf(": %s ", phase)
	if installed {
		res += fmt.Sprintf("(%s)", tl(status.InstalledVersion))
	}
	res += "\n"

	// Description
	// Skip this if addon is installed from local sources.
	// Description is fetched from the Internet, which is not useful for local sources.
	if status.InstalledRegistry != pkgaddon.LocalAddonRegistryName && addonPackage != nil {
		res += fmt.Sprintln(tb(addonPackage.Description))
	}

	// Installed Clusters
	if len(status.Clusters) != 0 {
		res += color.New(color.FgHiBlue).Sprint("==> ") + color.New(color.Bold).Sprintln("Installed Clusters")
		var ic []string
		for c := range status.Clusters {
			ic = append(ic, tl(c))
		}
		sort.Strings(ic)
		res += fmt.Sprintln(ic)
	}

	// Registry name
	registryName := status.InstalledRegistry
	// Disabled addons will have empty InstalledRegistry, so if the addon exists in the registry, we use the registry name.
	if registryName == "" && addonPackage != nil {
		registryName = addonPackage.RegistryName
	}
	if registryName != "" {
		res += color.New(color.FgHiBlue).Sprint("==> ") + color.New(color.Bold).Sprintln("Registry Name")
		res += fmt.Sprintln(tl(registryName))
	}

	// If the addon is installed from local sources, or does not exist at all, stop here!
	// The following information is fetched from the Internet, which is not useful for local sources.
	if registryName == pkgaddon.LocalAddonRegistryName || registryName == "" || addonPackage == nil {
		return res, status, nil
	}

	// Available Versions
	res += color.New(color.FgHiBlue).Sprint("==> ") + color.New(color.Bold).Sprintln("Available Versions")
	res += genAvailableVersionInfo(addonPackage.AvailableVersions, status.InstalledVersion, 8)
	res += "\n"

	// Dependencies
	dependenciesString, allInstalled := generateDependencyString(c, addonPackage.Dependencies)
	res += color.New(color.FgHiBlue).Sprint("==> ") + color.New(color.Bold).Sprint("Dependencies ")
	if allInstalled {
		res += color.GreenString("✔")
	} else {
		res += color.RedString("✘")
	}
	res += "\n"
	res += dependenciesString
	res += "\n"

	// Parameters
	parameterString := generateParameterString(status, addonPackage)
	if len(parameterString) != 0 {
		res += color.New(color.FgHiBlue).Sprint("==> ") + color.New(color.Bold).Sprintln("Parameters")
		res += parameterString
	}

	return res, status, nil
}

func generateParameterString(status pkgaddon.Status, addonPackage *pkgaddon.WholeAddonPackage) string {
	ret := ""

	if addonPackage.APISchema == nil {
		return ret
	}
	ret = printSchema(addonPackage.APISchema, status.Parameters, 0)

	return ret
}

func convertInterface2StringList(l []interface{}) []string {
	var strl []string
	for _, s := range l {
		str, ok := s.(string)
		if !ok {
			continue
		}
		strl = append(strl, str)
	}
	return strl
}

// printSchema prints the parameters in an addon recursively to a string
// Deeper the parameter is nested, more the indentations.
func printSchema(ref *openapi3.Schema, currentParams map[string]interface{}, indent int) string {
	ret := ""

	if ref == nil {
		return ret
	}

	addIndent := func(n int) string {
		r := ""
		for i := 0; i < n; i++ {
			r += "\t"
		}
		return r
	}

	// Required parameters
	required := make(map[string]bool)
	for _, k := range ref.Required {
		required[k] = true
	}

	for propKey, propValue := range ref.Properties {
		desc := propValue.Value.Description
		defaultValue := propValue.Value.Default
		if defaultValue == nil {
			defaultValue = ""
		}
		required := required[propKey]

		// Extra indentation on nested objects
		addedIndent := addIndent(indent)

		var currentValue string
		thisParam, hasParam := currentParams[propKey]
		if hasParam {
			currentValue = fmt.Sprintf("%#v", thisParam)
			switch thisParam.(type) {
			case int:
			case int64:
			case int32:
			case float32:
			case float64:
			case string:
			case bool:
			default:
				if js, err := json.MarshalIndent(thisParam, "", "  "); err == nil {
					currentValue = strings.ReplaceAll(string(js), "\n", "\n\t         "+addedIndent)
				}
			}
		}

		// Header: addon: description
		ret += addedIndent
		ret += color.New(color.FgCyan).Sprintf("-> ")
		ret += color.New(color.Bold).Sprint(tl(propKey)) + ": "
		ret += fmt.Sprintf("%s\n", tb(desc))

		// Show current value
		if currentValue != "" {
			ret += addedIndent
			ret += "\tcurrent value: " + color.New(color.FgGreen).Sprintf("%s\n", tb(currentValue))
		}

		// Show required or not
		if required {
			ret += addedIndent
			ret += "\trequired: "
			ret += color.GreenString("✔\n")
		}
		// Show Enum options
		if len(propValue.Value.Enum) > 0 {
			ret += addedIndent
			ret += "\toptions: \"" + strings.Join(termCells(convertInterface2StringList(propValue.Value.Enum)), "\", \"") + "\"\n"
		}
		// Show default value
		if defaultValue != "" && currentValue == "" {
			ret += addedIndent
			ret += "\tdefault: " + tl(fmt.Sprintf("%#v", defaultValue)) + "\n"
		}

		// Object type param, we will get inside the object.
		// To show what's inside nested objects.
		if propValue.Value.Type.Is(openapi3.TypeObject) {
			nestedParam := make(map[string]interface{})
			if hasParam {
				nestedParam = currentParams[propKey].(map[string]interface{})
			}
			ret += printSchema(propValue.Value, nestedParam, indent+1)
		}
	}

	return ret
}

func generateDependencyString(c client.Client, dependencies []*pkgaddon.Dependency) (string, bool) {
	if len(dependencies) == 0 {
		return "[]", true
	}

	ret := "["
	allDependenciesInstalled := true

	for idx, d := range dependencies {
		name := d.Name

		// Checks if the dependency is enabled, and mark it
		status, err := pkgaddon.GetAddonStatus(context.Background(), c, name)
		if err != nil {
			continue
		}

		var enabledString string
		switch status.AddonPhase {
		case statusEnabled:
			enabledString = color.GreenString("✔")
		case statusSuspend:
			enabledString = color.RedString("✔")
		default:
			enabledString = color.RedString("✘")
			allDependenciesInstalled = false
		}
		ret += fmt.Sprintf("%s %s", tl(name), enabledString)

		if idx != len(dependencies)-1 {
			ret += ", "
		}
	}

	ret += "]"

	return ret, allDependenciesInstalled
}

func listAddons(ctx context.Context, clt client.Client, registry string) (*uitable.Table, error) {
	var addons []*pkgaddon.UIData
	var err error
	registryDS := pkgaddon.NewRegistryDataStore(clt)
	registries, err := registryDS.ListRegistries(ctx)
	if err != nil {
		return nil, err
	}

	for _, r := range registries {
		if registry != "" && r.Name != registry {
			continue
		}
		var addonList []*pkgaddon.UIData
		if !pkgaddon.IsVersionRegistry(r) {
			meta, err := r.ListAddonMeta()
			if err != nil {
				if registry != "" {
					return nil, err
				}
				continue
			}
			addonList, err = pkgaddon.ListUIData(&r, meta, pkgaddon.CLIMetaOptions)
			if err != nil {
				if registry != "" {
					return nil, err
				}
				continue
			}
		} else {
			versionedRegistry, err := pkgaddon.ToVersionedRegistry(r)
			if err != nil {
				if registry != "" {
					return nil, err
				}
				continue
			}
			addonList, err = versionedRegistry.ListAddon()
			if err != nil {
				if registry != "" {
					return nil, err
				}
				continue
			}
		}
		addons = mergeAddons(addons, addonList)
	}

	table := uitable.New()
	table.AddRow("NAME", "REGISTRY", "DESCRIPTION", "AVAILABLE-VERSIONS", "STATUS")

	// get locally installed addons first
	locallyInstalledAddons := map[string]bool{}
	appList := v1beta1.ApplicationList{}
	if err := clt.List(ctx, &appList, client.MatchingLabels{oam.LabelAddonRegistry: pkgaddon.LocalAddonRegistryName}); err != nil {
		return table, err
	}
	for _, app := range appList.Items {
		labels := app.GetLabels()
		addonName := labels[oam.LabelAddonName]
		addonVersion := labels[oam.LabelAddonVersion]
		table.AddRow(enabledAddonColor.Sprintf("%s", tl(addonName)), tl(app.GetLabels()[oam.LabelAddonRegistry]), "", genAvailableVersionInfo([]string{addonVersion}, addonVersion, 3), enabledAddonColor.Sprintf("%s", statusEnabled))
		locallyInstalledAddons[addonName] = true
	}

	for _, addon := range addons {
		// if the addon with same name has already installed locally, display the registry one as not installed
		if locallyInstalledAddons[addon.Name] {
			table.AddRow(tl(addon.Name), tl(addon.RegistryName), limitStringLength(tl(addon.Description), 60), genAvailableVersionInfo(addon.AvailableVersions, "", 3), "-")
			continue
		}
		status, err := pkgaddon.GetAddonStatus(ctx, clt, addon.Name)
		if err != nil {
			return table, err
		}
		statusRow := tl(status.AddonPhase)
		name := tl(addon.Name)
		if len(status.InstalledVersion) != 0 {
			statusRow = enabledAddonColor.Sprintf("%s (%s)", statusRow, tl(status.InstalledVersion))
			name = enabledAddonColor.Sprintf("%s", name)
		}
		if statusRow == statusDisabled {
			statusRow = "-"
		}
		table.AddRow(name, tl(addon.RegistryName), limitStringLength(tl(addon.Description), 60), genAvailableVersionInfo(addon.AvailableVersions, status.InstalledVersion, 3), statusRow)
	}

	return table, nil
}

// errAddonSuspended is what waiting for an addon returns when its workflow
// stops at a suspend step, for someone to resume.
var errAddonSuspended = errors.New("the addon's workflow is suspended")

func isSuspended(err error) bool { return errors.Is(err, errAddonSuspended) }

// enabledMessage is what enable and upgrade say once addon name is applied.
func enabledMessage(name string, suspended bool) string {
	if suspended {
		return fmt.Sprintf("Addon %s is not enabled yet: its workflow is suspended.\nTo continue: vela workflow resume %s -n %s",
			name, addonutil.Addon2AppName(name), types.DefaultKubeVelaNS)
	}
	return fmt.Sprintf("Addon %s enabled successfully.", name)
}

func waitApplicationRunning(k8sClient client.Client, addonName string) error {
	if dryRun {
		return nil
	}
	trackInterval := 5 * time.Second
	timeout := 600 * time.Second
	start := time.Now()
	ctx := context.Background()
	var app v1beta1.Application
	spinner := newTrackingSpinnerWithDelay("Waiting addon running ...", 1*time.Second)
	spinner.Start()
	defer spinner.Stop()

	for {
		err := k8sClient.Get(ctx, types2.NamespacedName{Name: addonutil.Addon2AppName(addonName), Namespace: types.DefaultKubeVelaNS}, &app)
		if err != nil {
			return client.IgnoreNotFound(err)
		}

		phase := app.Status.Phase
		if app.Generation > app.Status.ObservedGeneration {
			phase = common2.ApplicationStarting
		} else {
			switch app.Status.Phase {
			case common2.ApplicationRunning:
				return nil
			case common2.ApplicationWorkflowSuspending:
				return errAddonSuspended
			case common2.ApplicationWorkflowTerminated, common2.ApplicationWorkflowFailed:
				return errors.Errorf("Enabling failed, please run \"vela status %s -n vela-system\" to check the status of the addon", addonutil.Addon2AppName(addonName))
			default:
			}
		}

		timeConsumed := int(time.Since(start).Seconds())
		applySpinnerNewSuffix(spinner, fmt.Sprintf("Waiting addon application running. It is now in phase: %s (timeout %d/%d seconds)...",
			phase, timeConsumed, int(timeout.Seconds())))
		if timeConsumed > int(timeout.Seconds()) {
			return errors.Errorf("Enabling timeout, please run \"vela status %s -n vela-system\" to check the status of the addon", addonutil.Addon2AppName(addonName))
		}
		time.Sleep(trackInterval)
	}

}

// generate the available version
// this func put the installed version as the first version and keep the origin order
// print ... if available version too much
func genAvailableVersionInfo(versions []string, installedVersion string, limit int) string {
	var v []string

	// put installed-version as the first version and keep the origin order
	if len(installedVersion) != 0 {
		for i, version := range versions {
			if version == installedVersion {
				v = append(v, version)
				versions = append(versions[:i], versions[i+1:]...)
			}
		}
	}
	v = append(v, versions...)

	res := "["
	var count int
	for _, version := range v {
		if count == limit {
			// just show  newest 3 versions
			res += "..."
			break
		}
		if version == installedVersion {
			res += enabledAddonColor.Sprintf("%s", tl(version))
		} else {
			res += tl(version)
		}
		res += ", "
		count++
	}
	res = strings.TrimSuffix(res, ", ")
	res += "]"
	return res
}

// limitStringLength limits the length of the string, and add ... if it is too long
func limitStringLength(str string, length int) string {
	if length <= 0 {
		return str
	}
	if len(str) > length {
		// Cut on a rune boundary: half a UTF-8 sequence is an invalid byte the
		// terminal may act on.
		cut := length
		for cut > 0 && !utf8.RuneStart(str[cut]) {
			cut--
		}
		return str[:cut] + "..."
	}
	return str
}

// TransAddonName will turn addon's name from xxx/yyy to xxx-yyy
func TransAddonName(name string) string {
	return strings.ReplaceAll(name, "/", "-")
}

func mergeAddons(a1, a2 []*pkgaddon.UIData) []*pkgaddon.UIData {
	for _, item := range a2 {
		if hasAddon(a1, item.Name) {
			continue
		}
		a1 = append(a1, item)
	}
	return a1
}

func hasAddon(addons []*pkgaddon.UIData, name string) bool {
	for _, addon := range addons {
		if addon.Name == name {
			return true
		}
	}
	return false
}

func transClusters(cstr string) []interface{} {
	if len(cstr) == 0 {
		return nil
	}
	cstr = strings.TrimPrefix(strings.TrimSuffix(cstr, "}"), "{")
	var clusterL []interface{}
	clusterList := strings.Split(cstr, ",")
	for _, v := range clusterList {
		clusterL = append(clusterL, strings.TrimSpace(v))
	}
	return clusterL
}

// NewAddonPackageCommand create addon package command
func NewAddonPackageCommand(c common.Args) *cobra.Command {
	var skipLint, offline bool
	cmd := &cobra.Command{
		Use:     "package",
		Short:   "package an addon directory",
		Long:    "package an addon directory into a helm chart archive. Test files (*_test.cue, and the top-level tests/ folder of the addon and of each inline crate) stay with the source. The lint fetches the definition modules its crate lines name from the crate registries of the current cluster, unless --offline.",
		Example: "vela addon package <addon directory>",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) < 1 {
				return fmt.Errorf("must specify addon directory path")
			}
			// The lint renders the addon offline, never with CUE packages from the current cluster.
			cuex.EnableExternalPackageForDefaultCompiler = false
			addonDict, err := filepath.Abs(args[0])
			if err != nil {
				return err
			}

			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			if !skipLint {
				if err := pkgaddon.LintAddonDir(ctx, addonDict, cmd.ErrOrStderr(), moduleFetcher(offline, c.GetClient)); err != nil {
					return errors.Wrapf(err, "fail to package %s", addonDict)
				}
			}
			archive, err := pkgaddon.PackageAddon(addonDict)
			if err != nil {
				return errors.Wrapf(err, "fail to package %s into helm chart archive", addonDict)
			}

			fmt.Printf("Successfully package addon to: %s\n", archive)
			return nil
		},
	}
	cmd.Flags().BoolVar(&skipLint, "skip-lint", false, "package the addon without linting it first")
	cmd.Flags().BoolVar(&offline, offlineFlag, false, "lint without fetching the definition modules crate lines name; an addon naming one is refused")
	return cmd
}

// NewAddonPlanCommand plans an addon enable. It reads the cluster only for
// an addon named from the registries, or to fetch a crate the addon imports
// and passes parameters.
func NewAddonPlanCommand(c common.Args) *cobra.Command {
	var version string
	var offline bool
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "plan an addon enable",
		Long: "show what enabling an addon installs and requires for the given parameters. " +
			"An addon already installed is planned with the parameters it was enabled with, those given overriding them. " +
			"An addon named, not a directory, is read from the cluster's addon registries, " +
			"and a crate the addon imports and passes parameters is fetched from the cluster's crate registries to check them.",
		Example: `  Plan an addon directory:
	vela addon plan <your-local-addon-path> <my-parameter-of-addon>=<my-value>
  Plan an addon from the registries:
	vela addon plan <addon-name> --version <addon-version>`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			addonArgs, err := parseAddonArgsToMap(args[1:])
			if err != nil {
				return err
			}
			// Planning renders the addon offline, never with CUE packages from the current cluster.
			cuex.EnableExternalPackageForDefaultCompiler = false
			ctx := cmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			pkg, err := loadAddonToPlan(ctx, c, args[0], version)
			if err != nil {
				return err
			}
			if !offline {
				addonArgs = withInstalledParameters(ctx, c, pkg.Name, addonArgs, cmd.ErrOrStderr())
			}
			planned, err := pkgaddon.PlanFor(ctx, pkg, addonArgs)
			if err != nil {
				return err
			}
			unchecked, err := pkgaddon.CheckImportedCrateParameters(ctx, planned, crateFetcher(offline, c.GetClient))
			if err != nil {
				return err
			}
			cmd.Println(strings.Join(pkgaddon.DescribePlan(planned.Plan, pkgaddon.PlanView{Conditions: pkg.Conditions}), "\n"))
			if len(unchecked) > 0 {
				cmd.Printf("Note: --%s fetches no crates, so the parameters of crate %s are checked when the addon is enabled\n", offlineFlag, strings.Join(unchecked, ", "))
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&version, "version", "v", "", "specify the addon version to plan, for an addon read from the registries")
	cmd.Flags().BoolVar(&offline, offlineFlag, false, "plan without fetching the crates the addon imports, whose parameters are checked when the addon is enabled, or reading the parameters an installed addon was enabled with")
	return cmd
}

// withInstalledParameters is args over the parameters addon name was enabled
// with, as enable and upgrade merge them, or args alone when the addon is
// not installed. Planning goes ahead without a cluster, so one it cannot
// read is reported to errOut and args used alone.
func withInstalledParameters(ctx context.Context, c common.Args, name string, args map[string]interface{}, errOut io.Writer) map[string]interface{} {
	k8sClient, err := c.GetClient()
	if err == nil {
		var merged map[string]interface{}
		if merged, err = pkgaddon.MergeAddonInstallArgs(ctx, k8sClient, name, args); err == nil {
			return merged
		}
	}
	fmt.Fprintf(errOut, "Could not read the installed parameters of addon %s, planning with those given: %v\n", name, err)
	return args
}

// loadAddonToPlan reads the addon in the directory addonOrDir, or the addon
// it names from the cluster's registries.
func loadAddonToPlan(ctx context.Context, c common.Args, addonOrDir, version string) (*pkgaddon.InstallPackage, error) {
	if file, err := os.Stat(addonOrDir); err == nil {
		if !file.IsDir() {
			return nil, fmt.Errorf("%s is not addon dir", addonOrDir)
		}
		abs, err := filepath.Abs(addonOrDir)
		if err != nil {
			return nil, errors.Wrapf(err, "directory %s is invalid", addonOrDir)
		}
		if pkgaddon.HasGoDefFolder(abs) {
			noticeModuleCodeRuns(cmdutil.NewDefaultIOStreams(), filepath.Join(abs, "godef"), "")
		}
		return pkgaddon.PrepareLocalInstallPackage(ctx, filepath.Base(abs), abs, false)
	}
	if filepath.IsAbs(addonOrDir) || strings.HasPrefix(addonOrDir, ".") || strings.HasSuffix(addonOrDir, "/") {
		return nil, fmt.Errorf("addon directory %s not found in local file system", addonOrDir)
	}
	registryName, name, err := splitSpecifyRegistry(addonOrDir)
	if err != nil {
		return nil, err
	}
	k8sClient, err := c.GetClient()
	if err != nil {
		return nil, err
	}
	registries, err := pkgaddon.NewRegistryDataStore(k8sClient).ListRegistries(ctx)
	if err != nil {
		return nil, err
	}
	for _, r := range registries {
		if registryName != "" && r.Name != registryName {
			continue
		}
		pkg, err := pkgaddon.LoadInstallPackage(ctx, k8sClient, r, nil, name, version)
		if errors.Is(err, pkgaddon.ErrNotExist) || errors.Is(err, pkgaddon.ErrFetch) {
			continue
		}
		return pkg, err
	}
	return nil, fmt.Errorf("addon: %s not found in all candidate registries", name)
}

func splitSpecifyRegistry(name string) (string, string, error) {
	res := strings.Split(name, "/")
	switch len(res) {
	case 2:
		return res[0], res[1], nil
	case 1:
		return "", res[0], nil
	default:
		return "", "", fmt.Errorf("invalid addon name, you should specify name only  <addonName>  or with registry as prefix <registryName>/<addonName>")
	}
}

func checkUninstallFromClusters(ctx context.Context, k8sClient client.Client, addonName string, args map[string]interface{}) error {
	status, err := pkgaddon.GetAddonStatus(ctx, k8sClient, addonName)
	if err != nil {
		return fmt.Errorf("failed to check addon status: %w", err)
	}
	if status.AddonPhase == statusDisabled {
		return nil
	}
	if _, ok := args["clusters"]; !ok {
		return nil
	}
	cList, ok := args["clusters"].([]interface{})
	if !ok {
		return fmt.Errorf("clusters parameter must be a list of string")
	}

	clusters := map[string]struct{}{}
	for _, c := range cList {
		clusterName := c.(string)
		clusters[clusterName] = struct{}{}
	}
	var disableClusters, installedClusters []string
	for c := range status.Clusters {
		if _, ok := clusters[c]; !ok {
			disableClusters = append(disableClusters, c)
		}
		installedClusters = append(installedClusters, c)
	}
	if len(disableClusters) == 0 {
		return nil
	}
	fmt.Println(color.New(color.FgRed).Sprintf("'%s' addon was currently installed on clusters %s, but this operation will uninstall from these clusters: %s \n", addonName, generateClustersInfo(installedClusters), generateClustersInfo(disableClusters)))
	input := NewUserInput()
	if !input.AskBool("Do you want to continue?", &UserInputOptions{AssumeYes: false}) {
		return fmt.Errorf("operation abort")
	}
	return nil
}

func generateClustersInfo(clusters []string) string {
	ret := "["
	for i, cluster := range clusters {
		ret += cluster
		if i < len(clusters)-1 {
			ret += ","
		}
	}
	ret += "]"
	return ret
}

// formatRenderDrift describes how the cluster has changed since addon name
// last rendered, and nothing when it has not.
func formatRenderDrift(name string, status pkgaddon.Status) string {
	if status.RenderDriftError != "" {
		return fmt.Sprintf("Could not compare the cluster with the one addon %s rendered against: %s\n", name, tb(status.RenderDriftError))
	}
	d := status.RenderDrift
	if d == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(color.New(color.FgHiBlue).Sprint("==> ") + color.New(color.Bold).Sprintln("Rendered against an older cluster"))
	for _, c := range d.Changes {
		b.WriteString("  " + c.String() + "\n")
	}
	b.WriteString("The plan is unaffected: applying the cluster as it is now only re-renders the templates.\n")
	if d.Unmet != "" {
		b.WriteString("The next render fails: " + d.Unmet + "\n")
	}
	if len(d.AppliesAt) > 0 {
		b.WriteString("It applies at:\n")
		for _, a := range d.AppliesAt {
			b.WriteString("  - " + describeRenderTrigger(name, a) + "\n")
		}
	}
	return b.String()
}

// describeRenderTrigger words a change that renders addon name again in the
// CLI's terms.
func describeRenderTrigger(name string, t pkgaddon.RenderTrigger) string {
	var owner, ns, app string
	if t.Application != nil {
		ns, app = t.Application.Namespace, t.Application.Name
		owner = ns + "/" + app
	}
	switch t.Kind {
	case pkgaddon.TriggerAddonUpgrade:
		return fmt.Sprintf("the next `vela addon upgrade %s`", name)
	case pkgaddon.TriggerAddonEnableChangedParameters:
		return fmt.Sprintf("the next `vela addon enable %s` with changed parameters", name)
	case pkgaddon.TriggerComponentChange:
		return fmt.Sprintf("the next change to the addon component of Application %s, such as a version upgrade or a parameter change", owner)
	case pkgaddon.TriggerApplicationRestart:
		return fmt.Sprintf("a restart of Application %s (`vela workflow restart %s -n %s`)", owner, app, ns)
	case pkgaddon.TriggerDefinitionChange:
		return fmt.Sprintf("the next change to a definition Application %s uses, since it follows definition changes (%s, or vela-core's --application-default-auto-update), such as a vela-core upgrade that ships a new addon ComponentDefinition", owner, oam.AnnotationAutoUpdate)
	default:
		return string(t.Kind)
	}
}

// formatRecordedPlan is the plan the addon Application app was last enabled
// or upgraded with; empty when it records none.
func formatRecordedPlan(app *v1beta1.Application) (string, error) {
	plan, err := pkgaddon.ReadPlan(app)
	if err != nil || plan == nil {
		return "", err
	}
	out := color.New(color.FgHiBlue).Sprint("==> ") + color.New(color.Bold).Sprintln("Plan")
	for _, l := range pkgaddon.DescribePlan(plan, pkgaddon.PlanView{})[1:] {
		out += l + "\n"
	}
	return out, nil
}

// enableReport is what enable prints after the addon is enabled: the
// definitions it still holds pending, then those it keeps deprecated.
// Neither stops the enable, so a failure to read one is printed as such.
func enableReport(ctx context.Context, cli client.Client, name string, errOut io.Writer) string {
	var out string
	if pending, err := pkgaddon.PendingDefinitionsOf(ctx, cli, addonutil.Addon2AppName(name)); err != nil {
		fmt.Fprintf(errOut, "Could not list the pending definitions of addon %s: %v\n", name, err)
	} else {
		out += formatPendingDefinitions(name, pending)
	}
	if deprecated, err := deprecatedDefinitionsReport(ctx, cli, name); err != nil {
		fmt.Fprintf(errOut, "Could not list the deprecated definitions of addon %s: %v\n", name, err)
	} else {
		out += deprecated
	}
	return out
}

// formatPendingDefinitions lists the definitions an enable holds until the
// addon's workflow succeeds; empty when there are none.
func formatPendingDefinitions(name string, defs []pkgaddon.DefinitionRef) string {
	if len(defs) == 0 {
		return ""
	}
	out := color.New(color.Bold).Sprintf("Definitions held until addon %s's workflow succeeds", name) +
		" (other Applications cannot use them yet; \"vela def list\" shows them PENDING, with the reason in " + oam.AnnotationAddonPendingReason + "):\n"
	for _, d := range defs {
		out += fmt.Sprintf("  %s %s\n", d.Kind, d.Name)
	}
	return out
}

// deprecatedDefinitionsReport is formatDeprecatedDefinitions for the
// definitions addon name keeps deprecated on the cluster.
func deprecatedDefinitionsReport(ctx context.Context, cli client.Client, name string) (string, error) {
	deprecated, err := pkgaddon.DeprecatedDefinitionsOf(ctx, cli, addonutil.Addon2AppName(name))
	if err != nil {
		return "", err
	}
	return formatDeprecatedDefinitions(deprecated), nil
}

// formatDeprecatedDefinitions lists the definitions an upgrade of the addon
// deprecated, then the crate definitions its crate Applications keep, with
// who still uses them; empty when there are none.
func formatDeprecatedDefinitions(defs []pkgaddon.DeprecatedDefinition) string {
	var own, crates string
	for _, d := range defs {
		users := "unused"
		if len(d.UsedBy) > 0 {
			names := make([]string, len(d.UsedBy))
			for i, u := range d.UsedBy {
				names[i] = u.String()
			}
			users = "used by " + strings.Join(names, ", ")
		}
		line := fmt.Sprintf("  %s %s: left out by %s, %s\n", d.Kind, d.DisplayName(), oam.DefinitionLifecycle{By: d.By}.ByText(), users)
		if d.Type != "" {
			crates += line
		} else {
			own += line
		}
	}
	var out string
	if own != "" {
		out += color.New(color.Bold).Sprint("Deprecated definitions") + " (kept while in use; the next upgrade removes them once unused):\n" + own
	}
	if crates != "" {
		out += color.New(color.Bold).Sprint("Deprecated crate definitions") + " (kept while in use; the next upgrade removes them once unused):\n" + crates
	}
	return out
}

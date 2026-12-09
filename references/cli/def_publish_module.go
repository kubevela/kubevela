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
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/spf13/cobra"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/oam-dev/kubevela/apis/types"
	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/definition/goloader"
	"github.com/oam-dev/kubevela/pkg/utils"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

const modulePublishNameFlag = "name"

// modulePublishOptions holds the inputs of vela def publish-module. The
// registry target, credentials, force and dry run are a crate publish's.
type modulePublishOptions struct {
	// dir is a defkit Go module (it has a go.mod) or a directory of CUE and
	// YAML definitions.
	dir string
	// name is the module name; empty takes module.yaml's metadata.name.
	name string
	// version is the tag to publish; empty takes the Go module's own git tag.
	version string
	publish cratePublishOptions
}

// NewDefinitionPublishModuleCommand returns the vela def publish-module command.
func NewDefinitionPublishModuleCommand(c common.Args, ioStreams cmdutil.IOStreams) *cobra.Command {
	o := &modulePublishOptions{publish: newCratePublishOptions()}
	cmd := &cobra.Command{
		Use:   "publish-module <dir> [oci-ref]",
		Short: "Publish a definition module to an OCI registry or a Helm chart repository, for crate lines to install.",
		Long: `Publish a definition module as a Helm chart a crate line names as its source, to
an OCI registry or a ChartMuseum Helm chart repository. A git registry is
published to by tagging the repository.

<dir> is either a defkit Go module (it has a go.mod), compiled to CUE here as
gen-module does, or a directory of CUE and YAML definitions, copied as it is.
The artifact holds definitions/ and module.yaml. A crate line installs it with

  // v2/_version.cue
  apiVersion: "v2"
  source: {name: "kit-defs", version: "2.3.0", registry: "catalog"}

The registry is a configured crate or addon registry, so lines fetch it with
the same tokens their crate is fetched with. A published version is immutable.`,
		Example: `  Publish a defkit Go module at its git tag to the default registry:
	vela def publish-module ./kit-defs

  Publish a directory of CUE definitions to a named registry:
	vela def publish-module ./cue-defs --name kit-defs --version 2.3.0 --registry catalog

  Check the target and the definitions without pushing:
	vela def publish-module ./kit-defs --version 2.3.0 --dry-run`,
		Args: cobra.RangeArgs(1, 2),
		Annotations: map[string]string{
			types.TagCommandType:  types.TypeDefModule,
			types.TagCommandOrder: "6",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := setCratePublishPasswordFromStdin(cmd); err != nil {
				return err
			}
			o.dir = args[0]
			if len(args) == 2 {
				o.publish.ociRef = args[1]
			}
			flags := cmd.Flags()
			var err error
			for flag, into := range map[string]*string{
				modulePublishNameFlag:    &o.name,
				cratePublishVersionFlag:  &o.version,
				cratePublishRegistryFlag: &o.publish.registry,
				cratePublishUsernameFlag: &o.publish.username,
				addonPassword:            &o.publish.password,
			} {
				if *into, err = flags.GetString(flag); err != nil {
					return err
				}
			}
			if o.publish.force, err = flags.GetBool(cratePublishForceFlag); err != nil {
				return err
			}
			if o.publish.dryRun, err = flags.GetBool(cratePublishDryRunFlag); err != nil {
				return err
			}
			var cli client.Client
			if o.publish.ociRef == "" {
				if cli, err = c.GetClient(); err != nil {
					return err
				}
			}
			return o.run(cmd.Context(), cli, cmd.OutOrStdout())
		},
	}
	cmd.Flags().String(modulePublishNameFlag, "", "The module name. Empty takes metadata.name from the module.yaml in <dir>.")
	cmd.Flags().String(cratePublishVersionFlag, "", "The exact semver to publish. Empty takes a Go module's git tag.")
	cmd.Flags().String(cratePublishRegistryFlag, "", "The configured crate registry to publish to. Empty means the configured default.")
	cmd.Flags().Bool(cratePublishForceFlag, false, "Overwrite an already-published version.")
	cmd.Flags().Bool(cratePublishDryRunFlag, false, "Print the target reference and the definitions without pushing.")
	cmd.Flags().String(cratePublishUsernameFlag, "", "Registry username. Empty uses the docker credential chain.")
	cmd.Flags().String(addonPassword, "", "Registry password. Empty uses the docker credential chain.")
	cmd.Flags().Bool(addonPasswordStdin, false, "Read the registry password from stdin.")
	cmd.SetIn(ioStreams.In)
	cmd.SetOut(ioStreams.Out)
	return cmd
}

// run packages the module and publishes it. Nothing reaches a registry until
// every definition renders.
func (o *modulePublishOptions) run(ctx context.Context, cli client.Client, out io.Writer) error {
	if o.publish.registry != "" && o.publish.ociRef != "" {
		return fmt.Errorf("--%s cannot be combined with a positional OCI reference; pass one or the other", cratePublishRegistryFlag)
	}
	src, err := readModuleSource(ctx, o.dir)
	if err != nil {
		return err
	}
	name := o.name
	if name == "" {
		if name = src.name; name == "" {
			return fmt.Errorf("%s has no %s naming the module; pass --%s", o.dir, pkgcrate.ModuleFileName, modulePublishNameFlag)
		}
	}
	version := o.version
	if version == "" {
		if version = src.version; version == "" {
			return fmt.Errorf("%s has no git tag to publish it under; pass --%s", o.dir, cratePublishVersionFlag)
		}
	}
	artifact, err := pkgcrate.PackageModule(name, version, src.moduleYAML, src.definitions)
	if err != nil {
		return err
	}
	return o.publish.publish(ctx, cli, out, name, artifact.Tag, artifact.Annotations, artifact.Archive, "publish a new --version")
}

// moduleSource is what a module directory publishes.
type moduleSource struct {
	// name is module.yaml's metadata.name, empty without one.
	name string
	// version is a Go module's exact git tag, empty otherwise.
	version string
	// moduleYAML is the directory's module.yaml, nil without one.
	moduleYAML []byte
	// definitions are keyed by their slash-separated path under definitions/.
	definitions map[string][]byte
}

// readModuleSource reads dir as a defkit Go module when it has a go.mod,
// compiling each definition to CUE where gen-module writes it, and otherwise
// as a directory of CUE and YAML definitions at any depth.
func readModuleSource(ctx context.Context, dir string) (*moduleSource, error) {
	src := &moduleSource{definitions: map[string][]byte{}}
	data, err := os.ReadFile(filepath.Clean(filepath.Join(dir, pkgcrate.ModuleFileName)))
	switch {
	case err == nil:
		src.moduleYAML = data
		var meta struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		}
		if err := yaml.Unmarshal(data, &meta); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Join(dir, pkgcrate.ModuleFileName), err)
		}
		src.name = meta.Metadata.Name
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}

	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
		return src, readGoModule(ctx, dir, src)
	}
	return src, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if d.Name() == ".git" || utils.IsCUETestPath(rel, true) {
				return filepath.SkipDir
			}
			return nil
		}
		ext := filepath.Ext(rel)
		if rel == pkgcrate.ModuleFileName || utils.IsCUETestFile(rel) || (ext != ".cue" && ext != ".yaml" && ext != ".yml") {
			return nil
		}
		data, err := os.ReadFile(filepath.Clean(p))
		if err != nil {
			return err
		}
		src.definitions[rel] = data
		return nil
	})
}

// readGoModule compiles the defkit Go module in dir into src.
func readGoModule(ctx context.Context, dir string, src *moduleSource) error {
	noticeModuleCodeRuns(cmdutil.NewDefaultIOStreams(), dir, "")
	module, err := goloader.LoadModule(ctx, dir, goloader.DefaultModuleLoadOptions())
	if err != nil {
		return fmt.Errorf("load module %s: %w", dir, err)
	}
	var failed []string
	for _, result := range module.Definitions {
		if result.Error != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", result.Definition.FilePath, result.Error))
			continue
		}
		src.definitions[moduleCUEPath(result.Definition)] = []byte(result.CUE)
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d definitions failed to compile:\n  %s", len(failed), strings.Join(failed, "\n  "))
	}
	if v, err := semver.StrictNewVersion(strings.TrimPrefix(module.Version, "v")); err == nil {
		src.version = v.String()
	}
	return nil
}

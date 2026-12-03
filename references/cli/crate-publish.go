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
	"strings"

	"github.com/spf13/cobra"
	"sigs.k8s.io/controller-runtime/pkg/client"

	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	"github.com/oam-dev/kubevela/pkg/crate/defkitcrate"
	pkgcomponent "github.com/oam-dev/kubevela/pkg/registry/component"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

const (
	cratePublishRegistryFlag = "registry"
	cratePublishVersionFlag  = "version"
	cratePublishForceFlag    = "force"
	cratePublishDryRunFlag   = "dry-run"
	cratePublishUsernameFlag = "username"
)

// cratePublishOptions holds the resolved inputs of vela crate publish. The
// push and tagExists seams are wired to pkg/addon in production and replaced
// in tests, so no test needs a registry.
type cratePublishOptions struct {
	// dir is the crate source tree to package and publish.
	dir string
	// ociRef is the positional OCI or ECR reference to publish to, taking
	// precedence over registry when set.
	ociRef string
	// registry is the name of a configured crate registry to publish to.
	// Empty means the configured default registry.
	registry string
	// version overrides the artifact tag. It never bypasses version
	// immutability: the existence check runs against this tag too.
	version string
	// username overrides the registry username when non-empty.
	username string
	// password overrides the registry password when non-empty.
	password string
	// force skips the tag-existence check and publishes unconditionally.
	force bool
	// dryRun prints the target reference and annotations without pushing.
	dryRun bool

	// push publishes the packaged archive. Wired to pkgaddon.PushOCIChart in
	// production.
	push func(ctx context.Context, reg pkgaddon.Registry, name, version string, archive []byte) error
	// tagExists reports whether a tag is already published. Wired to
	// pkgaddon.OCIChartTagExists in production.
	tagExists func(ctx context.Context, reg pkgaddon.Registry, name, tag string) (bool, error)
	// pushChart uploads the archive to a Helm chart repository. Wired to
	// pkgaddon.PushChartRepository in production.
	pushChart func(ctx context.Context, reg pkgaddon.Registry, name, version string, archive []byte, force bool) error
	// chartExists reports whether a chart repository's index lists a
	// version. Wired to pkgcomponent.ChartRepositoryVersionExists in
	// production.
	chartExists func(ctx context.Context, reg pkgaddon.Registry, name, version string) (bool, error)
}

// newCratePublishOptions wires the publish seams to pkg/addon.
func newCratePublishOptions() cratePublishOptions {
	return cratePublishOptions{
		push:        pkgaddon.PushOCIChart,
		tagExists:   pkgaddon.OCIChartTagExists,
		pushChart:   pkgaddon.PushChartRepository,
		chartExists: pkgcomponent.ChartRepositoryVersionExists,
	}
}

// NewCratePublishCommand returns the vela crate publish command.
func NewCratePublishCommand(c common.Args, ioStreams cmdutil.IOStreams) *cobra.Command {
	o := new(cratePublishOptions)
	*o = newCratePublishOptions()
	cmd := &cobra.Command{
		Use:   "publish <dir> [oci-ref]",
		Short: "Publish a crate to an OCI registry or a Helm chart repository.",
		Long:  "Validate a crate source tree and publish it as a Helm chart versioned from its own version, to an OCI registry or a ChartMuseum Helm chart repository. A git registry is published to by tagging the repository, and an OSS bucket by uploading the crate. A published version is immutable: change the crate, bump version in _crate.cue, publish again. Test files (*_test.cue, and the crate's top-level tests/ folder) stay with the source. A DefKit crate (type: \"defkit\" in _crate.cue) has each line's Go compiled to CUE on this machine and is published as an ordinary CUE crate, without its Go.",
		Example: `  Publish to the configured default registry:
	vela crate publish ./crates/s3

  Publish to a named registry:
	vela crate publish ./crates/s3 --registry ecr

  Publish to a ChartMuseum chart repository added as a crate or addon registry:
	vela crate publish ./crates/s3 --registry museum

  Publish straight to an ECR repository prefix:
	vela crate publish ./crates/s3 123456789012.dkr.ecr.us-west-2.amazonaws.com/crates

  Check the target and the annotations without pushing:
	vela crate publish ./crates/s3 --registry ecr --dry-run

  Republish a release candidate over itself while iterating:
	vela crate publish ./crates/s3 --registry ecr --version 1.1.0-rc1 --force`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := setCratePublishPasswordFromStdin(cmd); err != nil {
				return err
			}
			o.dir = args[0]
			if len(args) == 2 {
				o.ociRef = args[1]
			}
			var err error
			if o.registry, err = cmd.Flags().GetString(cratePublishRegistryFlag); err != nil {
				return err
			}
			if o.version, err = cmd.Flags().GetString(cratePublishVersionFlag); err != nil {
				return err
			}
			if o.username, err = cmd.Flags().GetString(cratePublishUsernameFlag); err != nil {
				return err
			}
			if o.password, err = cmd.Flags().GetString(addonPassword); err != nil {
				return err
			}
			if o.force, err = cmd.Flags().GetBool(cratePublishForceFlag); err != nil {
				return err
			}
			if o.dryRun, err = cmd.Flags().GetBool(cratePublishDryRunFlag); err != nil {
				return err
			}

			var cli client.Client
			if o.ociRef == "" {
				if cli, err = c.GetClient(); err != nil {
					return err
				}
			}
			return o.run(cmd.Context(), cli, cmd.OutOrStdout())
		},
	}
	cmd.Flags().String(cratePublishRegistryFlag, "", "The configured crate registry to publish to. Empty means the configured default.")
	cmd.Flags().String(cratePublishVersionFlag, "", "Override the artifact tag. Must be semver, and does not bypass version immutability. The crate's own version in _crate.cue is unchanged inside the artifact.")
	cmd.Flags().Bool(cratePublishForceFlag, false, "Overwrite an already-published version.")
	cmd.Flags().Bool(cratePublishDryRunFlag, false, "Print the target reference, tag, and annotations without pushing.")
	cmd.Flags().String(cratePublishUsernameFlag, "", "Registry username. Empty uses the docker credential chain.")
	cmd.Flags().String(addonPassword, "", "Registry password. Empty uses the docker credential chain.")
	cmd.Flags().Bool(addonPasswordStdin, false, "Read the registry password from stdin.")
	cmd.SetIn(ioStreams.In)
	cmd.SetOut(ioStreams.Out)
	return cmd
}

func setCratePublishPasswordFromStdin(cmd *cobra.Command) error {
	passwordStdin, err := cmd.Flags().GetBool(addonPasswordStdin)
	if err != nil {
		return err
	}
	if !passwordStdin {
		return nil
	}
	value, err := readPasswordFromStdin(cmd, cmd.Flags().Changed(addonPassword), "registry")
	if err != nil {
		return err
	}
	return cmd.Flags().Set(addonPassword, value)
}

// run validates the tree, resolves the target registry, and publishes.
// Nothing reaches a registry until the crate parses and the target is known
// to be one publish can push to.
func (o *cratePublishOptions) run(ctx context.Context, cli client.Client, out io.Writer) error {
	if o.registry != "" && o.ociRef != "" {
		return fmt.Errorf("--%s cannot be combined with a positional OCI reference; pass one or the other", cratePublishRegistryFlag)
	}

	// vela-core builds no Go, so a DefKit crate is compiled here.
	dir, compiled, cleanup, err := defkitcrate.BuildTemp(ctx, o.dir)
	if err != nil {
		return err
	}
	defer cleanup()
	if len(compiled) > 0 {
		fmt.Fprintf(out, "Compiled %d DefKit definitions: %s\n", len(compiled), strings.Join(compiled, ", "))
	}
	artifact, err := pkgcrate.PackageCrate(dir, o.version)
	if err != nil {
		return err
	}
	if artifact.Tag != artifact.Crate.Version {
		fmt.Fprintf(out, "Warning: publishing tag %s while %s/_crate.cue still declares version %s; the crate's declared version is unchanged inside the artifact\n",
			artifact.Tag, o.dir, artifact.Crate.Version)
	}
	for _, w := range artifact.Crate.Warnings {
		fmt.Fprintf(out, "Warning: %s\n", w)
	}

	return o.publish(ctx, cli, out, artifact.Crate.Name, artifact.Tag, artifact.Annotations, artifact.Archive,
		fmt.Sprintf("bump version in %s/_crate.cue and publish again", o.dir))
}

// publish pushes an archive packaged as name at tag to the target registry,
// refusing to overwrite a published tag unless forced. bump says how to
// publish a new version instead.
func (o *cratePublishOptions) publish(ctx context.Context, cli client.Client, out io.Writer, name, tag string, annotations map[string]string, archive []byte, bump string) error {
	reg, err := o.resolveTarget(ctx, cli)
	if err != nil {
		return err
	}

	if reg.ChartRepositorySource() != nil {
		return o.publishChart(ctx, out, reg, name, tag, annotations, archive, bump)
	}
	ref, err := pkgaddon.OCIChartRef(reg, name, tag)
	if err != nil {
		return err
	}
	if o.dryRun {
		printWouldPublish(out, ref, annotations)
		return nil
	}

	if !o.force {
		exists, err := o.tagExists(ctx, reg, name, tag)
		if err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("%s is already published; %s, or pass --%s to overwrite",
				ref, bump, cratePublishForceFlag)
		}
	}

	if err := o.push(ctx, reg, name, tag, archive); err != nil {
		return publishError(ref, bump, err)
	}
	fmt.Fprintf(out, "Published %s\n", ref)
	return nil
}

// publishChart uploads an archive to a ChartMuseum Helm chart repository, the
// way vela addon push does.
func (o *cratePublishOptions) publishChart(ctx context.Context, out io.Writer, reg pkgaddon.Registry, name, tag string, annotations map[string]string, archive []byte, bump string) error {
	ref := strings.TrimSuffix(reg.Helm.URL, "/") + "/charts/" + name + "-" + tag + ".tgz"
	if o.dryRun {
		printWouldPublish(out, ref, annotations)
		return nil
	}
	if !o.force {
		exists, err := o.chartExists(ctx, reg, name, tag)
		if err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("%s is already published; %s, or pass --%s to overwrite",
				ref, bump, cratePublishForceFlag)
		}
	}
	if err := o.pushChart(ctx, reg, name, tag, archive, o.force); err != nil {
		return fmt.Errorf("failed to publish %s: %w", ref, err)
	}
	fmt.Fprintf(out, "Published %s\n", ref)
	return nil
}

func printWouldPublish(out io.Writer, ref string, annotations map[string]string) {
	fmt.Fprintf(out, "Would publish %s\n", ref)
	for _, key := range sortedAnnotationKeys(annotations) {
		fmt.Fprintf(out, "  %s: %s\n", key, annotations[key])
	}
}

// resolveTarget returns the registry to publish to: the positional OCI
// reference when given, otherwise the named or default configured registry,
// which requires a cluster. A registry publish cannot push to is rejected
// here, before any network call.
func (o *cratePublishOptions) resolveTarget(ctx context.Context, cli client.Client) (pkgaddon.Registry, error) {
	if o.ociRef != "" {
		if (o.username == "") != (o.password == "") {
			return pkgaddon.Registry{}, fmt.Errorf("OCI registry username and password must be supplied together; omit both for anonymous access")
		}
		return pkgaddon.Registry{
			Name: o.ociRef,
			// A positional reference is by definition an OCI target, stored as
			// the Helm source every registry record now uses. It is kept exactly
			// as typed -- oci://, http:// for a registry without TLS, or a bare
			// ECR host -- all three of which OCIChartSource accepts.
			Helm: &pkgaddon.HelmSource{URL: o.ociRef, Username: o.username, Token: o.password},
		}, nil
	}
	if cli == nil {
		return pkgaddon.Registry{}, fmt.Errorf("publishing to a configured registry needs cluster access; pass an OCI reference to publish without a cluster")
	}
	reg, err := pkgcrate.ResolveRegistry(ctx, pkgcrate.NewStore(cli), o.registry)
	if err != nil {
		return pkgaddon.Registry{}, err
	}
	if err := refuseUnwritable(reg); err != nil {
		return pkgaddon.Registry{}, err
	}
	if reg.ChartRepositorySource() != nil {
		if o.username != "" {
			reg.Helm.Username = o.username
		}
		if o.password != "" {
			reg.Helm.Password = o.password
		}
		return reg, nil
	}
	oci := reg.OCIChartSource()
	if oci == nil {
		return pkgaddon.Registry{}, fmt.Errorf("crate registry %q is a %s source; vela crate publish supports OCI registries and Helm chart repositories only",
			reg.Name, pkgcrate.SourceTypeName(reg))
	}
	if o.username != "" {
		oci.Username = o.username
	}
	if o.password != "" {
		oci.Token = o.password
	}
	return reg, nil
}

// refuseUnwritable refuses a registry publish cannot push to, naming how a
// package is published there instead.
func refuseUnwritable(reg pkgaddon.Registry) error {
	if kind := pkgcomponent.GitFamilySource(reg); kind != "" {
		dir := "<name>"
		if path := gitFamilyPath(reg); path != "" {
			dir = path + "/<name>"
		}
		tagFormat := ""
		if reg.Git != nil {
			tagFormat = reg.Git.TagFormat
		}
		return fmt.Errorf("registry %q is a %s repository; publish to it by tagging the repository "+
			"at the commit holding %s as %s, vela crate publish pushes to OCI registries and Helm chart repositories only",
			reg.Name, kind, dir, pkgcomponent.PackageTag(tagFormat, "<name>", "<version>"))
	}
	if reg.OSS != nil {
		dir := "<name>"
		if reg.OSS.Path != "" {
			dir = strings.TrimSuffix(reg.OSS.Path, "/") + "/<name>"
		}
		return fmt.Errorf("registry %q is an OSS bucket; upload the crate to %s in it, vela crate publish pushes to OCI registries and Helm chart repositories only",
			reg.Name, dir)
	}
	return nil
}

// gitFamilyPath is the directory a git-family registry keeps packages under.
func gitFamilyPath(reg pkgaddon.Registry) string {
	switch {
	case reg.Git != nil:
		return reg.Git.Path
	case reg.Gitee != nil:
		return reg.Gitee.Path
	case reg.Gitlab != nil:
		return reg.Gitlab.Path
	}
	return ""
}

// publishError turns a registry rejection into a message naming the fix. ECR
// creates no repository on push, and an IMMUTABLE repository refuses a tag
// move no matter what the client asks for.
func publishError(ref, bump string, err error) error {
	switch {
	case pkgaddon.IsOCIRepositoryNotFound(err):
		return fmt.Errorf("the repository for %s does not exist; create it in the registry first (ECR does not create repositories on push): %w", ref, err)
	case pkgaddon.IsOCITagImmutable(err):
		return fmt.Errorf("%s cannot be overwritten because the repository rejects tag changes; %s: %w", ref, bump, err)
	default:
		return fmt.Errorf("failed to publish %s: %w", ref, err)
	}
}

// sortedAnnotationKeys returns the annotation keys in sorted order so dry-run
// output is stable.
func sortedAnnotationKeys(annotations map[string]string) []string {
	keys := make([]string, 0, len(annotations))
	for key := range annotations {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

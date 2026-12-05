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
	"context"
	"fmt"
	"io"
	"net/url"

	"github.com/gosuri/uitable"
	"github.com/pkg/errors"
	"github.com/spf13/cobra"

	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	"github.com/oam-dev/kubevela/pkg/utils"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

const (
	addonRegistryType  = "type"
	addonEndpoint      = "endpoint"
	addonOssBucket     = "bucket"
	addonPath          = "path"
	addonGitToken      = "gitToken"
	addonOssType       = "OSS"
	addonGitType       = "git"
	addonGiteeType     = "gitee"
	addonGitlabType    = "gitlab"
	addonHelmType      = "helm"
	addonOCIType       = "oci"
	addonUsername      = "username"
	addonPassword      = "password"
	addonPasswordStdin = "password-stdin"
	// only gitlab registry need set this flag
	addonRepoName            = "gitlabRepoName"
	addonHelmInsecureSkipTLS = "insecureSkipTLS"
)

// NewAddonRegistryCommand return an addon registry command
func NewAddonRegistryCommand(c common.Args, ioStreams cmdutil.IOStreams) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "registry",
		Short: "Manage addon registry.",
		Long:  "Manage addon registry.",
	}
	cmd.AddCommand(
		NewAddAddonRegistryCommand(c, ioStreams),
		NewListAddonRegistryCommand(c, ioStreams),
		NewUpdateAddonRegistryCommand(c, ioStreams),
		NewDeleteAddonRegistryCommand(c, ioStreams),
		NewGetAddonRegistryCommand(c, ioStreams),
	)
	return cmd
}

// NewAddAddonRegistryCommand return an addon registry create command
func NewAddAddonRegistryCommand(c common.Args, ioStreams cmdutil.IOStreams) *cobra.Command {
	return newAddAddonRegistryCommand(c, ioStreams, func(registry pkgaddon.VersionedRegistry) error {
		_, err := registry.ListAddon()
		return err
	})
}

func newAddAddonRegistryCommand(c common.Args, ioStreams cmdutil.IOStreams, listAddons func(pkgaddon.VersionedRegistry) error) *cobra.Command {
	var allowUnverified bool
	cmd := &cobra.Command{
		Use:   "add",
		Short: "Add an addon registry.",
		Long:  "Add an addon registry.",
		Example: `add a helm repo registry: vela addon registry add --type=helm my-repo --endpoint=<URL>
add a github registry: vela addon registry add my-repo --type git --endpoint=<URL> --path=<path> --gitToken=<git token>
add a specified github registry: vela addon registry add my-repo --type git --endpoint=https://github.com/kubevela/catalog --path=addons --gitToken=<git token>
add a gitlab registry: vela addon registry add my-repo --type gitlab --endpoint=<URL> --gitlabRepoName=<repoName> --path=<path> --gitToken=<git token>
add a specified gitlab registry: vela addon registry add my-repo --type gitlab --endpoint=http://gitlab.xxx.com/xxx/catalog --path=addons --gitlabRepoName=catalog --gitToken=<git token>
add an OCI registry: printf '%s' "$REGISTRY_PASSWORD" | vela addon registry add my-repo --type oci --endpoint=oci://<registry>/<repo> --username=<user> --password-stdin
add a private ECR registry: aws ecr get-login-password --region <region> | vela addon registry add ecr --type oci --endpoint=oci://<acct>.dkr.ecr.<region>.amazonaws.com/addon --username=AWS --password-stdin`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := setRegistryPasswordFromStdin(cmd); err != nil {
				return err
			}
			registry, err := getRegistryFromArgs(cmd, args)
			if err != nil {
				return err
			}
			var unverified bool
			if registry.Helm != nil {
				versionedRegistry, err := pkgaddon.NewVersionedRegistry(registry.Name, registry.Helm)
				if err != nil {
					return fmt.Errorf("fail to add registry %s: %w", registry.Name, err)
				}
				// A freshly created OCI registry has no catalog to enumerate yet,
				// which is a valid empty source rather than a broken one.
				if err := listAddons(versionedRegistry); err != nil && !errors.Is(err, pkgaddon.ErrOCICatalogAbsent) {
					username, secret := registry.Helm.Credential()
					if !errors.Is(err, pkgaddon.ErrGHCRCatalogUnverified) || username != "" || secret != "" {
						return fmt.Errorf("fail to add registry %s: %w", registry.Name, err)
					}
					if !allowUnverified {
						return fmt.Errorf("fail to add registry %s: %w. Use --allow-unverified to save this GHCR registry without catalog verification when no credentials are configured", registry.Name, err)
					}
					unverified = true
				}
			}
			if err := validateReadableEndpoint(*registry); err != nil {
				return fmt.Errorf("fail to add registry %s: %w", registry.Name, err)
			}
			if err := addAddonRegistry(context.Background(), c, *registry); err != nil {
				return err
			}
			if unverified {
				cmd.PrintErrf("Saved registry %q, but GHCR catalog access could not be verified. Listing addons from this registry still requires catalog access.\n", registry.Name)
			}
			return nil
		},
	}
	useIOStreamsInput(cmd, ioStreams)
	if ioStreams.ErrOut != nil {
		cmd.SetErr(ioStreams.ErrOut)
	}
	parseArgsFromFlag(cmd)
	cmd.Flags().BoolVar(&allowUnverified, "allow-unverified", false, "save a GHCR registry without configured credentials even if addon catalog access cannot be verified")
	return cmd
}

// useIOStreamsInput points the command's input at the caller's stream.
//
// --password-stdin reads via cmd.InOrStdin(), which falls back to the
// process's os.Stdin unless the command has its own reader set. Without this,
// a caller that supplies input only through ioStreams.In (rather than real
// OS-level stdin, e.g. an in-process test or an embedding tool) would have
// that input silently ignored, and io.ReadAll would block waiting on a stdin
// that never receives it.
func useIOStreamsInput(cmd *cobra.Command, ioStreams cmdutil.IOStreams) {
	if ioStreams.In != nil {
		cmd.SetIn(ioStreams.In)
	}
}

// NewGetAddonRegistryCommand return an addon registry get command
func NewGetAddonRegistryCommand(c common.Args, _ cmdutil.IOStreams) *cobra.Command {
	return &cobra.Command{
		Use:     "get",
		Short:   "Get an addon registry.",
		Long:    "Get an addon registry.",
		Example: "vela addon registry get <registry name>",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return errors.New("must specify the registry name")
			}
			name := args[0]
			err := getAddonRegistry(context.Background(), c, name)
			if err != nil {
				return err
			}
			return nil
		},
	}
}

// NewListAddonRegistryCommand return an addon registry list command
func NewListAddonRegistryCommand(c common.Args, _ cmdutil.IOStreams) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List addon registries.",
		Long:    "List addon registries, then crate registries. Addons install from crate registries of the kinds addons read: OCI (oci://), Helm, OSS, Gitee and GitLab.",
		Example: "vela addon registry list",
		RunE: func(cmd *cobra.Command, args []string) error {
			return listAddonRegistry(context.Background(), c, cmd.OutOrStdout())
		},
	}
}

// NewUpdateAddonRegistryCommand return an addon registry update command
func NewUpdateAddonRegistryCommand(c common.Args, ioStreams cmdutil.IOStreams) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "update",
		Short:   "Update an addon registry.",
		Long:    "Update an addon registry.",
		Example: "vela addon registry update <registry-name> --type OSS --endpoint=<URL> --bucket=<bucket name>",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := setRegistryPasswordFromStdin(cmd); err != nil {
				return err
			}
			registry, err := getRegistryFromArgs(cmd, args)
			if err != nil {
				return err
			}
			if err := validateReadableEndpoint(*registry); err != nil {
				return fmt.Errorf("fail to update registry %s: %w", registry.Name, err)
			}
			return updateAddonRegistry(context.Background(), c, *registry)
		},
	}
	useIOStreamsInput(cmd, ioStreams)
	parseArgsFromFlag(cmd)
	return cmd
}

// NewDeleteAddonRegistryCommand return an addon registry delete command
func NewDeleteAddonRegistryCommand(c common.Args, _ cmdutil.IOStreams) *cobra.Command {
	return &cobra.Command{
		Use:     "delete",
		Short:   "Delete an addon registry",
		Long:    "Delete an addon registry",
		Example: "vela addon registry delete <registry-name>",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return errors.New("must specify the registry name")
			}
			name := args[0]
			err := deleteAddonRegistry(context.Background(), c, name)
			if err != nil {
				return err
			}
			return nil
		},
	}
}

func listAddonRegistry(ctx context.Context, c common.Args, out io.Writer) error {
	client, err := c.GetClient()
	if err != nil {
		return err
	}
	registries, err := pkgaddon.ListEveryRegistry(ctx, client, pkgaddon.AddonRegistries)
	if err != nil {
		return err
	}
	table := uitable.New()
	table.AddRow("Name", "Type", "URL", "Added As")
	for _, registry := range registries {
		repoType, repoURL, ok := addonRegistryTypeAndURL(registry)
		if !ok {
			continue
		}
		table.AddRow(registry.Name, repoType, utils.RedactURLUserinfo(repoURL), registry.AddedAs())
	}
	fmt.Fprintln(out, table.String())
	return nil
}

// addonRegistryTypeAndURL is how the list shows a registry's kind and URL;
// false skips an OSS endpoint that does not parse.
func addonRegistryTypeAndURL(registry pkgaddon.Registry) (string, string, bool) {
	switch {
	case registry.OSS != nil:
		u, err := url.Parse(registry.OSS.Endpoint)
		if err != nil {
			return "", "", false
		}
		if registry.OSS.Bucket == "" {
			return "OSS", u.String(), true
		}
		if u.Scheme == "" {
			u.Scheme = "https"
		}
		return "OSS", fmt.Sprintf("%s://%s.%s", u.Scheme, registry.OSS.Bucket, u.Host), true
	case registry.Git != nil && registry.AddedAs() == pkgaddon.CrateRegistries:
		return "git", registry.Git.URL, true
	case registry.Git != nil:
		return "git", fmt.Sprintf("%s/tree/master/%s", registry.Git.URL, registry.Git.Path), true
	case registry.Gitee != nil:
		return "gitee", fmt.Sprintf("%s/tree/master/%s", registry.Gitee.URL, registry.Gitee.Path), true
	case registry.Helm != nil:
		if registry.OCIChartSource() != nil {
			return "oci", registry.Helm.URL, true
		}
		return "helm", registry.Helm.URL, true
	case registry.Gitlab != nil:
		return "gitlab", registry.Gitlab.URL, true
	}
	return "", "", true
}

func getAddonRegistry(ctx context.Context, c common.Args, name string) error {
	client, err := c.GetClient()
	if err != nil {
		return err
	}
	ds := pkgaddon.NewRegistryDataStore(client)
	registry, err := ds.GetRegistry(ctx, name)
	if err != nil {
		return err
	}
	table := uitable.New()
	switch {
	case registry.OSS != nil:
		table.AddRow("NAME", "Type", "ENDPOINT", "BUCKET", "PATH")
		table.AddRow(registry.Name, "OSS", utils.RedactURLUserinfo(registry.OSS.Endpoint), registry.OSS.Bucket, registry.OSS.Path)
	case registry.Helm != nil:
		registryType := "Helm"
		if pkgaddon.IsOCIURL(registry.Helm.URL) {
			registryType = "OCI"
		}
		table.AddRow("NAME", "Type", "ENDPOINT")
		table.AddRow(registry.Name, registryType, utils.RedactURLUserinfo(registry.Helm.URL))
	case registry.Gitee != nil:
		table.AddRow("NAME", "Type", "ENDPOINT", "PATH")
		table.AddRow(registry.Name, "Gitee", utils.RedactURLUserinfo(registry.Gitee.URL), registry.Gitee.Path)
	case registry.Gitlab != nil:
		table.AddRow("NAME", "Type", "ENDPOINT", "REPOSITORY", "PATH")
		table.AddRow(registry.Name, "Gitlab", utils.RedactURLUserinfo(registry.Gitlab.URL), registry.Gitlab.Repo, registry.Gitlab.Path)
	case registry.Git != nil:
		table.AddRow("NAME", "Type", "ENDPOINT", "PATH")
		table.AddRow(registry.Name, "Git", utils.RedactURLUserinfo(registry.Git.URL), registry.Git.Path)
	default:
		table.AddRow("Name")
		table.AddRow(registry.Name)
	}
	fmt.Println(table.String())
	return nil
}

func deleteAddonRegistry(ctx context.Context, c common.Args, name string) error {
	client, err := c.GetClient()
	if err != nil {
		return err
	}
	ds := pkgaddon.NewRegistryDataStore(client)
	if err := ds.DeleteRegistry(ctx, name); err != nil {
		return err
	}
	fmt.Printf("Successfully delete an addon registry %s \n", name)
	return nil
}

// validateReadableEndpoint rejects a git or gitee registry whose endpoint the
// reader cannot use.
//
// Only the Helm branch was verified before storing, so git, gitee, gitlab and
// OSS registries were kept unverified. Building the reader is what `vela addon
// list` does, and for git and gitee it is offline construction with no request,
// so doing it here turns a registry that would fail at read time into an error
// at add time. Gitlab and OSS are left alone: building those readers dials out.
func validateReadableEndpoint(registry pkgaddon.Registry) error {
	var endpoint string
	switch {
	case registry.Git != nil:
		endpoint = registry.Git.URL
	case registry.Gitee != nil:
		endpoint = registry.Gitee.URL
	default:
		return nil
	}
	_, err := registry.BuildReader()
	if err == nil || errors.Is(err, pkgaddon.ErrUnsupportedGitEndpoint) || errors.Is(err, pkgaddon.ErrUnsupportedGiteeEndpoint) {
		// The unsupported-endpoint errors already quote the endpoint.
		return err
	}
	// A malformed URL or another HTTP host fails inside utils.Parse, whose
	// errors do not always name the address.
	return fmt.Errorf("endpoint %q: %w", endpoint, err)
}

func addAddonRegistry(ctx context.Context, c common.Args, registry pkgaddon.Registry) error {
	client, err := c.GetClient()
	if err != nil {
		return err
	}
	ds := pkgaddon.NewRegistryDataStore(client)
	if err := ds.AddRegistry(ctx, registry); err != nil {
		return err
	}
	fmt.Printf("Successfully add an addon registry %s \n", registry.Name)
	return nil
}

func updateAddonRegistry(ctx context.Context, c common.Args, registry pkgaddon.Registry) error {
	client, err := c.GetClient()
	if err != nil {
		return err
	}
	ds := pkgaddon.NewRegistryDataStore(client)
	if err := ds.UpdateRegistry(ctx, registry); err != nil {
		return err
	}
	fmt.Printf("Successfully update an addon registry %s \n", registry.Name)
	return nil
}

func parseArgsFromFlag(cmd *cobra.Command) {
	cmd.Flags().StringP(addonRegistryType, "", "", "specify the addon registry type")
	cmd.Flags().StringP(addonEndpoint, "", "", "specify the addon registry endpoint")
	cmd.Flags().StringP(addonOssBucket, "", "", "specify the OSS bucket name")
	cmd.Flags().StringP(addonPath, "", "", "specify the addon registry path, must be set when addons are not in root of registry")
	cmd.Flags().StringP(addonGitToken, "", "", "specify the github repo token")
	cmd.Flags().StringP(addonUsername, "", "", "specify the Helm or OCI addon registry username")
	cmd.Flags().StringP(addonPassword, "", "", "specify the Helm or OCI addon registry password")
	cmd.Flags().Bool(addonPasswordStdin, false, "read the Helm or OCI addon registry password from stdin")
	cmd.Flags().StringP(addonRepoName, "", "", "specify the gitlab addon registry repoName, must be set when registry is gitlab")
	cmd.Flags().BoolP(addonHelmInsecureSkipTLS, "", false,
		"specify the Helm addon registry skip tls verify")
}

func setRegistryPasswordFromStdin(cmd *cobra.Command) error {
	passwordStdin, err := cmd.Flags().GetBool(addonPasswordStdin)
	if err != nil {
		return err
	}
	if !passwordStdin {
		return nil
	}
	registryType, err := cmd.Flags().GetString(addonRegistryType)
	if err != nil {
		return err
	}
	// Only the Helm and OCI record types have a password field. For every other
	// type getRegistryFromArgs never reads the password flag, so reading stdin
	// here would consume the caller's piped secret and throw it away -- with the
	// registry created, unauthenticated, and no indication why. git, gitee, and
	// gitlab registries authenticate with --gitToken instead; OSS has no
	// credential flag at all, so it gets no such suggestion.
	if registryType != addonHelmType && registryType != addonOCIType {
		switch registryType {
		case addonGitType, addonGiteeType, addonGitlabType:
			return errors.Errorf("--%s is only supported for --type %s and --type %s; a %q registry has no password (use --%s)",
				addonPasswordStdin, addonHelmType, addonOCIType, registryType, addonGitToken)
		default:
			return errors.Errorf("--%s is only supported for --type %s and --type %s; a %q registry has no password",
				addonPasswordStdin, addonHelmType, addonOCIType, registryType)
		}
	}
	value, err := readPasswordFromStdin(cmd, cmd.Flags().Changed(addonPassword), "addon registry")
	if err != nil {
		return err
	}
	return cmd.Flags().Set(addonPassword, value)
}

func getRegistryFromArgs(cmd *cobra.Command, args []string) (*pkgaddon.Registry, error) {
	r := &pkgaddon.Registry{}
	if len(args) != 1 {
		return nil, errors.New("must specify the registry name")
	}
	r.Name = args[0]

	registryType, err := cmd.Flags().GetString(addonRegistryType)
	if err != nil {
		return nil, err
	}

	endpoint, err := cmd.Flags().GetString(addonEndpoint)
	if err != nil {
		return nil, err
	}
	if endpoint == "" {
		return nil, errors.New("addon registry must set --endpoint flag")
	}

	switch registryType {
	case addonOssType:
		r.OSS = &pkgaddon.OSSAddonSource{}

		r.OSS.Endpoint = endpoint
		bucket, err := cmd.Flags().GetString(addonOssBucket)
		if err != nil {
			return nil, err
		}
		r.OSS.Bucket = bucket
		path, err := cmd.Flags().GetString(addonPath)
		if err != nil {
			return nil, err
		}
		r.OSS.Path = path
	case addonGitType:
		r.Git = &pkgaddon.GitAddonSource{}
		r.Git.URL = endpoint
		path, err := cmd.Flags().GetString(addonPath)
		if err != nil {
			return nil, err
		}
		r.Git.Path = path
		token, err := cmd.Flags().GetString(addonGitToken)
		if err != nil {
			return nil, err
		}
		r.Git.Token = token
	case addonGiteeType:
		r.Gitee = &pkgaddon.GiteeAddonSource{}
		r.Gitee.URL = endpoint
		path, err := cmd.Flags().GetString(addonPath)
		if err != nil {
			return nil, err
		}
		r.Gitee.Path = path
		token, err := cmd.Flags().GetString(addonGitToken)
		if err != nil {
			return nil, err
		}
		r.Gitee.Token = token
	case addonGitlabType:
		r.Gitlab = &pkgaddon.GitlabAddonSource{}
		r.Gitlab.URL = endpoint
		path, err := cmd.Flags().GetString(addonPath)
		if err != nil {
			return nil, err
		}
		r.Gitlab.Path = path
		token, err := cmd.Flags().GetString(addonGitToken)
		if err != nil {
			return nil, err
		}
		r.Gitlab.Token = token
		gitLabRepoName, err := cmd.Flags().GetString(addonRepoName)
		if err != nil {
			return nil, err
		}
		r.Gitlab.Repo = gitLabRepoName
	case addonHelmType, addonOCIType:
		// Both spellings produce the same record. --type oci additionally asserts
		// the scheme, so a mistyped endpoint is caught here rather than failing
		// later as an opaque authentication error.
		if registryType == addonOCIType && !pkgaddon.IsOCIURL(endpoint) {
			return nil, errors.New("an OCI addon registry endpoint must use the oci:// scheme")
		}
		r.Helm = &pkgaddon.HelmSource{URL: endpoint}
		r.Helm.Username, err = cmd.Flags().GetString(addonUsername)
		if err != nil {
			return nil, err
		}
		password, err := cmd.Flags().GetString(addonPassword)
		if err != nil {
			return nil, err
		}
		// The scheme picks the credential field: an oci:// registry authenticates
		// with a token that is moved into a Secret, an http(s):// repository with
		// a password that stays in the ConfigMap.
		if pkgaddon.IsOCIURL(endpoint) {
			r.Helm.Token = password
			if (r.Helm.Username == "") != (r.Helm.Token == "") {
				return nil, errors.New("OCI registry username and password must be supplied together; omit both for anonymous access")
			}
		} else {
			r.Helm.Password = password
		}
		r.Helm.InsecureSkipTLS, err = cmd.Flags().GetBool(addonHelmInsecureSkipTLS)
		if err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("not support addon registry type")
	}
	return r, nil
}

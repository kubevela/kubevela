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
	"path"
	"strings"

	"github.com/gosuri/uitable"
	"github.com/pkg/errors"
	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/oam-dev/kubevela/apis/types"
	pkgaddon "github.com/oam-dev/kubevela/pkg/addon"
	pkgcrate "github.com/oam-dev/kubevela/pkg/crate"
	pkgcomponent "github.com/oam-dev/kubevela/pkg/registry/component"
	"github.com/oam-dev/kubevela/pkg/utils"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

const (
	crateRegistryTypeFlag          = "type"
	crateRegistryUsernameFlag      = "username"
	crateRegistryPasswordFlag      = "password"
	crateRegistryPasswordStdinFlag = "password-stdin"
	crateRegistryGitFlag           = "git"
	crateRegistryPathFlag          = "path"
	crateRegistryTokenFlag         = "token"
	crateRegistryTokenStdinFlag    = "token-stdin"
	crateRegistryTagFormatFlag     = "tag-format"

	crateOCIType  = "oci"
	crateHelmType = "helm"
	crateGitType  = "git"
)

// NewCrateCommand returns the vela crate command group. The publish and deploy
// subcommands attach to this same group.
func NewCrateCommand(c common.Args, order string, ioStreams cmdutil.IOStreams) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "crate",
		Short: "Manage KubeVela crates.",
		Long:  "Manage KubeVela crates and the registries they are published to and fetched from.",
		Annotations: map[string]string{
			types.TagCommandOrder: order,
			types.TagCommandType:  types.TypeExtension,
		},
	}
	cmd.AddCommand(NewCrateRegistryCommand(c, ioStreams), NewCratePublishCommand(c, ioStreams), NewCrateDeployCommand(c, ioStreams), NewCrateInitCommand(c, ioStreams), NewCrateListCommand(c, ioStreams), NewCrateDescribeCommand(c, ioStreams))
	return cmd
}

// NewCrateRegistryCommand returns the vela crate registry command group.
func NewCrateRegistryCommand(c common.Args, ioStreams cmdutil.IOStreams) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "registry",
		Short: "Manage crate registries.",
		Long:  "Manage the registries crates and definition modules are fetched from: OCI registries, Helm chart repositories and git repositories. A crate also names any addon registry. vela-core fetches only from configured registries.",
	}
	cmd.AddCommand(
		NewAddCrateRegistryCommand(c, ioStreams),
		NewUpdateCrateRegistryCommand(c, ioStreams),
		NewListCrateRegistryCommand(c, ioStreams),
		NewGetCrateRegistryCommand(c, ioStreams),
		NewDeleteCrateRegistryCommand(c, ioStreams),
	)
	return cmd
}

// NewAddCrateRegistryCommand returns the vela crate registry add command.
func NewAddCrateRegistryCommand(c common.Args, _ cmdutil.IOStreams) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "add NAME [URL | --git URL]",
		Short: "Add a crate registry.",
		Long: `Add a named crate registry: an OCI registry or a Helm chart repository that crates are published to and fetched from, or a git repository they are fetched from.

A crate names a crate registry or an addon registry, which are one list of names: a name in use in either cannot be added in the other. Where both hold a name, the crate registry is the one a crate reads.

In a Helm chart repository, a crate or a definition module is a chart in the repository's index at its version.

In a git registry, a crate or a definition module is the directory <path>/<name> at a tag. With the default tag format, {name}-{version}, one repository holds many packages, each tagged on its own (s3-1.2.0). With v{version}, every package in the repository is released together (v1.2.0), and a one-crate repository may keep its crate at <path> itself, the root when --path is unset: <path>/<name> is read when it exists, and <path> only when it does not. The fetch is shallow, at most 50 MiB, over https with the token if one is given, and reads no submodules or Git LFS content.`,
		Example: `  Add an OCI registry:
	vela crate registry add catalog oci://ghcr.io/kubevela/crates

  Add an OCI registry, reading the password from stdin:
	printf '%s' "$PASSWORD" | vela crate registry add ghcr oci://ghcr.io/org/crates --username robot --password-stdin

  Add a Helm chart repository, such as ChartMuseum:
	vela crate registry add museum https://charts.example.com/crates --type helm

  Add a git repository whose crates live under crates/ and are tagged <name>-<version>:
	vela crate registry add team --git https://github.com/org/platform.git --path crates

  Add a private one-crate repository tagged v<version>, reading the token from stdin:
	printf '%s' "$TOKEN" | vela crate registry add kit --git https://github.com/org/kit.git --tag-format 'v{version}' --token-stdin

  Re-adding an existing name overwrites it in place, same as vela addon registry add:
	vela crate registry add catalog oci://ghcr.io/org/fork`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := setCrateRegistryPasswordFromStdin(cmd); err != nil {
				return err
			}
			if err := setCrateRegistryTokenFromStdin(cmd); err != nil {
				return err
			}
			registry, err := crateRegistryFromArgs(cmd, args)
			if err != nil {
				return err
			}
			return addCrateRegistry(cmd.Context(), c, *registry, cmd.OutOrStdout())
		},
	}
	addCrateRegistryFlags(cmd)
	return cmd
}

// NewUpdateCrateRegistryCommand returns the vela crate registry update command.
func NewUpdateCrateRegistryCommand(c common.Args, _ cmdutil.IOStreams) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "update NAME [URL | --git URL]",
		Short: "Update a crate registry.",
		Long:  "Update an existing crate registry. Unlike \"add\", this fails if the registry does not already exist.",
		Example: `  Update a registry's URL:
	vela crate registry update catalog oci://ghcr.io/org/fork

  Update an OCI registry's credentials, reading the password from stdin:
	printf '%s' "$PASSWORD" | vela crate registry update ghcr oci://ghcr.io/org/crates --username robot --password-stdin`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := setCrateRegistryPasswordFromStdin(cmd); err != nil {
				return err
			}
			if err := setCrateRegistryTokenFromStdin(cmd); err != nil {
				return err
			}
			registry, err := crateRegistryFromArgs(cmd, args)
			if err != nil {
				return err
			}
			return updateCrateRegistry(cmd.Context(), c, *registry, cmd.OutOrStdout())
		},
	}
	addCrateRegistryFlags(cmd)
	return cmd
}

// addCrateRegistryFlags registers the flags the add command accepts.
func addCrateRegistryFlags(cmd *cobra.Command) {
	cmd.Flags().String(crateRegistryTypeFlag, "", "registry type, \"oci\", \"helm\" or \"git\"; oci inferred from oci:// and http:// when omitted")
	cmd.Flags().String(crateRegistryUsernameFlag, "", "username for an OCI registry or a Helm chart repository")
	cmd.Flags().String(crateRegistryPasswordFlag, "", "password for an OCI registry or a Helm chart repository")
	cmd.Flags().Bool(crateRegistryPasswordStdinFlag, false, "read the OCI registry or Helm chart repository password from stdin")
	cmd.Flags().String(crateRegistryGitFlag, "", "https URL of a git repository to fetch crates and modules from")
	cmd.Flags().String(crateRegistryPathFlag, "", "directory of a git registry holding a directory per package, or with --tag-format v{version} the crate itself; empty is the repository root")
	cmd.Flags().String(crateRegistryTokenFlag, "", "token for a git registry, sent over https")
	cmd.Flags().Bool(crateRegistryTokenStdinFlag, false, "read the git registry token from stdin")
	cmd.Flags().String(crateRegistryTagFormatFlag, pkgcomponent.GitTagNameVersion,
		fmt.Sprintf("how a git registry tags a package version: %q, or %q when the repository's packages are released together", pkgcomponent.GitTagNameVersion, pkgcomponent.GitTagVersion))
}

func setCrateRegistryTokenFromStdin(cmd *cobra.Command) error {
	tokenStdin, err := cmd.Flags().GetBool(crateRegistryTokenStdinFlag)
	if err != nil {
		return err
	}
	if !tokenStdin {
		return nil
	}
	value, err := readPasswordFromStdin(cmd, cmd.Flags().Changed(crateRegistryTokenFlag), "token")
	if err != nil {
		return err
	}
	return cmd.Flags().Set(crateRegistryTokenFlag, value)
}

func setCrateRegistryPasswordFromStdin(cmd *cobra.Command) error {
	passwordStdin, err := cmd.Flags().GetBool(crateRegistryPasswordStdinFlag)
	if err != nil {
		return err
	}
	if !passwordStdin {
		return nil
	}
	value, err := readPasswordFromStdin(cmd, cmd.Flags().Changed(crateRegistryPasswordFlag), "registry")
	if err != nil {
		return err
	}
	return cmd.Flags().Set(crateRegistryPasswordFlag, value)
}

// crateRegistryFromArgs builds a Registry from the positional name and URL, or
// the name and --git, plus the add command's flags.
func crateRegistryFromArgs(cmd *cobra.Command, args []string) (*pkgaddon.Registry, error) {
	gitURL, err := cmd.Flags().GetString(crateRegistryGitFlag)
	if err != nil {
		return nil, err
	}
	if gitURL != "" {
		if err := refuseURLCredentials(gitURL, "--token"); err != nil {
			return nil, err
		}
		if len(args) != 1 {
			return nil, errors.New("with --git, give only the registry name: the URL is --git's")
		}
		if err := validateCrateRegistryName(args[0]); err != nil {
			return nil, err
		}
		return gitCrateRegistry(cmd, args[0], gitURL)
	}
	if len(args) != 2 {
		return nil, errors.New("must specify the registry name and URL, for example: " +
			"vela crate registry add catalog oci://ghcr.io/kubevela/crates, or the name and --git <url>")
	}
	name, rawURL := args[0], args[1]
	if err := validateCrateRegistryName(name); err != nil {
		return nil, err
	}
	if err := refuseURLCredentials(rawURL, "--username and --password"); err != nil {
		return nil, err
	}

	registryType, err := cmd.Flags().GetString(crateRegistryTypeFlag)
	if err != nil {
		return nil, err
	}
	if registryType == "" {
		if registryType, err = inferCrateRegistryType(rawURL); err != nil {
			return nil, err
		}
	}

	switch strings.ToLower(registryType) {
	case crateGitType:
		return gitCrateRegistry(cmd, name, rawURL)
	case crateOCIType:
		return ociCrateRegistry(cmd, name, rawURL)
	case crateHelmType:
		return helmCrateRegistry(cmd, name, rawURL)
	default:
		return nil, fmt.Errorf("unsupported registry type %q, must be %q, %q or %q", registryType, crateOCIType, crateHelmType, crateGitType)
	}
}

// refuseURLCredentials refuses a URL carrying userinfo: the registry record is
// a ConfigMap, so credentials go in through the flags, which store them in a
// Secret. The error names the URL with its userinfo redacted. A URL that
// does not parse is left to the registry's own validation.
func refuseURLCredentials(rawURL, flags string) error {
	if u, err := url.Parse(rawURL); err == nil && u.User != nil {
		return fmt.Errorf("the registry URL %q carries credentials; pass them with %s instead", utils.RedactRegistryURL(rawURL), flags)
	}
	return nil
}

// refuseGitFlags refuses the flags only a git registry takes.
func refuseGitFlags(cmd *cobra.Command) error {
	for _, flag := range []string{crateRegistryPathFlag, crateRegistryTokenFlag, crateRegistryTagFormatFlag} {
		if cmd.Flags().Changed(flag) {
			return fmt.Errorf("--%s is for a git registry, added with --git <url>", flag)
		}
	}
	return nil
}

// registryCredential reads --username and --password, which go together.
func registryCredential(cmd *cobra.Command, kind string) (string, string, error) {
	username, err := cmd.Flags().GetString(crateRegistryUsernameFlag)
	if err != nil {
		return "", "", err
	}
	password, err := cmd.Flags().GetString(crateRegistryPasswordFlag)
	if err != nil {
		return "", "", err
	}
	if (username == "") != (password == "") {
		return "", "", fmt.Errorf("%s username and password must be supplied together; omit both for anonymous access", kind)
	}
	return username, password, nil
}

// ociCrateRegistry builds an OCI crate registry from rawURL and the flags.
func ociCrateRegistry(cmd *cobra.Command, name, rawURL string) (*pkgaddon.Registry, error) {
	if err := refuseGitFlags(cmd); err != nil {
		return nil, err
	}
	username, password, err := registryCredential(cmd, "OCI registry")
	if err != nil {
		return nil, err
	}
	plainHTTP := strings.HasPrefix(strings.ToLower(rawURL), "http://")
	if plainHTTP && password != "" {
		return nil, errors.New("credentials are not supported for http:// crate registries; use oci:// for authenticated registries")
	}
	// An OCI registry is stored as a Helm source carrying the oci:// scheme,
	// the same record `vela addon registry add --type oci` writes.
	if !pkgaddon.IsOCIURL(rawURL) && !plainHTTP {
		return nil, errors.New("an OCI crate registry URL must use the oci:// scheme (or http:// for a registry served without TLS)")
	}
	if plainHTTP {
		u, err := url.Parse(rawURL)
		if err != nil || u.Host == "" {
			return nil, errors.New("http:// crate registry URL must include a registry host (for example: http://127.0.0.1:5000/crates)")
		}
	}
	return &pkgaddon.Registry{Name: name, Helm: &pkgaddon.HelmSource{URL: rawURL, Username: username, Token: password}}, nil
}

// helmCrateRegistry builds a Helm chart repository crate registry. In the
// crate list http:// is an OCI registry, so a chart repository is https.
func helmCrateRegistry(cmd *cobra.Command, name, rawURL string) (*pkgaddon.Registry, error) {
	if err := refuseGitFlags(cmd); err != nil {
		return nil, err
	}
	switch u, err := url.Parse(rawURL); {
	case err == nil && strings.EqualFold(u.Scheme, "http"):
		return nil, errors.New(`a crate registry at http:// is an OCI registry; add an http:// chart repository with "vela addon registry add --type helm"`)
	case err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "":
		return nil, fmt.Errorf("a Helm chart repository URL must be https://, not %q", rawURL)
	}
	username, password, err := registryCredential(cmd, "Helm chart repository")
	if err != nil {
		return nil, err
	}
	return &pkgaddon.Registry{Name: name, Helm: &pkgaddon.HelmSource{URL: rawURL, Username: username, Password: password}}, nil
}

// gitCrateRegistry builds a git crate registry from rawURL and the git flags.
func gitCrateRegistry(cmd *cobra.Command, name, rawURL string) (*pkgaddon.Registry, error) {
	for _, flag := range []string{crateRegistryUsernameFlag, crateRegistryPasswordFlag} {
		if cmd.Flags().Changed(flag) {
			return nil, fmt.Errorf("--%s is for an OCI registry; a git registry takes --token", flag)
		}
	}
	token, err := cmd.Flags().GetString(crateRegistryTokenFlag)
	if err != nil {
		return nil, err
	}
	dir, err := cmd.Flags().GetString(crateRegistryPathFlag)
	if err != nil {
		return nil, err
	}
	format, err := cmd.Flags().GetString(crateRegistryTagFormatFlag)
	if err != nil {
		return nil, err
	}
	if err := pkgcomponent.CheckGitRegistryURL(rawURL, token != ""); err != nil {
		return nil, err
	}
	if !pkgcomponent.ValidGitTagFormat(format) {
		return nil, fmt.Errorf("--%s %q must be %q or %q", crateRegistryTagFormatFlag, format, pkgcomponent.GitTagNameVersion, pkgcomponent.GitTagVersion)
	}
	clean := path.Clean(strings.Trim(dir, "/"))
	if clean == "." {
		clean = ""
	}
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return nil, fmt.Errorf("--%s %q is outside the repository", crateRegistryPathFlag, dir)
	}
	if format == pkgcomponent.GitTagNameVersion {
		format = ""
	}
	return &pkgaddon.Registry{Name: name, Git: &pkgaddon.GitAddonSource{URL: rawURL, Path: clean, Token: token, TagFormat: format}}, nil
}

// validateCrateRegistryName rejects a name that cannot be used as a Kubernetes
// Secret name. The registry's token secret is named
// CrateRegistrySecretPrefix + name, so both the name itself and that derived
// name must be a lowercase RFC 1123 DNS subdomain -- IsDNS1123Subdomain alone
// allows up to 253 characters, but the derived name can then exceed the limit
// and fail later, at the API server, only once a token is supplied.
func validateCrateRegistryName(name string) error {
	if errs := validation.IsDNS1123Subdomain(name); len(errs) > 0 {
		return fmt.Errorf("invalid registry name %q: %s; the name is used for the registry's "+
			"token Secret, so it must be a lowercase RFC 1123 DNS subdomain",
			name, strings.Join(errs, "; "))
	}
	secretName := pkgcrate.CrateRegistrySecretPrefix + name
	if errs := validation.IsDNS1123Subdomain(secretName); len(errs) > 0 {
		return fmt.Errorf("registry name %q is too long: its token Secret name %q is invalid: %s",
			name, secretName, strings.Join(errs, "; "))
	}
	return nil
}

// requireCrateRegistryName extracts the single positional registry name
// argument taken by get, update, and delete, rejecting an empty or
// whitespace-only value. Without this, an unset shell variable in ordinary
// scripting (e.g. `vela crate registry delete "$REG"`) passes an empty
// string through the len(args) != 1 check alone, and ResolveRegistry's
// default-resolution rules then treat the empty name as "no name given" and
// silently substitute the default registry.
func requireCrateRegistryName(args []string) (string, error) {
	if len(args) != 1 {
		return "", errors.New("must specify the registry name")
	}
	name := strings.TrimSpace(args[0])
	if name == "" {
		return "", errors.New("registry name must not be empty")
	}
	return name, nil
}

// inferCrateRegistryType reads the registry type off a positional URL, which
// is an OCI one unless --type says otherwise; a git repository is added with
// --git. The work here is recognising the spellings that mean something else
// and saying so.
//
// The scheme is decisive and is checked first: a repository path can end in
// .git legitimately -- mirroring a repository keeps its name -- so
// oci://host/mirrors/catalog.git is an OCI reference, and the .git heuristic
// only applies where no scheme has answered. http:// is OCI too, a registry
// served without TLS. A schemeless reference is refused rather than guessed,
// since ociCrateRegistry requires one of those schemes anyway.
func inferCrateRegistryType(rawURL string) (string, error) {
	lower := strings.ToLower(rawURL)
	switch {
	case strings.HasPrefix(lower, "oci://"), strings.HasPrefix(lower, "http://"):
		return crateOCIType, nil
	case strings.HasPrefix(lower, "https://"):
		// https:// is ambiguous: a git repository, a Helm chart repository or
		// an OCI registry addressed with the wrong scheme. Name all three.
		return "", fmt.Errorf("cannot infer the registry type from %q: add a git repository with --git %s, a Helm chart repository with --type helm, or an OCI registry as %q",
			rawURL, rawURL, "oci://"+rawURL[len("https://"):])
	case strings.HasSuffix(lower, ".git"):
		return "", fmt.Errorf("%q names a git repository; add it with --git and its https URL", rawURL)
	default:
		return "", fmt.Errorf("cannot infer the registry type from %q; an OCI crate registry URL must use the oci:// scheme (or http:// for a registry served without TLS)", rawURL)
	}
}

// addCrateRegistry persists a registry, overwriting a duplicate name in
// place -- matching vela addon registry add, which never required a --force
// flag for this either. The store's own AddRegistry already upserts (see
// component/registry.go), so there is no existence check to gate here; the
// only reason to look up the existing entry first is to preserve its token
// when the new payload does not carry one.
func addCrateRegistry(ctx context.Context, c common.Args, registry pkgaddon.Registry, out io.Writer) error {
	k8sClient, err := c.GetClient()
	if err != nil {
		return err
	}
	store := pkgcrate.NewStore(k8sClient)

	switch existing, err := store.GetRegistry(ctx, registry.Name); {
	case err == nil:
		preserveTokenSecretRef(&registry, existing)
	case !apierrors.IsNotFound(err):
		return err
	}

	if err := store.AddRegistry(ctx, registry); err != nil {
		return err
	}
	fmt.Fprintf(out, "Successfully added crate registry %s\n", registry.Name)
	return nil
}

// updateCrateRegistry updates an existing registry, rejecting a name that is
// not already configured -- unlike add, there is nothing to create here.
func updateCrateRegistry(ctx context.Context, c common.Args, registry pkgaddon.Registry, out io.Writer) error {
	k8sClient, err := c.GetClient()
	if err != nil {
		return err
	}
	store := pkgcrate.NewStore(k8sClient)

	existing, err := store.GetRegistry(ctx, registry.Name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return pkgcrate.NotFoundError(ctx, store, registry.Name)
		}
		return err
	}
	preserveTokenSecretRef(&registry, existing)
	if err := store.UpdateRegistry(ctx, registry); err != nil {
		return err
	}
	if droppedCredentialAcrossOrigins(existing, registry) {
		secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Name:      pkgcrate.CrateRegistrySecretPrefix + registry.Name,
			Namespace: types.DefaultKubeVelaNS,
		}}
		if err := k8sClient.Delete(ctx, secret); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("updated registry but failed to remove stale credential secret %q: %w", secret.Name, err)
		}
	}
	fmt.Fprintf(out, "Successfully updated crate registry %s\n", registry.Name)
	return nil
}

// preserveTokenSecretRef carries the stored credential forward onto registry
// when this invocation supplied no new token. Both add's overwrite path and
// update hand the store a Registry built fresh from flags; if the invocation
// omitted --password, that source's Token is empty, so the store's
// own token handling (pkg/registry/component/registry.go) never migrates a
// token to a secret, and the entry would be rewritten with an empty
// TokenSecretRef -- silently dropping the credential and orphaning the
// secret it used to point to, since delete skips a secret it has no ref to.
//
// existing comes from store.GetRegistry, which already loaded a configured
// secret's value into its Token field -- and, as a side effect of
// HelmSource's SetToken, cleared TokenSecretRef in memory
// while doing so. So the credential to carry forward is existing's Token, not
// its TokenSecretRef: handing that Token to UpdateRegistry re-migrates it to
// the same secret name, which restores the ref. Only if the secret could not
// be loaded at all (e.g. deleted out of band, so Token is still empty but the
// ref was never cleared) is the stale ref itself carried forward, so the
// entry does not silently lose the pointer.
func preserveTokenSecretRef(registry *pkgaddon.Registry, existing pkgaddon.Registry) {
	src := registry.GetTokenSource()
	if src == nil || src.GetToken() != "" {
		return
	}
	// Only carry a credential between two entries of the same source kind. A
	// credential is scoped to the host and protocol it was issued for, so
	// carrying one across kinds would send the old kind's token to the new
	// kind's host -- leaking it, and breaking a registry that wanted none. An
	// operator changing the kind supplies the new credential, or no credential.
	if pkgcrate.SourceTypeName(*registry) != pkgcrate.SourceTypeName(existing) {
		return
	}
	// Keep a credential only when the target origin is unchanged. Reusing a
	// token across hosts can leak credentials to the new endpoint.
	if !sameRegistryOrigin(*registry, existing) {
		return
	}
	old := existing.GetTokenSource()
	if old == nil {
		return
	}
	if token := old.GetToken(); token != "" {
		if nextOCI := registry.OCIChartSource(); nextOCI != nil && nextOCI.Username == "" {
			if prevOCI := existing.OCIChartSource(); prevOCI != nil {
				nextOCI.Username = prevOCI.Username
			}
		}
		src.SetToken(token)
		return
	}
	if ref := old.GetTokenSecretRef(); ref != "" {
		src.SetTokenSecretRef(ref)
	}
}

func sameRegistryOrigin(next, prev pkgaddon.Registry) bool {
	if next.Git != nil || prev.Git != nil {
		if next.Git == nil || prev.Git == nil {
			return false
		}
		nu, nerr := url.Parse(next.Git.URL)
		pu, perr := url.Parse(prev.Git.URL)
		return nerr == nil && perr == nil && strings.EqualFold(nu.Scheme, pu.Scheme) && strings.EqualFold(nu.Host, pu.Host)
	}
	n := next.OCIChartSource()
	p := prev.OCIChartSource()
	if n == nil || p == nil {
		return false
	}
	nh, _ := pkgcomponent.OCIRegistryLocation(n.URL)
	ph, _ := pkgcomponent.OCIRegistryLocation(p.URL)
	return strings.EqualFold(nh, ph)
}

func droppedCredentialAcrossOrigins(existing, updated pkgaddon.Registry) bool {
	if sameRegistryOrigin(updated, existing) {
		return false
	}
	oldSrc := existing.GetTokenSource()
	if oldSrc == nil {
		return false
	}
	oldHadCredential := oldSrc.GetToken() != "" || oldSrc.GetTokenSecretRef() != ""
	if !oldHadCredential {
		return false
	}
	newSrc := updated.GetTokenSource()
	if newSrc == nil {
		return false
	}
	return newSrc.GetToken() == "" && newSrc.GetTokenSecretRef() == ""
}

// NewListCrateRegistryCommand returns the vela crate registry list command.
func NewListCrateRegistryCommand(c common.Args, _ cmdutil.IOStreams) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Short:   "List crate registries.",
		Long:    "List every configured crate registry.",
		Example: "vela crate registry list",
		RunE: func(cmd *cobra.Command, _ []string) error {
			return listCrateRegistry(cmd.Context(), c, cmd.OutOrStdout())
		},
	}
}

// NewGetCrateRegistryCommand returns the vela crate registry get command.
func NewGetCrateRegistryCommand(c common.Args, _ cmdutil.IOStreams) *cobra.Command {
	return &cobra.Command{
		Use:     "get NAME",
		Short:   "Get a crate registry.",
		Long:    "Show one crate registry by name.",
		Example: "vela crate registry get catalog",
		RunE: func(cmd *cobra.Command, args []string) error {
			name, err := requireCrateRegistryName(args)
			if err != nil {
				return err
			}
			return getCrateRegistry(cmd.Context(), c, name, cmd.OutOrStdout())
		},
	}
}

// NewDeleteCrateRegistryCommand returns the vela crate registry delete command.
func NewDeleteCrateRegistryCommand(c common.Args, _ cmdutil.IOStreams) *cobra.Command {
	return &cobra.Command{
		Use:     "delete NAME",
		Short:   "Delete a crate registry.",
		Long:    "Remove one crate registry and its token secret.",
		Example: "vela crate registry delete catalog",
		RunE: func(cmd *cobra.Command, args []string) error {
			name, err := requireCrateRegistryName(args)
			if err != nil {
				return err
			}
			return deleteCrateRegistry(cmd.Context(), c, name, cmd.OutOrStdout())
		},
	}
}

// listCrateRegistry prints every registry a crate can name: the crate
// registries, then the addon registries, each sorted by name. An absent
// ConfigMap yields an empty table rather than an error.
func listCrateRegistry(ctx context.Context, c common.Args, out io.Writer) error {
	k8sClient, err := c.GetClient()
	if err != nil {
		return err
	}
	registries, err := pkgcrate.NewStore(k8sClient).ListRegistries(ctx)
	if err != nil {
		return err
	}
	table := uitable.New()
	table.AddRow("NAME", "TYPE", "URL", "PATH", "ADDED AS")
	for _, registry := range registries {
		table.AddRow(registry.Name, pkgcrate.SourceTypeName(registry),
			utils.RedactRegistryURL(crateRegistrySourceURL(registry)), crateRegistrySourcePath(registry), registry.AddedAs())
	}
	fmt.Fprintln(out, table.String())
	return nil
}

// crateRegistrySourceURL renders a display URL for any source kind.
func crateRegistrySourceURL(registry pkgaddon.Registry) string {
	switch {
	case registry.Git != nil:
		return registry.Git.URL
	case registry.Helm != nil:
		// Covers both spellings: an oci:// Helm source and a plain helm entry
		// render the same URL field.
		return registry.Helm.URL
	case registry.OSS != nil:
		return registry.OSS.Endpoint
	case registry.Gitee != nil:
		return registry.Gitee.URL
	case registry.Gitlab != nil:
		return registry.Gitlab.URL
	default:
		return ""
	}
}

// crateRegistrySourcePath renders the subpath for the source kinds that have
// one; git, gitee, gitlab, and OSS all carry a Path field, OCI and helm do not.
func crateRegistrySourcePath(registry pkgaddon.Registry) string {
	switch {
	case registry.Git != nil:
		return registry.Git.Path
	case registry.Gitee != nil:
		return registry.Gitee.Path
	case registry.Gitlab != nil:
		return registry.Gitlab.Path
	case registry.OSS != nil:
		return registry.OSS.Path
	default:
		return ""
	}
}

// getCrateRegistry prints one registry. It is selected by ResolveRegistry's
// name rules, so an unknown name produces the same error, listing what is
// configured, as the other verbs; an entry those verbs refuse is still shown,
// with every URL's userinfo redacted.
func getCrateRegistry(ctx context.Context, c common.Args, name string, out io.Writer) error {
	k8sClient, err := c.GetClient()
	if err != nil {
		return err
	}
	registry, err := pkgcrate.FindRegistry(ctx, pkgcrate.NewStore(k8sClient), name)
	if err != nil {
		return err
	}
	table := uitable.New()
	switch {
	case registry.Git != nil && registry.AddedAs() != pkgcomponent.AddonRegistries:
		format := registry.Git.TagFormat
		if format == "" {
			format = pkgcomponent.GitTagNameVersion
		}
		table.AddRow("NAME", "TYPE", "URL", "PATH", "TAGS", "ADDED AS")
		table.AddRow(registry.Name, crateGitType, utils.RedactRegistryURL(registry.Git.URL), registry.Git.Path, format, registry.AddedAs())
	case registry.Helm != nil:
		table.AddRow("NAME", "TYPE", "URL", "USERNAME", "ADDED AS")
		table.AddRow(registry.Name, pkgcrate.SourceTypeName(registry), utils.RedactRegistryURL(registry.Helm.URL), registry.Helm.Username, registry.AddedAs())
	default:
		table.AddRow("NAME", "TYPE", "URL", "PATH", "ADDED AS")
		table.AddRow(registry.Name, pkgcrate.SourceTypeName(registry), utils.RedactRegistryURL(crateRegistrySourceURL(registry)),
			crateRegistrySourcePath(registry), registry.AddedAs())
	}
	fmt.Fprintln(out, table.String())
	return nil
}

// deleteCrateRegistry removes a registry and its token secret. Existence is
// checked with a plain store.GetRegistry rather than ResolveRegistry, so an
// entry ResolveRegistry would refuse can still be found and removed, and an
// empty name never selects a default. An addon registry is refused by the
// store, which names the command that removes it.
func deleteCrateRegistry(ctx context.Context, c common.Args, name string, out io.Writer) error {
	k8sClient, err := c.GetClient()
	if err != nil {
		return err
	}
	store := pkgcrate.NewStore(k8sClient)
	existing, err := store.GetRegistry(ctx, name)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return pkgcrate.NotFoundError(ctx, store, name)
		}
		return err
	}
	if err := store.DeleteRegistry(ctx, existing.Name); err != nil {
		return err
	}
	fmt.Fprintf(out, "Successfully deleted crate registry %s\n", existing.Name)
	return nil
}

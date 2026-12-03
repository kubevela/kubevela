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
	stderrors "errors"
	"fmt"
	"io"
	"strings"

	"github.com/gosuri/uitable"
	"github.com/pkg/errors"
	"github.com/spf13/cobra"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/pkg/helmregistry"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

const (
	helmRegistryUsernameFlag      = "username"
	helmRegistryPasswordFlag      = "password"
	helmRegistryPasswordStdinFlag = "password-stdin"
	helmRegistrySecretFlag        = "secret"
	helmRegistryNamespacesFlag    = "namespaces"
	helmRegistryAllNamespacesFlag = "all-namespaces"
	helmRegistryInsecureTLSFlag   = "insecure-skip-tls-verify"
	helmRegistryPlainHTTPFlag     = "plain-http"

	// helmRegistryOwnerLabel marks a credentials Secret the CLI created for a
	// registry, so delete removes only Secrets it owns.
	helmRegistryOwnerLabel = "helm.oam.dev/registry"
)

// NewHelmCommand returns the vela helm command group.
func NewHelmCommand(c common.Args, order string, ioStreams cmdutil.IOStreams) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "helm",
		Short: "Manage Helm settings for the helmchart component.",
		Long:  "Manage Helm settings used by the helmchart component, such as the registries charts are pulled from.",
		Annotations: map[string]string{
			types.TagCommandOrder: order,
			types.TagCommandType:  types.TypeExtension,
		},
	}
	cmd.AddCommand(NewHelmRegistryCommand(c, ioStreams))
	// Subcommands read stdin and write output through cobra, which falls back
	// to these streams.
	if ioStreams.In != nil {
		cmd.SetIn(ioStreams.In)
	}
	if ioStreams.Out != nil {
		cmd.SetOut(ioStreams.Out)
	}
	if ioStreams.ErrOut != nil {
		cmd.SetErr(ioStreams.ErrOut)
	}
	return cmd
}

// NewHelmRegistryCommand returns the vela helm registry command group.
func NewHelmRegistryCommand(c common.Args, ioStreams cmdutil.IOStreams) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "registry",
		Short: "Manage Helm chart registries.",
		Long: "Manage private Helm chart registries. A helmchart component that pulls a chart from a " +
			"registry and sets no chart.auth uses the registry's credentials automatically.",
	}
	cmd.AddCommand(
		NewAddHelmRegistryCommand(c, ioStreams),
		NewListHelmRegistryCommand(c, ioStreams),
		NewDeleteHelmRegistryCommand(c, ioStreams),
	)
	return cmd
}

// NewAddHelmRegistryCommand returns the vela helm registry add command.
func NewAddHelmRegistryCommand(c common.Args, _ cmdutil.IOStreams) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "add NAME URL",
		Short: "Add or replace a Helm chart registry.",
		Long: `Add a Helm chart registry, or replace one with the same name.

URL is an oci:// address (oci://HOST/PATH) for an OCI registry, or an https://
address (https://HOST/PATH) for a Helm repository or chart download host. The
path is optional. A chart matches when its oci:// source, its download URL, or
its repoURL has the same scheme and host, and the registry path is a
whole-segment prefix of the chart path: a registry at /helm matches /helm/app,
not /helm-private/app. The longest match wins.

Credentials are stored in a Secret in the KubeVela system namespace. Either pass
--username with --password or --password-stdin, and the command creates the
Secret, or pass --secret to use a Secret you created, in any format chart.auth
accepts.

Choose which Application namespaces may use the registry with --namespaces, or
allow all of them with --all-namespaces.`,
		Example: `  Add a JFrog OCI registry for two namespaces:
	printf '%s' "$TOKEN" | vela helm registry add jfrog oci://acme.jfrog.io/helm --username ci --password-stdin --namespaces team-a,team-b

  Add a Helm repository for every namespace, using an existing Secret in vela-system:
	vela helm registry add charts https://charts.example.com --secret charts-creds --all-namespaces`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 2 {
				return errors.New("must specify the registry name and URL, for example: vela helm registry add jfrog oci://acme.jfrog.io/helm")
			}
			opts, err := helmRegistryAddOptionsFrom(cmd)
			if err != nil {
				return err
			}
			k8sClient, err := c.GetClient()
			if err != nil {
				return err
			}
			return addHelmRegistry(cmd.Context(), k8sClient, args[0], args[1], opts, cmd.OutOrStdout())
		},
	}
	cmd.Flags().String(helmRegistryUsernameFlag, "", "username for the registry; the command stores it in a new Secret")
	cmd.Flags().String(helmRegistryPasswordFlag, "", "password or token for the registry; prefer --password-stdin")
	cmd.Flags().Bool(helmRegistryPasswordStdinFlag, false, "read the password from stdin")
	cmd.Flags().String(helmRegistrySecretFlag, "", "an existing credentials Secret in the KubeVela system namespace, instead of --username and --password")
	cmd.Flags().StringSlice(helmRegistryNamespacesFlag, nil, "Application namespaces that may use the registry")
	cmd.Flags().Bool(helmRegistryAllNamespacesFlag, false, "let Applications in every namespace use the registry")
	cmd.Flags().Bool(helmRegistryInsecureTLSFlag, false, "skip TLS certificate verification (only with --username)")
	cmd.Flags().Bool(helmRegistryPlainHTTPFlag, false, "use plain HTTP for an oci:// registry (only with --username)")
	return cmd
}

// helmRegistryAddOptions are the parsed add flags.
type helmRegistryAddOptions struct {
	username, password, secret string
	namespaces                 []string
	insecureSkipTLS, plainHTTP bool
}

func helmRegistryAddOptionsFrom(cmd *cobra.Command) (helmRegistryAddOptions, error) {
	o := helmRegistryAddOptions{}
	flags := cmd.Flags()
	o.username, _ = flags.GetString(helmRegistryUsernameFlag)
	o.password, _ = flags.GetString(helmRegistryPasswordFlag)
	o.secret, _ = flags.GetString(helmRegistrySecretFlag)
	o.insecureSkipTLS, _ = flags.GetBool(helmRegistryInsecureTLSFlag)
	o.plainHTTP, _ = flags.GetBool(helmRegistryPlainHTTPFlag)
	if stdin, _ := flags.GetBool(helmRegistryPasswordStdinFlag); stdin {
		p, err := readPasswordFromStdin(cmd, flags.Changed(helmRegistryPasswordFlag), "Helm registry")
		if err != nil {
			return o, err
		}
		o.password = p
	}

	namespaces, _ := flags.GetStringSlice(helmRegistryNamespacesFlag)
	all, _ := flags.GetBool(helmRegistryAllNamespacesFlag)
	switch {
	case all && len(namespaces) > 0:
		return o, errors.New("--namespaces and --all-namespaces cannot be used together")
	case all:
		o.namespaces = []string{helmregistry.AllNamespaces}
	case len(namespaces) > 0:
		o.namespaces = namespaces
	default:
		return o, errors.New("choose who may use the registry: --namespaces ns1,ns2 or --all-namespaces")
	}

	switch {
	case o.secret != "" && (o.username != "" || o.password != ""):
		return o, errors.New("--secret cannot be used with --username or --password")
	case o.secret != "" && (o.insecureSkipTLS || o.plainHTTP):
		return o, errors.Errorf("--%s and --%s apply to a Secret the command creates; set them in your Secret instead", helmRegistryInsecureTLSFlag, helmRegistryPlainHTTPFlag)
	case o.secret == "" && (o.username == "" || o.password == ""):
		return o, errors.New("pass --username with --password or --password-stdin, or an existing --secret")
	}
	return o, nil
}

// addHelmRegistry validates the registry, writes the credentials Secret when
// the command owns it, and then stores the registry.
func addHelmRegistry(ctx context.Context, k8sClient client.Client, name, url string, o helmRegistryAddOptions, out io.Writer) error {
	r := helmregistry.Registry{Name: name, URL: url, Secret: o.secret, Namespaces: o.namespaces}
	if o.secret == "" {
		r.Secret = helmregistry.SecretPrefix + name
	}
	if err := r.Validate(); err != nil {
		return err
	}

	// Read the previous registry before changing anything: it tells which
	// Secret may need cleaning up, and a failed read must leave the registry
	// and its Secret as they are. Only a registry that does not exist yet has
	// none.
	previous, err := helmregistry.Get(ctx, k8sClient, name)
	var invalid *helmregistry.InvalidEntriesError
	switch {
	case stderrors.As(err, &invalid) && invalid.Has(name):
		// Adding it again is how an unreadable entry is fixed. What it held is
		// unknown, so there is no previous Secret to clean up.
		previous = nil
	case err != nil && !stderrors.Is(err, helmregistry.ErrNotFound):
		return err
	}

	if o.secret == "" {
		data := map[string]string{"username": o.username, "password": o.password}
		if o.insecureSkipTLS {
			data["insecureSkipTLS"] = "true"
		}
		if o.plainHTTP {
			data["insecurePlainHTTP"] = "true"
		}
		if err := applyHelmRegistrySecret(ctx, k8sClient, name, r.Secret, data); err != nil {
			return err
		}
	} else {
		existing := &corev1.Secret{}
		if err := k8sClient.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: o.secret}, existing); err != nil {
			return errors.Wrapf(err, "reading Secret %s/%s", types.DefaultKubeVelaNS, o.secret)
		}
		// A Secret the CLI made for another registry is deleted with that
		// registry, which would break this one.
		if owner := existing.Labels[helmRegistryOwnerLabel]; owner != "" && owner != name {
			return errors.Errorf("Secret %s/%s belongs to Helm registry %q; use a Secret of your own", types.DefaultKubeVelaNS, o.secret, owner)
		}
	}

	if err := helmregistry.Put(ctx, k8sClient, r); err != nil {
		return err
	}
	if previous != nil && previous.Secret != r.Secret {
		// Every current reference counts here, this registry's too: a
		// concurrent add may have pointed it back at the old Secret.
		if err := cleanupOwnedSecret(ctx, k8sClient, name, previous.Secret, ""); err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "Helm registry %s added for %s\n", name, strings.Join(r.Namespaces, ","))
	return nil
}

func applyHelmRegistrySecret(ctx context.Context, k8sClient client.Client, registry, secretName string, data map[string]string) error {
	s := &corev1.Secret{}
	key := client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: secretName}
	err := k8sClient.Get(ctx, key, s)
	switch {
	case apierrors.IsNotFound(err):
		s = &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: key.Namespace, Name: key.Name,
				Labels: map[string]string{helmRegistryOwnerLabel: registry},
			},
			Type:       corev1.SecretTypeOpaque,
			StringData: data,
		}
		return k8sClient.Create(ctx, s)
	case err != nil:
		return err
	}
	if s.Labels[helmRegistryOwnerLabel] != registry {
		return errors.Errorf("Secret %s exists and was not created for Helm registry %q; pass it with --secret, or remove it first", key, registry)
	}
	s.Data = nil
	s.StringData = data
	return k8sClient.Update(ctx, s)
}

// NewListHelmRegistryCommand returns the vela helm registry list command.
func NewListHelmRegistryCommand(c common.Args, _ cmdutil.IOStreams) *cobra.Command {
	return &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List Helm chart registries.",
		Example: "vela helm registry list",
		RunE: func(cmd *cobra.Command, _ []string) error {
			k8sClient, err := c.GetClient()
			if err != nil {
				return err
			}
			return listHelmRegistries(cmd.Context(), k8sClient, cmd.OutOrStdout())
		},
	}
}

func listHelmRegistries(ctx context.Context, k8sClient client.Client, out io.Writer) error {
	registries, err := helmregistry.List(ctx, k8sClient)
	var invalid *helmregistry.InvalidEntriesError
	if err != nil && !stderrors.As(err, &invalid) {
		return err
	}
	table := uitable.New()
	table.AddRow("NAME", "URL", "NAMESPACES", "SECRET")
	for _, r := range registries {
		table.AddRow(r.Name, r.URL, strings.Join(r.Namespaces, ","), r.Secret)
	}
	fmt.Fprintln(out, table.String())
	// The readable registries are listed; the error names the others, which
	// vela helm registry add or delete fixes.
	return err
}

// NewDeleteHelmRegistryCommand returns the vela helm registry delete command.
func NewDeleteHelmRegistryCommand(c common.Args, _ cmdutil.IOStreams) *cobra.Command {
	return &cobra.Command{
		Use:     "delete NAME",
		Short:   "Delete a Helm chart registry.",
		Long:    "Remove a Helm chart registry, and its credentials Secret when this CLI created it.",
		Example: "vela helm registry delete jfrog",
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
				return errors.New("must specify the registry name")
			}
			k8sClient, err := c.GetClient()
			if err != nil {
				return err
			}
			return deleteHelmRegistry(cmd.Context(), k8sClient, args[0], cmd.OutOrStdout())
		},
	}
}

func deleteHelmRegistry(ctx context.Context, k8sClient client.Client, name string, out io.Writer) error {
	r, err := helmregistry.Get(ctx, k8sClient, name)
	var invalid *helmregistry.InvalidEntriesError
	switch {
	case stderrors.As(err, &invalid) && invalid.Has(name):
		// An unreadable entry does not say which Secret it uses; the one this
		// CLI would have created is removed if this registry owns it.
		r = &helmregistry.Registry{Name: name, Secret: helmregistry.SecretPrefix + name}
	case err != nil:
		return err
	}
	// Clean up the Secret first: if that fails, the registry is still there
	// and the delete can be run again.
	if err := cleanupOwnedSecret(ctx, k8sClient, name, r.Secret, name); err != nil {
		return err
	}
	if _, err := helmregistry.Delete(ctx, k8sClient, name); err != nil {
		return err
	}
	fmt.Fprintf(out, "Helm registry %s deleted\n", name)
	return nil
}

// cleanupOwnedSecret deletes secretName when the CLI created it for registry
// and no registry still references it, apart from ignore (the registry being
// deleted, or "" to count every reference). A Secret the user created is never
// deleted.
func cleanupOwnedSecret(ctx context.Context, k8sClient client.Client, registry, secretName, ignore string) error {
	registries, err := helmregistry.List(ctx, k8sClient)
	var invalid *helmregistry.InvalidEntriesError
	if stderrors.As(err, &invalid) {
		// An entry that cannot be read may reference the Secret, so keep it.
		for _, n := range invalid.Names {
			if n != ignore {
				return nil
			}
		}
		err = nil
	}
	if err != nil {
		return err
	}
	for _, r := range registries {
		if r.Name != ignore && r.Secret == secretName {
			return nil
		}
	}
	s := &corev1.Secret{}
	err = k8sClient.Get(ctx, client.ObjectKey{Namespace: types.DefaultKubeVelaNS, Name: secretName}, s)
	switch {
	case apierrors.IsNotFound(err):
		return nil
	case err != nil:
		return err
	}
	if s.Labels[helmRegistryOwnerLabel] != registry {
		return nil
	}
	if err := k8sClient.Delete(ctx, s); err != nil && !apierrors.IsNotFound(err) {
		return errors.Wrapf(err, "deleting credentials Secret %s/%s", s.Namespace, s.Name)
	}
	return nil
}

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

package multicluster

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/briandowns/spinner"
	"github.com/kubevela/pkg/util/k8s"
	clusterv1alpha1 "github.com/oam-dev/cluster-gateway/pkg/apis/cluster/v1alpha1"
	clustercommon "github.com/oam-dev/cluster-gateway/pkg/common"
	"github.com/oam-dev/cluster-register/pkg/hub"
	"github.com/oam-dev/cluster-register/pkg/spoke"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apitypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	ocmclusterv1 "open-cluster-management.io/api/cluster/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/spokecluster/credential"
	"github.com/oam-dev/kubevela/pkg/utils"
	cmdutil "github.com/oam-dev/kubevela/pkg/utils/util"
)

// SpokeClusterOwnerAnnotation marks a gateway Secret as owned by a SpokeCluster
// (namespace/name). Join and rename must not overwrite those Secrets. The
// SpokeCluster controller writes the same key via its
// secretOwnerAnnotation alias of this constant (see
// pkg/controller/.../spokecluster/connect.go); do not introduce a second
// string literal for this annotation.
const SpokeClusterOwnerAnnotation = "spokecluster.core.oam.dev/owner"

// Ownership labels on every gateway Secret the SpokeCluster controller writes. They
// carry the same facts as SpokeClusterOwnerAnnotation in a form a label selector can
// match, for example
// `kubectl get secrets -l app.kubernetes.io/managed-by=vela-cluster-core`. The
// annotation stays the key the adopt guard and the janitor read.
const (
	// SpokeClusterManagedByLabel is the standard managed-by label key.
	SpokeClusterManagedByLabel = "app.kubernetes.io/managed-by"
	// SpokeClusterManagedByValue is the SpokeClusterManagedByLabel value on a gateway
	// Secret that vela-cluster-core writes for a SpokeCluster.
	SpokeClusterManagedByValue = "vela-cluster-core"
	// SpokeClusterNameLabel holds the name of the SpokeCluster that owns the Secret.
	SpokeClusterNameLabel = "spokecluster.core.oam.dev/name"
	// SpokeClusterNamespaceLabel holds the namespace of the SpokeCluster that owns the
	// Secret.
	SpokeClusterNamespaceLabel = "spokecluster.core.oam.dev/namespace"
)

// ContextKey defines the key in context
type ContextKey string

// KubeConfigContext marks the kubeConfig object in context
const KubeConfigContext ContextKey = "kubeConfig"

// KubeClusterConfig info for cluster management
type KubeClusterConfig struct {
	FilePath        string
	ClusterName     string
	CreateNamespace string
	*clientcmdapi.Config
	*clientcmdapi.Cluster
	*clientcmdapi.AuthInfo

	// ClusterAlreadyExistCallback callback for handling cluster already exist,
	// if no error returned, the logic will pass through
	ClusterAlreadyExistCallback func(string) bool

	// Logs records intermediate logs (which do not return error) during running
	Logs bytes.Buffer
}

// SetClusterName set cluster name if not empty
func (clusterConfig *KubeClusterConfig) SetClusterName(clusterName string) *KubeClusterConfig {
	if clusterName != "" {
		clusterConfig.ClusterName = clusterName
	}
	return clusterConfig
}

// SetCreateNamespace set create namespace, if empty, no namespace will be created
func (clusterConfig *KubeClusterConfig) SetCreateNamespace(createNamespace string) *KubeClusterConfig {
	clusterConfig.CreateNamespace = createNamespace
	return clusterConfig
}

// Validate check if config is valid for join
func (clusterConfig *KubeClusterConfig) Validate() error {
	switch clusterConfig.ClusterName {
	case "":
		return errors.Errorf("ClusterName cannot be empty")
	case ClusterLocalName:
		return errors.Errorf("ClusterName cannot be `%s`, it is reserved as the local cluster", ClusterLocalName)
	}
	// TLS refusal for insecure-skip / empty CA lives in createOrUpdateClusterSecret
	// (cluster-gateway path only). OCM joins honor file-path CAs via client-go and
	// must not be rejected here.
	return nil
}

// PostRegistration try to create namespace after cluster registered. If failed, cluster will be unregistered.
func (clusterConfig *KubeClusterConfig) PostRegistration(ctx context.Context, cli client.Client) error {
	if clusterConfig.CreateNamespace == "" {
		return nil
	}
	// retry 3 times.
	for i := 0; i < 3; i++ {
		if err := ensureNamespaceExists(ctx, cli, clusterConfig.ClusterName, clusterConfig.CreateNamespace); err != nil {
			// Cluster gateway discovers the cluster maybe be deferred, so we should retry.
			if strings.Contains(err.Error(), "no such cluster") {
				if i < 2 {
					time.Sleep(time.Second * 1)
					continue
				}
			}
			_ = DetachCluster(ctx, cli, clusterConfig.ClusterName, DetachClusterManagedClusterKubeConfigPathOption(clusterConfig.FilePath))
			return fmt.Errorf("failed to ensure %s namespace installed in cluster %s: %w", clusterConfig.CreateNamespace, clusterConfig.ClusterName, err)
		}
		break
	}
	return nil
}

func (clusterConfig *KubeClusterConfig) createOrUpdateClusterSecret(ctx context.Context, cli client.Client, withEndpoint bool) error {
	var credentialType clusterv1alpha1.CredentialType
	data := map[string][]byte{}
	if withEndpoint {
		// Align join TLS with SpokeCluster connect: cluster-gateway treats a
		// missing ca.crt as skip-verify. OCM joins never reach this helper.
		if clusterConfig.Cluster.InsecureSkipTLSVerify {
			return fmt.Errorf("refusing to register cluster %q with insecure-skip-tls-verify; join requires TLS verification", clusterConfig.ClusterName)
		}
		caData, err := clusterConfig.certificateAuthorityData()
		if err != nil {
			return err
		}
		if len(caData) == 0 {
			return fmt.Errorf("refusing to register cluster %q without a CA bundle; empty ca.crt would make cluster-gateway skip TLS verification", clusterConfig.ClusterName)
		}
		if sn := clusterConfig.Cluster.TLSServerName; sn != "" {
			u, err := url.Parse(clusterConfig.Cluster.Server)
			if err != nil {
				// Neither the endpoint nor the *url.Error (which repeats it) goes into
				// the message: a malformed URL can still carry user:password userinfo.
				reason := err
				var urlErr *url.Error
				if errors.As(err, &urlErr) {
					reason = urlErr.Err
				}
				return fmt.Errorf("refusing to register cluster %q: endpoint is not a valid URL: %w", clusterConfig.ClusterName, reason)
			}
			host := u.Hostname()
			if !strings.EqualFold(sn, host) {
				return fmt.Errorf("refusing to register cluster %q: kubeconfig tls-server-name %q differs from endpoint host %q; cluster-gateway always verifies against the endpoint host", clusterConfig.ClusterName, sn, host)
			}
		}
		data["endpoint"] = []byte(clusterConfig.Cluster.Server)
		data["ca.crt"] = caData
	}
	switch {
	case len(clusterConfig.AuthInfo.Token) > 0:
		credentialType = clusterv1alpha1.CredentialTypeServiceAccountToken
		data["token"] = []byte(clusterConfig.AuthInfo.Token)

	case clusterConfig.AuthInfo.Exec != nil:
		token, err := getTokenFromExec(clusterConfig.AuthInfo.Exec)
		if err != nil {
			return err
		}
		credentialType = clusterv1alpha1.CredentialTypeServiceAccountToken
		data["token"] = []byte(token)

	default:
		credentialType = clusterv1alpha1.CredentialTypeX509Certificate
		data["tls.crt"] = clusterConfig.AuthInfo.ClientCertificateData
		data["tls.key"] = clusterConfig.AuthInfo.ClientKeyData
	}
	if clusterConfig.Cluster.ProxyURL != "" {
		data["proxy-url"] = []byte(clusterConfig.Cluster.ProxyURL)
	}
	secret := &corev1.Secret{}
	if err := cli.Get(ctx, apitypes.NamespacedName{Name: clusterConfig.ClusterName, Namespace: ClusterGatewaySecretNamespace}, secret); client.IgnoreNotFound(err) != nil {
		return err
	}
	if secret.ResourceVersion != "" {
		if err := refuseSpokeClusterOwnedSecret(secret); err != nil {
			return err
		}
	}
	secret.Name = clusterConfig.ClusterName
	secret.Namespace = ClusterGatewaySecretNamespace
	secret.Type = corev1.SecretTypeOpaque
	_ = k8s.AddLabel(secret, clustercommon.LabelKeyClusterCredentialType, string(credentialType))
	secret.Data = data
	if secret.ResourceVersion == "" {
		return cli.Create(ctx, secret)
	}
	return cli.Update(ctx, secret)
}

// certificateAuthorityData returns the kubeconfig cluster's CA bundle. A kubeconfig
// that names a CA file (certificate-authority) instead of inlining it is read from
// disk, with a relative path taken from the kubeconfig's own directory as kubectl does.
func (clusterConfig *KubeClusterConfig) certificateAuthorityData() ([]byte, error) {
	if len(clusterConfig.Cluster.CertificateAuthorityData) > 0 || clusterConfig.Cluster.CertificateAuthority == "" {
		return clusterConfig.Cluster.CertificateAuthorityData, nil
	}
	caPath := clusterConfig.Cluster.CertificateAuthority
	if !filepath.IsAbs(caPath) && clusterConfig.FilePath != "" {
		caPath = filepath.Join(filepath.Dir(clusterConfig.FilePath), caPath)
	}
	data, err := os.ReadFile(filepath.Clean(caPath))
	if err != nil {
		return nil, fmt.Errorf("failed to read certificate-authority %q for cluster %q: %w", caPath, clusterConfig.ClusterName, err)
	}
	return data, nil
}

// refuseSpokeClusterOwnedSecret blocks join/rename overwrite of a gateway Secret
// that connect mode already manages. Without this, `vela cluster join` would
// Update in place and the next SpokeCluster reconcile would fight over the bytes.
// A credential provider registration Secret is refused too: overwriting its data
// would drop the provider's schema and identities and break every spoke using it.
func refuseSpokeClusterOwnedSecret(secret *corev1.Secret) error {
	if secret == nil {
		return nil
	}
	if _, ok := secret.Labels[credential.LabelKeyProviderRegistration]; ok {
		return fmt.Errorf("secret %q is a credential provider registration, not a cluster; refuse overwrite (pick another name)", secret.Name)
	}
	owner := ""
	if secret.Annotations != nil {
		owner = secret.Annotations[SpokeClusterOwnerAnnotation]
	}
	if owner == "" {
		return nil
	}
	return fmt.Errorf("cluster secret %q is managed by SpokeCluster %s; refuse overwrite (detach the SpokeCluster or pick another name)", secret.Name, owner)
}

// refuseIfSpokeClusterOwned reads the gateway Secret this join would write and refuses
// when a SpokeCluster already owns it. A missing Secret is not an error: the cluster may
// be OCM-managed, or registered by something that writes no Secret at all.
func (clusterConfig *KubeClusterConfig) refuseIfSpokeClusterOwned(ctx context.Context, cli client.Client) error {
	secret := &corev1.Secret{}
	key := apitypes.NamespacedName{Name: clusterConfig.ClusterName, Namespace: ClusterGatewaySecretNamespace}
	if err := cli.Get(ctx, key, secret); err != nil {
		return client.IgnoreNotFound(err)
	}
	return refuseSpokeClusterOwnedSecret(secret)
}

// RegisterByVelaSecret create cluster secrets for KubeVela to use
func (clusterConfig *KubeClusterConfig) RegisterByVelaSecret(ctx context.Context, cli client.Client) error {
	cluster, err := NewClusterClient(cli).Get(ctx, clusterConfig.ClusterName)
	if client.IgnoreNotFound(err) != nil {
		return err
	}
	if cluster != nil {
		// Checked before the already-exists callback, and deliberately so. Ownership by
		// connect mode is not a decision the operator gets to override: no confirmation
		// and no --yes may let join take a Secret the SpokeCluster controller manages,
		// because both would then rewrite it on every reconcile.
		//
		// Order is what makes the message usable. Behind the prompt, a non-interactive
		// caller (a script, or CI) failed on an EOF from a question it could not answer,
		// which says nothing about why the join was wrong. In front of it, the refusal
		// names the owning SpokeCluster whichever way the CLI was invoked.
		if err := clusterConfig.refuseIfSpokeClusterOwned(ctx, cli); err != nil {
			return err
		}
		if clusterConfig.ClusterAlreadyExistCallback == nil {
			return fmt.Errorf("cluster %s already exists", cluster.Name)
		}
		if !clusterConfig.ClusterAlreadyExistCallback(clusterConfig.ClusterName) {
			return nil
		}
		if cluster.Spec.CredentialType == clusterv1alpha1.CredentialTypeInternal || cluster.Spec.CredentialType == clusterv1alpha1.CredentialTypeOCMManagedCluster {
			return fmt.Errorf("cannot override %s typed cluster", cluster.Spec.CredentialType)
		}
	}

	if err := clusterConfig.createOrUpdateClusterSecret(ctx, cli, true); err != nil {
		return errors.Wrapf(err, "failed to add cluster to kubernetes")
	}
	return clusterConfig.PostRegistration(ctx, cli)
}

// CreateBootstrapConfigMapIfNotExists alternative to
// https://github.com/kubernetes/kubernetes/blob/v1.24.1/cmd/kubeadm/app/phases/bootstraptoken/clusterinfo/clusterinfo.go#L43
func CreateBootstrapConfigMapIfNotExists(ctx context.Context, cli client.Client) error {
	cm := &corev1.ConfigMap{}
	key := apitypes.NamespacedName{Namespace: metav1.NamespacePublic, Name: "cluster-info"}
	if err := cli.Get(ctx, key, cm); err != nil {
		if apierrors.IsNotFound(err) {
			cm.ObjectMeta = metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}
			adminConfig, err := clientcmd.NewDefaultPathOptions().GetStartingConfig()
			if err != nil {
				return err
			}
			adminCluster := adminConfig.Contexts[adminConfig.CurrentContext].Cluster
			bs, err := clientcmd.Write(clientcmdapi.Config{
				Clusters: map[string]*clientcmdapi.Cluster{"": adminConfig.Clusters[adminCluster]},
			})
			if err != nil {
				return err
			}
			cm.Data = map[string]string{"kubeconfig": string(bs)}
			return cli.Create(ctx, cm)
		}
		return err
	}
	return nil
}

// RegisterClusterManagedByOCM create ocm managed cluster for use
// TODO(somefive): OCM ManagedCluster only support cli join now
func (clusterConfig *KubeClusterConfig) RegisterClusterManagedByOCM(ctx context.Context, cli client.Client, args *JoinClusterArgs) error {
	newTrackingSpinner := args.trackingSpinnerFactory
	hubCluster, err := hub.NewHubCluster(args.hubConfig)
	if err != nil {
		return errors.Wrap(err, "fail to create client connect to hub cluster")
	}

	hubTracker := newTrackingSpinner("Checking the environment of hub cluster..")
	hubTracker.FinalMSG = "Hub cluster all set, continue registration.\n"
	hubTracker.Start()
	crdName := apitypes.NamespacedName{Name: "managedclusters." + ocmclusterv1.GroupName}
	if err := hubCluster.Client.Get(context.Background(), crdName, &apiextensionsv1.CustomResourceDefinition{}); err != nil {
		return err
	}

	clusters, err := ListVirtualClusters(context.Background(), hubCluster.Client)
	if err != nil {
		return err
	}

	for _, cluster := range clusters {
		if cluster.Name == clusterConfig.ClusterName && cluster.Accepted {
			return errors.Errorf("you have register a cluster named %s", clusterConfig.ClusterName)
		}
	}
	hubTracker.Stop()

	spokeRestConf, err := clientcmd.BuildConfigFromKubeconfigGetter("", func() (*clientcmdapi.Config, error) {
		return clusterConfig.Config, nil
	})
	if err != nil {
		return errors.Wrap(err, "fail to convert spoke-cluster kubeconfig")
	}

	if err = CreateBootstrapConfigMapIfNotExists(ctx, cli); err != nil {
		return fmt.Errorf("failed to ensure cluster-info ConfigMap in kube-public namespace exists: %w", err)
	}
	spokeTracker := newTrackingSpinner("Building registration config for the managed cluster")
	spokeTracker.FinalMSG = "Successfully prepared registration config.\n"
	spokeTracker.Start()
	overridingRegistrationEndpoint := ""
	if !*args.inClusterBootstrap {
		args.ioStreams.Infof("Using the api endpoint from hub kubeconfig %q as registration entry.\n", args.hubConfig.Host)
		overridingRegistrationEndpoint = args.hubConfig.Host
	}

	hubKubeToken, err := hubCluster.GenerateHubClusterKubeConfig(ctx, overridingRegistrationEndpoint)
	if err != nil {
		return errors.Wrap(err, "fail to generate the token for spoke-cluster")
	}

	spokeCluster, err := spoke.NewSpokeCluster(clusterConfig.ClusterName, spokeRestConf, hubKubeToken)
	if err != nil {
		return errors.Wrap(err, "fail to connect spoke cluster")
	}

	err = spokeCluster.InitSpokeClusterEnv(ctx)
	if err != nil {
		return errors.Wrap(err, "fail to prepare the env for spoke-cluster")
	}
	spokeTracker.Stop()

	registrationOperatorTracker := newTrackingSpinner("Waiting for registration operators running: (`kubectl -n open-cluster-management get pod -l app=klusterlet`)")
	registrationOperatorTracker.FinalMSG = "Registration operator successfully deployed.\n"
	registrationOperatorTracker.Start()
	if err := spokeCluster.WaitForRegistrationOperatorReady(ctx); err != nil {
		return errors.Wrap(err, "fail to setup registration operator for spoke-cluster")
	}
	registrationOperatorTracker.Stop()

	registrationAgentTracker := newTrackingSpinner("Waiting for registration agent running: (`kubectl -n open-cluster-management-agent get pod -l app=klusterlet-registration-agent`)")
	registrationAgentTracker.FinalMSG = "Registration agent successfully deployed.\n"
	registrationAgentTracker.Start()
	if err := spokeCluster.WaitForRegistrationAgentReady(ctx); err != nil {
		return errors.Wrap(err, "fail to setup registration agent for spoke-cluster")
	}
	registrationAgentTracker.Stop()

	csrCreationTracker := newTrackingSpinner("Waiting for CSRs created (`kubectl get csr -l open-cluster-management.io/cluster-name=" + spokeCluster.Name + "`)")
	csrCreationTracker.FinalMSG = "Successfully found corresponding CSR from the agent.\n"
	csrCreationTracker.Start()
	if err := hubCluster.WaitForCSRCreated(ctx, spokeCluster.Name); err != nil {
		return errors.Wrap(err, "failed found CSR created by registration agent")
	}
	csrCreationTracker.Stop()

	args.ioStreams.Infof("Approving the CSR for cluster %q.\n", spokeCluster.Name)
	if err := hubCluster.ApproveCSR(ctx, spokeCluster.Name); err != nil {
		return errors.Wrap(err, "failed found CSR created by registration agent")
	}

	ready, err := hubCluster.WaitForSpokeClusterReady(ctx, clusterConfig.ClusterName)
	if err != nil || !ready {
		return errors.Errorf("fail to waiting for register request")
	}

	if err = hubCluster.RegisterSpokeCluster(ctx, spokeCluster.Name); err != nil {
		return errors.Wrap(err, "fail to approve spoke cluster")
	}
	return nil
}

// LoadKubeClusterConfigFromFile create KubeClusterConfig from kubeconfig file
func LoadKubeClusterConfigFromFile(filepath string) (*KubeClusterConfig, error) {
	clusterConfig := &KubeClusterConfig{FilePath: filepath}
	var err error
	clusterConfig.Config, err = clientcmd.LoadFromFile(filepath)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to get kubeconfig")
	}
	if len(clusterConfig.Config.CurrentContext) == 0 {
		return nil, fmt.Errorf("current-context is not set")
	}
	var ok bool
	ctx, ok := clusterConfig.Config.Contexts[clusterConfig.Config.CurrentContext]
	if !ok {
		return nil, fmt.Errorf("current-context %s not found", clusterConfig.Config.CurrentContext)
	}
	clusterConfig.Cluster, ok = clusterConfig.Config.Clusters[ctx.Cluster]
	if !ok {
		return nil, fmt.Errorf("cluster %s not found", ctx.Cluster)
	}
	clusterConfig.AuthInfo, ok = clusterConfig.Config.AuthInfos[ctx.AuthInfo]
	if !ok {
		return nil, fmt.Errorf("authInfo %s not found", ctx.AuthInfo)
	}
	clusterConfig.ClusterName = ctx.Cluster
	if endpoint, err := utils.ParseAPIServerEndpoint(clusterConfig.Cluster.Server); err == nil {
		clusterConfig.Cluster.Server = endpoint
	} else {
		_, _ = fmt.Fprintf(&clusterConfig.Logs, "failed to parse server endpoint: %v", err)
	}
	return clusterConfig, nil
}

const (
	// ClusterGateWayEngine cluster-gateway cluster management solution
	ClusterGateWayEngine = "cluster-gateway"
	// OCMEngine ocm cluster management solution
	OCMEngine = "ocm"
)

// JoinClusterArgs args for join cluster
type JoinClusterArgs struct {
	engine                      string
	createNamespace             string
	ioStreams                   cmdutil.IOStreams
	hubConfig                   *rest.Config
	inClusterBootstrap          *bool
	trackingSpinnerFactory      func(string) *spinner.Spinner
	clusterAlreadyExistCallback func(string) bool
}

func newJoinClusterArgs(options ...JoinClusterOption) *JoinClusterArgs {
	args := &JoinClusterArgs{
		engine: ClusterGateWayEngine,
	}
	for _, op := range options {
		op.ApplyToArgs(args)
	}
	return args
}

// JoinClusterOption option for join cluster
type JoinClusterOption interface {
	ApplyToArgs(args *JoinClusterArgs)
}

// JoinClusterCreateNamespaceOption create namespace when join cluster, if empty, no creation
type JoinClusterCreateNamespaceOption string

// ApplyToArgs apply to args
func (op JoinClusterCreateNamespaceOption) ApplyToArgs(args *JoinClusterArgs) {
	args.createNamespace = string(op)
}

// JoinClusterEngineOption configure engine for join cluster, either cluster-gateway or ocm
type JoinClusterEngineOption string

// ApplyToArgs apply to args
func (op JoinClusterEngineOption) ApplyToArgs(args *JoinClusterArgs) {
	args.engine = string(op)
}

// JoinClusterAlreadyExistCallback configure the callback when cluster already exist
type JoinClusterAlreadyExistCallback func(string) bool

// ApplyToArgs apply to args
func (op JoinClusterAlreadyExistCallback) ApplyToArgs(args *JoinClusterArgs) {
	args.clusterAlreadyExistCallback = op
}

// JoinClusterOCMOptions options used when joining clusters by ocm, only support cli for now
type JoinClusterOCMOptions struct {
	IoStreams              cmdutil.IOStreams
	HubConfig              *rest.Config
	InClusterBootstrap     *bool
	TrackingSpinnerFactory func(string) *spinner.Spinner
}

// ApplyToArgs apply to args
func (op JoinClusterOCMOptions) ApplyToArgs(args *JoinClusterArgs) {
	args.ioStreams = op.IoStreams
	args.hubConfig = op.HubConfig
	args.inClusterBootstrap = op.InClusterBootstrap
	args.trackingSpinnerFactory = op.TrackingSpinnerFactory
}

// JoinClusterByKubeConfig add child cluster by kubeconfig path, return cluster info and error
func JoinClusterByKubeConfig(ctx context.Context, cli client.Client, kubeconfigPath string, clusterName string, options ...JoinClusterOption) (*KubeClusterConfig, error) {
	args := newJoinClusterArgs(options...)
	clusterConfig, err := LoadKubeClusterConfigFromFile(kubeconfigPath)
	if err != nil {
		return nil, err
	}
	if err := clusterConfig.SetClusterName(clusterName).SetCreateNamespace(args.createNamespace).Validate(); err != nil {
		return nil, err
	}
	clusterConfig.ClusterAlreadyExistCallback = args.clusterAlreadyExistCallback
	switch args.engine {
	case ClusterGateWayEngine:
		if err = clusterConfig.RegisterByVelaSecret(ctx, cli); err != nil {
			return nil, err
		}
	case OCMEngine:
		if args.inClusterBootstrap == nil {
			return nil, errors.Wrapf(err, "failed to determine the registration endpoint for the hub cluster "+
				"when parsing --in-cluster-bootstrap flag")
		}
		if err = clusterConfig.RegisterClusterManagedByOCM(ctx, cli, args); err != nil {
			return clusterConfig, err
		}
	}
	if cfg, ok := ctx.Value(KubeConfigContext).(*rest.Config); ok {
		if err = SetClusterVersionInfo(ctx, cfg, clusterConfig.ClusterName); err != nil {
			return nil, err
		}
	}
	return clusterConfig, nil
}

// DetachClusterArgs args for detaching cluster
type DetachClusterArgs struct {
	managedClusterKubeConfigPath string
}

func newDetachClusterArgs(options ...DetachClusterOption) *DetachClusterArgs {
	args := &DetachClusterArgs{}
	for _, op := range options {
		op.ApplyToArgs(args)
	}
	return args
}

// DetachClusterOption option for detach cluster
type DetachClusterOption interface {
	ApplyToArgs(args *DetachClusterArgs)
}

// DetachClusterManagedClusterKubeConfigPathOption configure the managed cluster kubeconfig path while detach ocm cluster
type DetachClusterManagedClusterKubeConfigPathOption string

// ApplyToArgs apply to args
func (op DetachClusterManagedClusterKubeConfigPathOption) ApplyToArgs(args *DetachClusterArgs) {
	args.managedClusterKubeConfigPath = string(op)
}

// DetachCluster detach cluster by name, if cluster is using by application, it will return error
func DetachCluster(ctx context.Context, cli client.Client, clusterName string, options ...DetachClusterOption) error {
	if err := removeClusterFromResourceTrackers(ctx, cli, clusterName); err != nil {
		return fmt.Errorf("error in removing cluster references from resourcetrackers: %w", err)
	}
	args := newDetachClusterArgs(options...)
	if clusterName == ClusterLocalName {
		return ErrReservedLocalClusterName
	}
	vc, err := NewClusterClient(cli).Get(ctx, clusterName)
	if err != nil {
		return err
	}

	switch vc.Spec.CredentialType {
	case clusterv1alpha1.CredentialTypeX509Certificate, clusterv1alpha1.CredentialTypeServiceAccountToken:
		clusterSecret, err := getMutableClusterSecret(ctx, cli, clusterName)
		if err != nil {
			return errors.Wrapf(err, "cluster %s is not mutable now", clusterName)
		}
		// UID precondition: a concurrent recreate under the same name must not
		// delete the new Secret. Detach still removes SpokeCluster-owned Secrets
		// (join overwrite is what we refuse); operators who detach by name are
		// explicit about tearing the registration down.
		uid := clusterSecret.UID
		if err := cli.Delete(ctx, clusterSecret, client.Preconditions{UID: &uid}); err != nil {
			return errors.Wrapf(err, "failed to detach cluster %s", clusterName)
		}
	case clusterv1alpha1.CredentialType(credential.GatewayCredentialTypeProvider):
		clusterSecret, err := getMutableClusterSecret(ctx, cli, clusterName)
		if err != nil {
			return errors.Wrapf(err, "cluster %s is not mutable now", clusterName)
		}
		if _, ok := clusterSecret.Labels[credential.LabelKeyProviderRegistration]; ok {
			return fmt.Errorf("secret %s is a credential provider registration, not a cluster", clusterName)
		}
		uid, rv := clusterSecret.UID, clusterSecret.ResourceVersion
		if err := cli.Delete(ctx, clusterSecret, client.Preconditions{UID: &uid, ResourceVersion: &rv}); err != nil {
			return errors.Wrapf(err, "failed to detach cluster %s", clusterName)
		}
	case clusterv1alpha1.CredentialTypeOCMManagedCluster:
		if args.managedClusterKubeConfigPath == "" {
			return errors.New("kubeconfig-path must be set to detach ocm managed cluster")
		}
		config, err := clientcmd.LoadFromFile(args.managedClusterKubeConfigPath)
		if err != nil {
			return err
		}
		restConfig, err := clientcmd.BuildConfigFromKubeconfigGetter("", func() (*clientcmdapi.Config, error) {
			return config, nil
		})
		if err != nil {
			return err
		}
		if err = spoke.CleanSpokeClusterEnv(restConfig); err != nil {
			return err
		}
		managedCluster := ocmclusterv1.ManagedCluster{ObjectMeta: metav1.ObjectMeta{Name: clusterName}}
		if err = cli.Delete(ctx, &managedCluster); err != nil {
			if !apierrors.IsNotFound(err) {
				return err
			}
		}
	case clusterv1alpha1.CredentialTypeInternal:
		return fmt.Errorf("cannot detach internal cluster `local`")
	case clusterv1alpha1.CredentialTypeDynamic:
		// added for lint
	}
	return nil
}

// RenameCluster rename cluster
func RenameCluster(ctx context.Context, k8sClient client.Client, oldClusterName string, newClusterName string) error {
	if newClusterName == ClusterLocalName {
		return ErrReservedLocalClusterName
	}
	clusterSecret, err := getMutableClusterSecret(ctx, k8sClient, oldClusterName)
	if err != nil {
		return errors.Wrapf(err, "cluster %s is not mutable now", oldClusterName)
	}
	if err := refuseSpokeClusterOwnedSecret(clusterSecret); err != nil {
		return err
	}
	if err := ensureClusterNotExists(ctx, k8sClient, newClusterName); err != nil {
		return errors.Wrapf(err, "cannot set cluster name to %s", newClusterName)
	}
	uid := clusterSecret.UID
	if err := k8sClient.Delete(ctx, clusterSecret, client.Preconditions{UID: &uid}); err != nil {
		return errors.Wrapf(err, "failed to rename cluster from %s to %s", oldClusterName, newClusterName)
	}
	clusterSecret.ObjectMeta = metav1.ObjectMeta{
		Name:        newClusterName,
		Namespace:   ClusterGatewaySecretNamespace,
		Labels:      clusterSecret.Labels,
		Annotations: clusterSecret.Annotations,
	}
	if err := k8sClient.Create(ctx, clusterSecret); err != nil {
		return errors.Wrapf(err, "failed to rename cluster from %s to %s", oldClusterName, newClusterName)
	}
	return nil
}

// AliasCluster alias cluster
func AliasCluster(ctx context.Context, cli client.Client, clusterName string, aliasName string) error {
	if clusterName == ClusterLocalName {
		return ErrReservedLocalClusterName
	}
	vc, err := GetVirtualCluster(ctx, cli, clusterName)
	if err != nil {
		return err
	}
	setClusterAlias(vc.Object, aliasName)
	return cli.Update(ctx, vc.Object)
}

// ensureClusterNotExists will check the cluster is not existed in control plane
func ensureClusterNotExists(ctx context.Context, c client.Client, clusterName string) error {
	_, err := NewClusterClient(c).Get(ctx, clusterName)
	if err != nil {
		return client.IgnoreNotFound(err)
	}
	return ErrClusterExists
}

// ensureNamespaceExists ensures vela namespace  to be installed in child cluster
func ensureNamespaceExists(ctx context.Context, c client.Client, clusterName string, createNamespace string) error {
	remoteCtx := ContextWithClusterName(ctx, clusterName)
	if err := c.Get(remoteCtx, apitypes.NamespacedName{Name: createNamespace}, &corev1.Namespace{}); err != nil {
		if !apierrors.IsNotFound(err) {
			return errors.Wrapf(err, "failed to check if namespace %s exists", createNamespace)
		}
		if err = c.Create(remoteCtx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: createNamespace}}); err != nil {
			return errors.Wrapf(err, "failed to create namespace %s", createNamespace)
		}
	}
	return nil
}

// getMutableClusterSecret retrieves the cluster secret and check if any application is using the cluster
// TODO(somefive): should rework the logic of checking application cluster usage
func getMutableClusterSecret(ctx context.Context, c client.Client, clusterName string) (*corev1.Secret, error) {
	clusterSecret := &corev1.Secret{}
	if err := c.Get(ctx, apitypes.NamespacedName{Namespace: ClusterGatewaySecretNamespace, Name: clusterName}, clusterSecret); err != nil {
		return nil, errors.Wrapf(err, "failed to find target cluster secret %s", clusterName)
	}
	labels := clusterSecret.GetLabels()
	if labels == nil || labels[clustercommon.LabelKeyClusterCredentialType] == "" {
		return nil, fmt.Errorf("invalid cluster secret %s: cluster credential type label %s is not set", clusterName, clustercommon.LabelKeyClusterCredentialType)
	}
	return clusterSecret, nil
}

// RemoveClusterFromResourceTrackers removes clusterName from every
// ResourceTracker's ManagedResources. Exported so the gateway Secret janitor
// can scrub after reclaiming a force-deleted SpokeCluster's Secret without
// going through DetachCluster (which would look up the Secret by name again).
func RemoveClusterFromResourceTrackers(ctx context.Context, cli client.Client, clusterName string) error {
	return removeClusterFromResourceTrackers(ctx, cli, clusterName)
}

// removeClusterFromResourceTrackers removes cluster references from all resource trackers.
func removeClusterFromResourceTrackers(ctx context.Context, cli client.Client, clusterName string) error {
	rts := v1beta1.ResourceTrackerList{}
	if err := cli.List(ctx, &rts); err != nil {
		return fmt.Errorf("unable to list resourcetrackers due to error: %w", err)
	}
	for i := range rts.Items {
		managedResources := rts.Items[i].Spec.ManagedResources
		var result []v1beta1.ManagedResource
		for _, mr := range managedResources {
			if mr.ClusterObjectReference.Cluster != clusterName {
				result = append(result, mr)
			}
		}
		if len(rts.Items[i].Spec.ManagedResources) != len(result) {
			rts.Items[i].Spec.ManagedResources = result
			if err := cli.Update(ctx, &rts.Items[i]); err != nil {
				// A ResourceTracker deleted since the list holds no reference any more. It must
				// not stop the scrub: a NotFound here reads as an unregistered cluster to the
				// SpokeCluster controller, which would then release its finalizer with the
				// remaining ResourceTrackers still pointing at the cluster.
				if apierrors.IsNotFound(err) {
					continue
				}
				return fmt.Errorf("error in updating resourcetracker %s: %w", rts.Items[i].Name, err)
			}
		}
	}
	return nil
}

func getTokenFromExec(execConfig *clientcmdapi.ExecConfig) (string, error) {
	// #nosec G204 -- This is intentionally running an exec command with user-provided input
	// The execConfig comes from the kubeconfig which should be trusted in this context

	cmdPath := execConfig.Command
	if strings.Contains(cmdPath, "..") {
		return "", fmt.Errorf("command path must not contain '..'")
	}

	if strings.ContainsAny(cmdPath, "$;&|<>\"'\\") {
		return "", fmt.Errorf("command must not contain shell metacharacters")
	}

	for _, arg := range execConfig.Args {
		if strings.ContainsAny(arg, "$;&|<>\\") {
			return "", fmt.Errorf("arguments must not contain shell metacharacters")
		}
	}

	cmd := exec.Command(cmdPath, execConfig.Args...) // #nosec G204

	env := os.Environ()
	for _, e := range execConfig.Env {
		if strings.ContainsAny(e.Name, "=$;\n") || strings.ContainsAny(e.Value, "\n") {
			return "", fmt.Errorf("environment variable names and values must not contain control characters")
		}
		env = append(env, fmt.Sprintf("%s=%s", e.Name, e.Value))
	}
	cmd.Env = env

	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("failed to execute auth command: %w", err)
	}

	var execCredential struct {
		Status struct {
			Token string `json:"token"`
		} `json:"status"`
	}
	if err := json.Unmarshal(output, &execCredential); err != nil {
		return "", fmt.Errorf("failed to parse exec command output: %w", err)
	}

	if execCredential.Status.Token == "" {
		return "", fmt.Errorf("token not found in exec command output")
	}

	return execCredential.Status.Token, nil
}

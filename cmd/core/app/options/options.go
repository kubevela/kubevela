/*
Copyright 2022 The KubeVela Authors.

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

package options

import (
	"strconv"
	"time"

	"github.com/kubevela/pkg/cue/cuex"

	pkgclient "github.com/kubevela/pkg/controller/client"
	ctrlrec "github.com/kubevela/pkg/controller/reconciler"
	"github.com/kubevela/pkg/controller/sharding"
	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	utillog "github.com/kubevela/pkg/util/log"
	"github.com/kubevela/pkg/util/profiling"
	wfTypes "github.com/kubevela/workflow/pkg/types"
	"github.com/kubevela/workflow/pkg/utils/httpguard"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	cliflag "k8s.io/component-base/cli/flag"

	standardcontroller "github.com/oam-dev/kubevela/pkg/controller"
	commonconfig "github.com/oam-dev/kubevela/pkg/controller/common"
	oamcontroller "github.com/oam-dev/kubevela/pkg/controller/core.oam.dev"
	"github.com/oam-dev/kubevela/pkg/cue/externalpackages"
	"github.com/oam-dev/kubevela/pkg/legacy"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
)

// VelaCoreHTTPDenyConfigTemplate is the vela-core chart ConfigTemplate name and
// discovery label (config.oam.dev/type). Distinct from workflow's
// httpguard.WorkflowHTTPDenyConfigTemplate so dual install owns separate templates.
const VelaCoreHTTPDenyConfigTemplate = "vela-core-http-deny"

// CoreOptions contains everything necessary to create and run vela-core
type CoreOptions struct {
	UseWebhook              bool
	CertDir                 string
	WebhookPort             int
	MetricsAddr             string
	EnableLeaderElection    bool
	LeaderElectionNamespace string
	LogFilePath             string
	LogFileMaxSize          uint64
	LogDebug                bool
	DevLogs                 bool
	ControllerArgs          *oamcontroller.Args
	HealthAddr              string
	StorageDriver           string
	InformerSyncPeriod      time.Duration
	QPS                     float64
	Burst                   int
	LeaseDuration           time.Duration
	RenewDeadLine           time.Duration
	RetryPeriod             time.Duration
	EnableClusterGateway    bool
	EnableClusterMetrics    bool
	ClusterMetricsInterval  time.Duration
	// WebhookTLSSecret is the <namespace>/<name> of the Secret that holds the
	// webhook serving cert. If it is set and UseWebhook is true, vela-core
	// creates or renews the cert at startup. vela-core writes the cert to CertDir and sets the caBundle of the
	// webhook configurations.
	WebhookTLSSecret string
	// WebhookConfigurationName is the name of the MutatingWebhookConfiguration
	// and the ValidatingWebhookConfiguration whose caBundle vela-core sets.
	WebhookConfigurationName string
	// WebhookFailurePolicy, if not empty, goes to every webhook when the webhook
	// server serves requests.
	WebhookFailurePolicy string
	// WebhookConversionCRDs are the CRDs whose conversion webhook vela-core
	// points at its webhook Service.
	WebhookConversionCRDs []string
	// WebhookClientCAFile, if set, is a PEM bundle of CAs. The webhook server
	// then requires every caller to present a client cert one of them signed,
	// so only a kube-apiserver configured with an admission kubeconfig holding
	// such a cert reaches the admission handlers, not any pod that can reach
	// the webhook Service.
	WebhookClientCAFile string
	// AdmissionEval bounds the admission webhooks' evaluation of submitted CUE
	// in a child process (--admission-eval-* and --admission-render-budget).
	AdmissionEval AdmissionEvalOptions
	// ClusterGatewayTLSSecret is the <namespace>/<name> of the Secret that holds
	// the cluster-gateway serving cert. If it is set and EnableClusterGateway is
	// true, vela-core creates or renews the cert at startup. vela-core writes
	// the CA into the cluster-gateway APIService when the APIService points at
	// ClusterGatewayService.
	ClusterGatewayTLSSecret string
	// ClusterGatewayService is the <namespace>/<name> of the Service that the
	// cluster-gateway serving cert is for. vela-core sets the APIService
	// caBundle only when the APIService points at this Service.
	ClusterGatewayService string

	// WorkflowHTTPDenyConfigTemplateName selects the labeled workflow HTTP deny ConfigMaps.
	WorkflowHTTPDenyConfigTemplateName string
}

// NewCoreOptions creates a new NewVelaCoreOptions object with default parameters
func NewCoreOptions() *CoreOptions {
	s := &CoreOptions{
		UseWebhook:              false,
		CertDir:                 "/k8s-webhook-server/serving-certs",
		WebhookPort:             9443,
		MetricsAddr:             ":8080",
		EnableLeaderElection:    false,
		LeaderElectionNamespace: "",
		LogFilePath:             "",
		LogFileMaxSize:          1024,
		LogDebug:                false,
		DevLogs:                 false,
		ControllerArgs: &oamcontroller.Args{
			RevisionLimit:                                50,
			AppRevisionLimit:                             10,
			DefRevisionLimit:                             20,
			AutoGenWorkloadDefinition:                    true,
			ConcurrentReconciles:                         4,
			IgnoreAppWithoutControllerRequirement:        false,
			IgnoreDefinitionWithoutControllerRequirement: false,
		},
		HealthAddr:             ":9440",
		StorageDriver:          "Local",
		InformerSyncPeriod:     10 * time.Hour,
		QPS:                    50,
		Burst:                  100,
		LeaseDuration:          15 * time.Second,
		RenewDeadLine:          10 * time.Second,
		RetryPeriod:            2 * time.Second,
		EnableClusterGateway:   false,
		EnableClusterMetrics:   false,
		ClusterMetricsInterval: 15 * time.Second,

		WorkflowHTTPDenyConfigTemplateName: VelaCoreHTTPDenyConfigTemplate,
		AdmissionEval:                      NewAdmissionEvalOptions(),
	}
	return s
}

// Flags returns the complete NamedFlagSets
func (s *CoreOptions) Flags() cliflag.NamedFlagSets {
	fss := cliflag.NamedFlagSets{}

	gfs := fss.FlagSet("generic")
	gfs.BoolVar(&s.UseWebhook, "use-webhook", s.UseWebhook, "Enable Admission Webhook")
	gfs.StringVar(&s.CertDir, "webhook-cert-dir", s.CertDir, "Admission webhook cert/key dir.")
	gfs.StringVar(&s.WebhookTLSSecret, "webhook-tls-secret", s.WebhookTLSSecret,
		"The <namespace>/<name> of the Secret that holds the webhook serving cert. Requires --use-webhook. If you set it, vela-core creates or renews the cert at startup. vela-core writes the cert to --webhook-cert-dir and sets the caBundle of --webhook-configuration. If it is empty (the default), cert-manager or another tool must supply the cert.")
	gfs.StringVar(&s.WebhookConfigurationName, "webhook-configuration", s.WebhookConfigurationName,
		"The name of the MutatingWebhookConfiguration and the ValidatingWebhookConfiguration. vela-core sets their caBundle. Use with --webhook-tls-secret.")
	gfs.StringVar(&s.WebhookFailurePolicy, "webhook-failure-policy", s.WebhookFailurePolicy,
		"The failurePolicy (Fail or Ignore) that vela-core sets on every webhook when its webhook server serves requests. Use with --webhook-tls-secret. If it is empty, vela-core does not change the failurePolicy. The AuthenticateApplication feature gate does not go with Ignore.")
	gfs.StringSliceVar(&s.WebhookConversionCRDs, "webhook-conversion-crds", s.WebhookConversionCRDs,
		"The CRDs whose conversion webhook vela-core points at its webhook Service. Use with --webhook-tls-secret.")
	gfs.StringVar(&s.WebhookClientCAFile, "webhook-client-ca-file", s.WebhookClientCAFile,
		"A PEM file of CAs. If set, the webhook server requires every caller to present a client cert signed by one of them (mutual TLS), so only a kube-apiserver given such a cert in its AdmissionConfiguration kubeconfig can call the admission webhooks. Read at startup. Cannot be used with --webhook-conversion-crds: the API server calls conversion webhooks without a client cert. If it is empty (the default), any caller that can reach the webhook port is served.")
	gfs.IntVar(&s.WebhookPort, "webhook-port", s.WebhookPort, "admission webhook listen address")
	s.AdmissionEval.AddFlags(gfs)
	gfs.StringVar(&s.MetricsAddr, "metrics-addr", s.MetricsAddr, "The address the metric endpoint binds to.")
	gfs.BoolVar(&s.EnableLeaderElection, "enable-leader-election", s.EnableLeaderElection,
		"Enable leader election for controller manager. Enabling this will ensure there is only one active controller manager.")
	gfs.StringVar(&s.LeaderElectionNamespace, "leader-election-namespace", s.LeaderElectionNamespace,
		"Determines the namespace in which the leader election configmap will be created.")
	gfs.StringVar(&s.LogFilePath, "log-file-path", s.LogFilePath, "The file to write logs to.")
	gfs.Uint64Var(&s.LogFileMaxSize, "log-file-max-size", s.LogFileMaxSize, "Defines the maximum size a log file can grow to, Unit is megabytes.")
	gfs.BoolVar(&s.LogDebug, "log-debug", s.LogDebug, "Enable debug logs for development purpose")
	gfs.BoolVar(&s.DevLogs, "dev-logs", s.DevLogs, "Enable ANSI color formatting for console logs (ignored when log-file-path is set)")
	gfs.StringVar(&s.HealthAddr, "health-addr", s.HealthAddr, "The address the health endpoint binds to.")
	gfs.DurationVar(&s.InformerSyncPeriod, "informer-sync-period", s.InformerSyncPeriod,
		"The re-sync period for informer in controller-runtime. This is a system-level configuration.")
	gfs.Float64Var(&s.QPS, "kube-api-qps", s.QPS, "the qps for reconcile clients. Low qps may lead to low throughput. High qps may give stress to api-server. Raise this value if concurrent-reconciles is set to be high.")
	gfs.IntVar(&s.Burst, "kube-api-burst", s.Burst, "the burst for reconcile clients. Recommend setting it qps*2.")
	gfs.DurationVar(&s.LeaseDuration, "leader-election-lease-duration", s.LeaseDuration,
		"The duration that non-leader candidates will wait to force acquire leadership")
	gfs.DurationVar(&s.RenewDeadLine, "leader-election-renew-deadline", s.RenewDeadLine,
		"The duration that the acting controlplane will retry refreshing leadership before giving up")
	gfs.DurationVar(&s.RetryPeriod, "leader-election-retry-period", s.RetryPeriod,
		"The duration the LeaderElector clients should wait between tries of actions")
	gfs.BoolVar(&s.EnableClusterGateway, "enable-cluster-gateway", s.EnableClusterGateway, "Enable cluster-gateway to use multicluster, disabled by default.")
	gfs.BoolVar(&s.EnableClusterMetrics, "enable-cluster-metrics", s.EnableClusterMetrics, "Enable cluster-metrics-management to collect metrics from clusters with cluster-gateway, disabled by default. When this param is enabled, enable-cluster-gateway should be enabled")
	gfs.DurationVar(&s.ClusterMetricsInterval, "cluster-metrics-interval", s.ClusterMetricsInterval, "The interval that ClusterMetricsMgr will collect metrics from clusters, default value is 15 seconds.")
	gfs.StringVar(&s.ClusterGatewayTLSSecret, "cluster-gateway-tls-secret", s.ClusterGatewayTLSSecret,
		"The <namespace>/<name> of the Secret that holds the cluster-gateway serving cert. Requires --enable-cluster-gateway. If you set it, vela-core creates or renews the cert at startup and sets the caBundle of the cluster-gateway APIService when the APIService points at --cluster-gateway-service. If it is empty (the default), cert-manager or another tool must supply the cert.")
	gfs.StringVar(&s.ClusterGatewayService, "cluster-gateway-service", s.ClusterGatewayService,
		"The <namespace>/<name> of the cluster-gateway Service that the serving cert is for. Use with --cluster-gateway-tls-secret. vela-core sets the APIService caBundle only when the APIService points at this Service. If it is empty, vela-core uses the Service of the APIService.")
	gfs.BoolVar(&cuex.EnableExternalPackageForDefaultCompiler, "enable-external-package-for-default-compiler", cuex.EnableExternalPackageForDefaultCompiler, "Enable external package for default compiler")
	gfs.BoolVar(&cuex.EnableExternalPackageWatchForDefaultCompiler, "enable-external-package-watch-for-default-compiler", cuex.EnableExternalPackageWatchForDefaultCompiler, "Enable external package watch for default compiler")
	legacy.Register(gfs, "namespaced-packages", &externalpackages.LegacyNamespacedPackages, legacy.Audit,
		"Loads CueX Packages from every namespace into the shared CUE compilers, not only from the system definition namespace.")
	legacy.Register(gfs, "package-provider-insecure-tls", &externalpackages.LegacyPackageProviderInsecureTLS, legacy.Audit,
		"Calls external CueX Package providers over HTTPS without verifying their TLS certificate.")

	s.ControllerArgs.AddFlags(fss.FlagSet("controllerArgs"), s.ControllerArgs)

	cfs := fss.FlagSet("commonconfig")
	cfs.DurationVar(&commonconfig.ApplicationReSyncPeriod, "application-re-sync-period", commonconfig.ApplicationReSyncPeriod,
		"Re-sync period for application to re-sync, also known as the state-keep interval.")
	cfs.BoolVar(&commonconfig.PerfEnabled, "perf-enabled", commonconfig.PerfEnabled, "Enable performance logging for controllers, disabled by default.")

	ofs := fss.FlagSet("oam")
	ofs.StringVar(&oam.SystemDefinitionNamespace, "system-definition-namespace", "vela-system", "define the namespace of the system-level definition")

	standardcontroller.AddOptimizeFlags(fss.FlagSet("optimize"))
	standardcontroller.AddAdmissionFlags(fss.FlagSet("admission"))

	rfs := fss.FlagSet("resourcekeeper")
	rfs.IntVar(&resourcekeeper.MaxDispatchConcurrent, "max-dispatch-concurrent", 10, "Set the max dispatch concurrent number, default is 10")
	rfs.Var(decompressedSpecCeiling{}, "max-decompressed-spec-bytes",
		"The most bytes the compressed spec of one ResourceTracker or ApplicationRevision may decode to, a quantity of at "+
			"least 8Mi (e.g. 128Mi). A larger one is not decoded: its Application stops with an error naming this flag, and a "+
			"tracker that would grow past it is not written, so its resources are not dispatched. Each decode may hold this "+
			"much memory, so raise it only as far as such an object needs. It cannot be set lower than 8Mi: the zstd decoder "+
			"works in an 8MiB window whatever the ceiling, so a lower one would not lower what a decode may hold.")

	wfs := fss.FlagSet("wfTypes")
	wfs.StringVar(&s.WorkflowHTTPDenyConfigTemplateName, "workflow-http-deny-config-template-name", s.WorkflowHTTPDenyConfigTemplateName, "Discover and merge ConfigMaps produced by this ConfigTemplate in the controller namespace")
	wfs.IntVar(&wfTypes.MaxWorkflowWaitBackoffTime, "max-workflow-wait-backoff-time", 60, "Set the max workflow wait backoff time, default is 60")
	wfs.IntVar(&wfTypes.MaxWorkflowFailedBackoffTime, "max-workflow-failed-backoff-time", 300, "Set the max workflow failed backoff time, default is 300")
	wfs.IntVar(&wfTypes.MaxWorkflowStepErrorRetryTimes, "max-workflow-step-error-retry-times", 10, "Set the max workflow step error retry times, default is 10")
	wfs.DurationVar(&httpguard.MaxRequestTimeout, "max-workflow-http-timeout", httpguard.MaxRequestTimeout, "Set the longest timeout a workflow or definition HTTP request may set; a request holds a reconcile worker for its duration")
	wfs.Int64Var(&httpguard.MaxResponseBytes, "max-workflow-http-response-bytes", httpguard.MaxResponseBytes, "Set the largest response body, in bytes, a workflow or definition HTTP request may read")

	pkgmulticluster.AddFlags(fss.FlagSet("multicluster"))
	ctrlrec.AddFlags(fss.FlagSet("controllerreconciles"))
	utilfeature.DefaultMutableFeatureGate.AddFlag(fss.FlagSet("featuregate"))
	sharding.AddFlags(fss.FlagSet("sharding"))
	kfs := fss.FlagSet("klog")
	pkgclient.AddTimeoutControllerClientFlags(fss.FlagSet("controllerclient"))
	utillog.AddFlags(kfs)
	profiling.AddFlags(fss.FlagSet("profiling"))

	if s.LogDebug {
		_ = kfs.Set("v", strconv.Itoa(int(commonconfig.LogDebug)))
	}

	if s.LogFilePath != "" {
		_ = kfs.Set("logtostderr", "false")
		_ = kfs.Set("log_file", s.LogFilePath)
		_ = kfs.Set("log_file_max_size", strconv.FormatUint(s.LogFileMaxSize, 10))
	}

	return fss
}

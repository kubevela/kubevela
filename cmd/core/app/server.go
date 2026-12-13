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

package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	velaclient "github.com/kubevela/pkg/controller/client"
	"github.com/kubevela/pkg/controller/sharding"
	"github.com/kubevela/pkg/meta"
	pkgmulticluster "github.com/kubevela/pkg/multicluster"
	"github.com/kubevela/pkg/util/profiling"
	wfproviders "github.com/kubevela/workflow/pkg/providers"
	"github.com/kubevela/workflow/pkg/utils/httpguard"
	"github.com/pkg/errors"
	"github.com/spf13/cobra"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	utilfeature "k8s.io/apiserver/pkg/util/feature"
	"k8s.io/klog/v2"
	"k8s.io/klog/v2/textlogger"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlcache "sigs.k8s.io/controller-runtime/pkg/cache"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/manager/signals"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	ctrlwebhook "sigs.k8s.io/controller-runtime/pkg/webhook"

	"github.com/oam-dev/kubevela/apis/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/apis/types"
	"github.com/oam-dev/kubevela/cmd/core/app/hooks"
	"github.com/oam-dev/kubevela/cmd/core/app/options"
	"github.com/oam-dev/kubevela/pkg/auth"
	"github.com/oam-dev/kubevela/pkg/cache"
	commonconfig "github.com/oam-dev/kubevela/pkg/controller/common"
	oamv1beta1 "github.com/oam-dev/kubevela/pkg/controller/core.oam.dev/v1beta1"
	"github.com/oam-dev/kubevela/pkg/controller/core.oam.dev/v1beta1/application"
	velacuex "github.com/oam-dev/kubevela/pkg/cue/cuex"
	"github.com/oam-dev/kubevela/pkg/features"
	"github.com/oam-dev/kubevela/pkg/monitor/watcher"
	"github.com/oam-dev/kubevela/pkg/multicluster"
	"github.com/oam-dev/kubevela/pkg/oam"
	"github.com/oam-dev/kubevela/pkg/oam/renderscope"
	"github.com/oam-dev/kubevela/pkg/resourcekeeper"
	"github.com/oam-dev/kubevela/pkg/utils/common"
	"github.com/oam-dev/kubevela/pkg/utils/util"
	webhookcerts "github.com/oam-dev/kubevela/pkg/webhook/certs"
	oamwebhook "github.com/oam-dev/kubevela/pkg/webhook/core.oam.dev"
	webhookutils "github.com/oam-dev/kubevela/pkg/webhook/utils"
	"github.com/oam-dev/kubevela/version"
)

var (
	scheme             = common.Scheme
	waitSecretTimeout  = 90 * time.Second
	waitSecretInterval = 2 * time.Second
)

// NewCoreCommand creates a *cobra.Command object with default parameters
func NewCoreCommand() *cobra.Command {
	s := options.NewCoreOptions()
	cmd := &cobra.Command{
		Use:  "vela-core",
		Long: `The KubeVela controller manager is a daemon that embeds the core control loops shipped with KubeVela`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return run(signals.SetupSignalHandler(), s)
		},
		SilenceUsage: true,
		FParseErrWhitelist: cobra.FParseErrWhitelist{
			// Allow unknown flags for backward-compatibility.
			UnknownFlags: true,
		},
	}

	fs := cmd.Flags()
	namedFlagSets := s.Flags()
	for _, set := range namedFlagSets.FlagSets {
		fs.AddFlagSet(set)
	}
	meta.Name = types.VelaCoreName

	klog.InfoS("KubeVela information", "version", version.VelaVersion, "revision", version.GitRevision)
	klog.InfoS("Vela-Core init", "definition namespace", oam.SystemDefinitionNamespace)

	return cmd
}

// checkStartupBounds refuses the HTTP bounds and resource-type lists vela-core cannot run with,
// before anything starts.
func checkStartupBounds() error {
	if err := httpguard.CheckBounds(); err != nil {
		return err
	}
	return resourcekeeper.ValidateAllowResourceTypes()
}

// checkAuthentication refuses to run with AuthenticateApplication on when the identity an
// Application runs as could not be relied on.
//
// The controller acts as the identity an Application's annotations name, and only the mutating
// webhook makes those annotations the requester's: without it they are whatever the author of
// the Application wrote. So the webhook must be on, and it must not let an Application in when
// it cannot be reached. A worker shard need not serve the webhook, since the master shard does
// for every shard, so neither rule applies to one. The group pattern must be one groups can be matched against.
func checkAuthentication(authenticate, workerShard bool, s *options.CoreOptions) error {
	if !authenticate {
		return nil
	}
	const why = ": the mutating webhook is what records who wrote an Application, and where it does not, " +
		"anyone who can write an Application chooses the identity it runs as"
	switch {
	case !s.UseWebhook && !workerShard:
		return errors.New("the AuthenticateApplication feature gate needs --use-webhook" + why +
			". Turn the webhook on (admissionWebhooks.enabled in the chart) or the gate off (authentication.enabled)")
	case s.WebhookFailurePolicy == string(admissionregistrationv1.Ignore) && !workerShard:
		return errors.New("the AuthenticateApplication feature gate does not go with --webhook-failure-policy=Ignore, which admits an " +
			"Application whenever the webhook cannot be reached" + why +
			". Set the failure policy to Fail (admissionWebhooks.failurePolicy in the chart) or turn the gate off (authentication.enabled)")
	}
	return auth.CheckGroupPattern()
}

// checkStartup runs the checks vela-core must pass before anything starts. It is apart from run
// to keep run's cyclomatic complexity within the linter's bound.
func checkStartup(s *options.CoreOptions) error {
	if err := checkStartupBounds(); err != nil {
		return err
	}
	// A worker shard serves no webhook, whatever --use-webhook says: the master shard does.
	if err := checkAuthentication(utilfeature.DefaultMutableFeatureGate.Enabled(features.AuthenticateApplication),
		sharding.EnableSharding && !sharding.IsMaster(), s); err != nil {
		klog.ErrorS(err, "Refusing to start")
		return err
	}
	return nil
}

func run(ctx context.Context, s *options.CoreOptions) error {
	if err := checkStartup(s); err != nil {
		return err
	}
	s.AdmissionEval.SyncToAdmissionEvalGlobals(s.UseWebhook)
	// restartForNewCA cancels this context to restart vela-core.
	ctx, stop := context.WithCancel(ctx)
	defer stop()

	restConfig := ctrl.GetConfigOrDie()
	restConfig.UserAgent = types.KubeVelaName + "/" + version.GitRevision
	restConfig.QPS = float32(s.QPS)
	restConfig.Burst = s.Burst
	restConfig.Wrap(auth.NewImpersonatingRoundTripper)

	// Set logger (use --dev-logs=true for local development)
	if s.DevLogs {
		logOutput := newColorWriter(os.Stdout)
		klog.LogToStderr(false)
		klog.SetOutput(logOutput)
		ctrl.SetLogger(textlogger.NewLogger(textlogger.NewConfig(textlogger.Output(logOutput))))
	} else {
		ctrl.SetLogger(textlogger.NewLogger(textlogger.NewConfig()))
	}

	klog.InfoS("Kubernetes Config Loaded",
		"UserAgent", restConfig.UserAgent,
		"QPS", restConfig.QPS,
		"Burst", restConfig.Burst,
	)
	go profiling.StartProfilingServer(nil)

	// The serving certs that vela-core manages share one uncached client. A
	// cache would watch every Secret in the cluster, so the client has none.
	webhookCerts := s.UseWebhook && s.WebhookTLSSecret != ""
	gatewayCerts := s.EnableClusterGateway && s.ClusterGatewayTLSSecret != ""
	var certClient ctrlclient.Client
	if webhookCerts || gatewayCerts {
		c, err := ctrlclient.New(restConfig, ctrlclient.Options{Scheme: common.Scheme})
		if err != nil {
			return errors.Wrap(err, "failed to create client for serving cert setup")
		}
		certClient = c
	}
	var webhookTLS webhookcerts.Options
	if webhookCerts {
		var err error
		if webhookTLS, err = webhookTLSOptions(s); err != nil {
			return err
		}
		// resyncWebhookTLS sets the failurePolicy later. If the policy changes to
		// Fail before the webhook server listens, the API server rejects every
		// request until the server starts.
		if err = retryStartup(ctx, "webhook TLS", func(ctx context.Context) error {
			return ensureWebhookTLS(ctx, certClient, webhookTLS, s.CertDir, false)
		}); err != nil {
			klog.ErrorS(err, "Failed to set up webhook TLS")
			return err
		}
	}

	// wrapper the round tripper by multi cluster rewriter
	if s.EnableClusterGateway {
		if gatewayCerts {
			// Run this before multicluster.Initialize, which waits for the
			// APIService to become Available. On Kubernetes 1.36 and later, the
			// APIService is never Available without a valid caBundle.
			if err := startClusterGatewayTLS(ctx, certClient, s.ClusterGatewayTLSSecret, s.ClusterGatewayService,
				&pkgmulticluster.DefaultClusterGatewayClientOptions, restartForNewCA(stop)); err != nil {
				klog.ErrorS(err, "Failed to set up cluster-gateway TLS")
				return err
			}
		}
		client, err := multicluster.Initialize(restConfig, true)
		if err != nil {
			klog.ErrorS(err, "failed to enable multi-cluster capability")
			return err
		}

		if s.EnableClusterMetrics {
			_, err := multicluster.NewClusterMetricsMgr(context.Background(), client, s.ClusterMetricsInterval)
			if err != nil {
				klog.ErrorS(err, "failed to enable multi-cluster-metrics capability")
				return err
			}
		}
	}

	if utilfeature.DefaultMutableFeatureGate.Enabled(features.ApplyOnce) {
		commonconfig.ApplicationReSyncPeriod = s.InformerSyncPeriod
	}

	leaderElectionID := util.GenerateLeaderElectionID(types.KubeVelaName, s.ControllerArgs.IgnoreAppWithoutControllerRequirement)
	leaderElectionID += sharding.GetShardIDSuffix()
	webhookOpts, err := webhookServerOptions(s)
	if err != nil {
		klog.ErrorS(err, "Unable to configure the webhook server")
		return err
	}
	mgr, err := ctrl.NewManager(restConfig, ctrl.Options{
		Scheme: scheme,
		Metrics: metricsserver.Options{
			BindAddress: s.MetricsAddr,
		},
		LeaderElection:          s.EnableLeaderElection,
		LeaderElectionNamespace: s.LeaderElectionNamespace,
		LeaderElectionID:        leaderElectionID,
		WebhookServer:           webhookutils.ServerWithAPIServerTimeout(ctrlwebhook.NewServer(webhookOpts)),
		HealthProbeBindAddress:  s.HealthAddr,
		LeaseDuration:           &s.LeaseDuration,
		RenewDeadline:           &s.RenewDeadLine,
		RetryPeriod:             &s.RetryPeriod,
		NewClient:               velaclient.DefaultNewControllerClient,
		NewCache: cache.BuildCache(ctx,
			ctrlcache.Options{
				Scheme:     scheme,
				SyncPeriod: &s.InformerSyncPeriod,
				// SyncPeriod is configured with default value, aka. 10h. First, controller-runtime does not
				// recommend use it as a time trigger, instead, it is expected to work for failure tolerance
				// of controller-runtime. Additionally, set this value will affect not only application
				// controller but also all other controllers like definition controller. Therefore, for
				// functionalities like state-keep, they should be invented in other ways.
			},
			&v1beta1.Application{}, &v1beta1.ApplicationRevision{}, &v1beta1.ResourceTracker{},
		),
		Client: ctrlclient.Options{
			Cache: &ctrlclient.CacheOptions{
				DisableFor: cache.NewResourcesToDisableCache(),
			},
		},
	})
	if err != nil {
		klog.ErrorS(err, "Unable to create a controller manager")
		return err
	}

	if webhookCerts {
		started := mgr.GetWebhookServer().StartedChecker()
		go resyncWebhookTLS(ctx, certClient, webhookTLS, s.CertDir, func() bool { return started(nil) == nil })
	}

	// Components, traits, policies and the webhook render with the upstream
	// default compiler; give it the guarded vela/http.
	// The workflow module's own default compiler only builds the context of step groups and
	// for-each steps; vela-core hands its steps the vela-core compiler. Its loader takes Packages
	// from every namespace, so it loads none: Packages reach compilers only through
	// externalpackages, which keeps to the system namespace unless --legacy-namespaced-packages
	// lets the others in.
	wfproviders.EnableExternalPackageForDefaultCompiler = false
	wfproviders.EnableExternalPackageWatchForDefaultCompiler = false
	velacuex.GuardDefaultCompiler()
	// In vela-core every kube call a CUE provider makes belongs to an
	// Application's render or workflow; refuse one that carries no scope.
	renderscope.SetScopeRequired(true)
	controllerNamespace := resolveControllerNamespace(s.LeaderElectionNamespace)
	httpguard.SetEnhancer(controllerHTTPPolicy)
	// Use APIReader: GetClient() is cache-backed and is not ready before mgr.Start.
	if err := httpguard.LoadConfigMaps(ctx, mgr.GetAPIReader(), s.WorkflowHTTPDenyConfigTemplateName, controllerNamespace); err != nil {
		klog.ErrorS(err, "Failed to initialize workflow HTTP deny ConfigMaps",
			"template", s.WorkflowHTTPDenyConfigTemplateName, "namespace", controllerNamespace)
		return fmt.Errorf("failed to initialize workflow HTTP deny ConfigMaps: %w", err)
	}
	if err := httpguard.SetupWatcher(mgr, s.WorkflowHTTPDenyConfigTemplateName, controllerNamespace); err != nil {
		klog.ErrorS(err, "Failed to watch workflow HTTP deny ConfigMaps",
			"template", s.WorkflowHTTPDenyConfigTemplateName, "namespace", controllerNamespace)
		return fmt.Errorf("failed to watch workflow HTTP deny ConfigMaps: %w", err)
	}

	if err := registerHealthChecks(mgr); err != nil {
		klog.ErrorS(err, "Unable to register ready/health checks")
		return err
	}

	if !sharding.EnableSharding {
		if err = prepareRun(ctx, mgr, s); err != nil {
			return err
		}
	} else {
		if err = prepareRunInShardingMode(ctx, mgr, s); err != nil {
			return err
		}
	}

	klog.Info("Start the vela application monitor")
	informer, err := mgr.GetCache().GetInformer(ctx, &v1beta1.Application{})
	if err != nil {
		klog.ErrorS(err, "Unable to get informer for application")
	}
	watcher.StartApplicationMetricsWatcher(informer)

	if err := mgr.Start(ctx); err != nil {
		klog.ErrorS(err, "Failed to run manager")
		return err
	}
	if s.LogFilePath != "" {
		klog.Flush()
	}
	klog.Info("Safely stops Program...")
	return nil
}

func prepareRunInShardingMode(ctx context.Context, mgr manager.Manager, s *options.CoreOptions) error {
	if sharding.IsMaster() {
		klog.Infof("controller running in sharding mode, current shard is master")
		if !utilfeature.DefaultMutableFeatureGate.Enabled(features.DisableWebhookAutoSchedule) {
			go sharding.DefaultScheduler.Get().Start(ctx)
		}
		if err := prepareRun(ctx, mgr, s); err != nil {
			return err
		}
	} else {
		klog.Infof("controller running in sharding mode, current shard id: %s", sharding.ShardID)
		if err := application.Setup(mgr, *s.ControllerArgs); err != nil {
			return err
		}
	}

	return nil
}

func prepareRun(ctx context.Context, mgr manager.Manager, s *options.CoreOptions) error {
	if s.UseWebhook {
		klog.InfoS("Enable webhook", "server port", strconv.Itoa(s.WebhookPort))
		oamwebhook.Register(mgr, *s.ControllerArgs)
		if err := waitWebhookSecretVolume(s.CertDir, waitSecretTimeout, waitSecretInterval); err != nil {
			klog.ErrorS(err, "Unable to get webhook secret")
			return err
		}
	}

	if err := oamv1beta1.Setup(mgr, *s.ControllerArgs); err != nil {
		klog.ErrorS(err, "Unable to setup the oam controller")
		return err
	}

	if err := multicluster.InitClusterInfo(mgr.GetConfig()); err != nil {
		klog.ErrorS(err, "Init control plane cluster info")
		return err
	}

	klog.Info("Start the vela controller manager")
	for _, hook := range []hooks.PreStartHook{hooks.NewSystemCRDValidationHook()} {
		if err := hook.Run(ctx); err != nil {
			return fmt.Errorf("failed to run hook %T: %w", hook, err)
		}
	}

	return nil
}

// registerHealthChecks is used to create readiness&liveness probes
func registerHealthChecks(mgr ctrl.Manager) error {
	klog.Info("Create readiness/health check")
	if err := mgr.AddReadyzCheck("ping", healthz.Ping); err != nil {
		return err
	}
	// TODO: change the health check to be different from readiness check
	return mgr.AddHealthzCheck("ping", healthz.Ping)
}

// waitWebhookSecretVolume waits for webhook secret ready to avoid mgr running crash
func waitWebhookSecretVolume(certDir string, timeout, interval time.Duration) error {
	start := time.Now()
	for {
		time.Sleep(interval)
		if time.Since(start) > timeout {
			return fmt.Errorf("getting webhook secret timeout after %s", timeout.String())
		}
		klog.InfoS("Wait webhook secret", "time consumed(second)", int64(time.Since(start).Seconds()),
			"timeout(second)", int64(timeout.Seconds()))
		if _, err := os.Stat(certDir); !os.IsNotExist(err) {
			ready := func() bool {
				f, err := os.Open(filepath.Clean(certDir))
				if err != nil {
					return false
				}
				defer func() {
					if err := f.Close(); err != nil {
						klog.Error(err, "Failed to close file")
					}
				}()
				// check if dir is empty
				if _, err := f.Readdir(1); errors.Is(err, io.EOF) {
					return false
				}
				// check if secret files are empty
				err = filepath.Walk(certDir, func(path string, info os.FileInfo, err error) error {
					// even Cert dir is created, cert files are still empty for a while
					if info.Size() == 0 {
						return errors.New("secret is not ready")
					}
					return nil
				})
				if err == nil {
					klog.InfoS("Webhook secret is ready", "time consumed(second)",
						int64(time.Since(start).Seconds()))
					return true
				}
				return false
			}()
			if ready {
				return nil
			}
		}
	}
}

// resolveControllerNamespace returns the namespace that holds the workflow HTTP deny ConfigMaps.
func resolveControllerNamespace(leaderElectionNamespace string) string {
	// The deny ConfigMaps live with the controller, so its own namespace comes
	// first. The leader-election namespace only says where the lease lives.
	if ns := strings.TrimSpace(os.Getenv("POD_NAMESPACE")); ns != "" {
		return ns
	}
	if ns := strings.TrimSpace(leaderElectionNamespace); ns != "" {
		return ns
	}
	return "vela-system"
}

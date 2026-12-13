<div style="text-align: center">
  <p align="center">
    <img src="https://raw.githubusercontent.com/kubevela/kubevela.io/main/docs/resources/KubeVela-03.png">
    <br><br>
    <i>Make shipping applications more enjoyable.</i>
  </p>
</div>

![Build status](https://github.com/kubevela/kubevela/workflows/E2E/badge.svg)
[![Go Report Card](https://goreportcard.com/badge/github.com/kubevela/kubevela)](https://goreportcard.com/report/github.com/kubevela/kubevela)
![Docker Pulls](https://img.shields.io/docker/pulls/oamdev/vela-core)
[![codecov](https://codecov.io/gh/kubevela/kubevela/branch/master/graph/badge.svg)](https://codecov.io/gh/kubevela/kubevela)
[![LICENSE](https://img.shields.io/github/license/kubevela/kubevela.svg?style=flat-square)](/LICENSE)
[![Releases](https://img.shields.io/github/release/kubevela/kubevela/all.svg?style=flat-square)](https://github.com/kubevela/kubevela/releases)
[![TODOs](https://img.shields.io/endpoint?url=https://api.tickgit.com/badge?repo=github.com/kubevela/kubevela)](https://www.tickgit.com/browse?repo=github.com/kubevela/kubevela)
[![Twitter](https://img.shields.io/twitter/url?style=social&url=https%3A%2F%2Ftwitter.com%2Foam_dev)](https://twitter.com/oam_dev)
[![Artifact HUB](https://img.shields.io/endpoint?url=https://artifacthub.io/badge/repository/kubevela)](https://artifacthub.io/packages/search?repo=kubevela)
[![CII Best Practices](https://bestpractices.coreinfrastructure.org/projects/4602/badge)](https://bestpractices.coreinfrastructure.org/projects/4602)

# KubeVela helm chart

KubeVela is a modern application platform that makes it easier and faster to deliver and manage applications across hybrid,
multi-cloud environments. At the mean time, it is highly extensible and programmable, which can adapt to your needs as they grow.

## TL;DR

```bash
helm repo add kubevela https://kubevela.github.io/charts
helm repo update
helm install --create-namespace -n vela-system kubevela kubevela/vela-core --wait
```

## Prerequisites

- Kubernetes >= v1.19 && < v1.22
  
## Parameters

### KubeVela core parameters

| Name                                                | Description                                                                                                                                                                                                       | Value   |
| --------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------- |
| `systemDefinitionNamespace`                         | System definition namespace, if unspecified, will use built-in variable `.Release.Namespace`.                                                                                                                     | `nil`   |
| `applicationRevisionLimit`                          | Application revision limit                                                                                                                                                                                        | `2`     |
| `definitionRevisionLimit`                           | Definition revision limit                                                                                                                                                                                         | `2`     |
| `concurrentReconciles`                              | concurrentReconciles is the concurrent reconcile number of the controller                                                                                                                                         | `4`     |
| `controllerArgs.reSyncPeriod`                       | The period for resync the applications                                                                                                                                                                            | `5m`    |
| `controllerArgs.defaultAutoRevision`                | Default for autoRevision when neither the auto-revision annotation nor the policy template sets it                                                                                                                | `false` |
| `controllerArgs.defaultApplyPolicyUpdates`          | Default for applyPolicyUpdates when neither the apply-policy-updates annotation nor the policy template sets it                                                                                                   | `false` |
| `controllerArgs.defaultApplyDataChanges`            | Default for applyDataChanges when neither the apply-data-changes annotation nor the policy template sets it                                                                                                       | `false` |
| `controllerArgs.allowNamespaceGlobalPolicies`       | Whether global policies outside vela-system apply to the applications in their namespace                                                                                                                          | `true`  |
| `controllerArgs.allowSkipGlobalPolicies`            | Whether applications may opt out of global policies with the policy.oam.dev/skip-global annotation                                                                                                                | `true`  |
| `controllerArgs.enableDefinitionClusterScopedTypes` | Whether a component or trait definition in the system definition namespace may grant, in its definition.oam.dev/allowed-cluster-scoped-types annotation, cluster-scoped kinds to Applications in other namespaces | `false` |

### KubeVela workflow parameters

| Name                                                    | Description                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                       | Value                                                              |
| ------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------ |
| `workflow.enableSuspendOnFailure`                       | Enable suspend on workflow failure                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                | `false`                                                            |
| `workflow.enableExternalPackageForDefaultCompiler`      | Enable external package for default cuex compiler                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 | `true`                                                             |
| `workflow.enableExternalPackageWatchForDefaultCompiler` | Enable external package watch for default cuex compiler                                                                                                                                                                                                                                                                                                                                                                                                                                                                           | `false`                                                            |
| `workflow.enableCUEVersionCompatibility`                | Automatically rewrite legacy CUE syntax in stored definitions at render time                                                                                                                                                                                                                                                                                                                                                                                                                                                      | `true`                                                             |
| `workflow.cueCompatibilityCacheSize`                    | Maximum number of CUE templates to cache after version compatibility rewriting (0 disables caching)                                                                                                                                                                                                                                                                                                                                                                                                                               | `512`                                                              |
| `workflow.cueUpgradeListConcatEnabled`                  | Enable list concat/list arithmetic compatibility rewrite pass                                                                                                                                                                                                                                                                                                                                                                                                                                                                     | `true`                                                             |
| `workflow.cueUpgradeErrorFieldLabelEnabled`             | Enable error field-label compatibility rewrite pass                                                                                                                                                                                                                                                                                                                                                                                                                                                                               | `true`                                                             |
| `workflow.cueUpgradeBoolDefaultGuardEnabled`            | Enable bool default-guard hazard compatibility rewrite pass                                                                                                                                                                                                                                                                                                                                                                                                                                                                       | `false`                                                            |
| `workflow.cueUpgradeGenericDefaultGuardEnabled`         | Enable generic default-guard hazard compatibility rewrite pass                                                                                                                                                                                                                                                                                                                                                                                                                                                                    | `false`                                                            |
| `workflow.cueUpgradeKeepValidatorsSingletonEnabled`     | Enable keepvalidators singleton concretization compatibility pass                                                                                                                                                                                                                                                                                                                                                                                                                                                                 | `false`                                                            |
| `workflow.cueUpgradeEvalv3SelfRefGuardEnabled`          | Enable evalv3 self-reference default-guard compatibility rewrite pass                                                                                                                                                                                                                                                                                                                                                                                                                                                             | `false`                                                            |
| `workflow.backoff.maxTime.waitState`                    | The max backoff time of workflow in a wait condition                                                                                                                                                                                                                                                                                                                                                                                                                                                                              | `60`                                                               |
| `workflow.backoff.maxTime.failedState`                  | The max backoff time of workflow in a failed condition                                                                                                                                                                                                                                                                                                                                                                                                                                                                            | `300`                                                              |
| `workflow.step.errorRetryTimes`                         | The max retry times of a failed workflow step                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     | `10`                                                               |
| `workflow.http.maxTimeout`                              | The longest timeout a workflow or definition HTTP request may set, a positive Go duration with a unit (60s, 1m30s)                                                                                                                                                                                                                                                                                                                                                                                                                | `60s`                                                              |
| `workflow.http.maxResponseBytes`                        | The largest response body, in bytes, a workflow or definition HTTP request may read, a positive whole number (1048576, not 1Mi)                                                                                                                                                                                                                                                                                                                                                                                                   | `1048576`                                                          |
| `workflow.httpDeny.configTemplateName`                  | ConfigTemplate name and discovery label value. The chart templates the controller flag, the ConfigTemplate and the CUE labels from this one value. Discovery only reads ConfigMaps in the controller namespace. Must be a string of dot-separated parts made of lowercase letters, digits and -, each starting and ending with a letter or digit, at most 63 characters in total; quote a name that YAML would read as a number, a boolean or null. Empty disables discovery and skips installing the template/default ConfigMap. | `vela-core-http-deny`                                              |
| `workflow.httpDeny.installConfigTemplate`               | Install the workflow-http-deny ConfigTemplate into the release namespace                                                                                                                                                                                                                                                                                                                                                                                                                                                          | `true`                                                             |
| `workflow.httpDeny.defaultConfig.enabled`               | Install a labeled default denylist ConfigMap                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      | `true`                                                             |
| `workflow.httpDeny.defaultConfig.name`                  | Name of the shipped default denylist ConfigMap (unique per chart)                                                                                                                                                                                                                                                                                                                                                                                                                                                                 | `vela-core-http-deny-default`                                      |
| `workflow.httpDeny.defaultConfig.denyHosts`             | Default deny hostnames                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            | `["metadata.google.internal"]`                                     |
| `workflow.httpDeny.defaultConfig.denyCIDRs`             | Default deny CIDRs and addresses                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  | `["169.254.0.0/16","fe80::/10","fd00:ec2::254","100.100.100.200"]` |

### KubeVela Helm cache parameters

| Name                      | Description                                                                                                                                                                                               | Value       |
| ------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------- |
| `helmCache.maxBytes`      | Maximum number of bytes to keep in the Helm chart cache. Tune this down on memory-constrained deployments (the default 256MiB can be a quarter of a 1Gi container). Set to 0 to use the built-in default. | `268435456` |
| `helmCache.sweepInterval` | How often the Helm chart cache sweeps expired entries (e.g. "60s"). The sweep shares the lock with Get and Put, so a very small interval raises lock contention. Set to 0 to use the built-in default.    | `60s`       |
| `helmCache.immutableTTL`  | Cluster-wide default cache TTL for immutable (semver) chart versions. Used only when a component does not set options.cache.immutableTTL. Set to 0 to use the built-in default (24h).                     | `24h`       |
| `helmCache.mutableTTL`    | Cluster-wide default cache TTL for mutable chart tags. Used only when a component does not set options.cache.mutableTTL. Set to 0 to use the built-in default (5m).                                       | `5m`        |

### KubeVela compressed spec parameters

| Name                                  | Description                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  | Value  |
| ------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ | ------ |
| `compressedSpec.maxDecompressedBytes` | The most the compressed spec of one ResourceTracker or ApplicationRevision may decode to, a whole number of bytes or a quantity such as 128Mi, of at least 8Mi (the zstd decoder works in an 8MiB window whatever the limit, so a lower one would not lower its memory). A larger one is not decoded: its Application stops with an error naming this limit, and a ResourceTracker that would grow past it is not written, so its resources are not dispatched. Raise it for an Application whose trackers or revisions need more (the error states the size); each decode may hold this much memory. Do not delete such a ResourceTracker instead: that leaves the resources it records untracked. The vela CLI reads them with its own limit, raised with the environment variable VELA_MAX_DECOMPRESSED_SPEC_BYTES (same form); without it, commands that read such an object (vela cluster detach, vela delete --interactive) refuse and change nothing. | `64Mi` |

### KubeVela controller parameters

| Name                        | Description                                                                  | Value              |
| --------------------------- | ---------------------------------------------------------------------------- | ------------------ |
| `replicaCount`              | KubeVela controller replica count                                            | `1`                |
| `imageRegistry`             | Image registry                                                               | `""`               |
| `image.repository`          | Image repository                                                             | `oamdev/vela-core` |
| `image.tag`                 | Image tag                                                                    | `latest`           |
| `image.pullPolicy`          | Image pull policy                                                            | `Always`           |
| `resources.limits.cpu`      | KubeVela controller's cpu limit                                              | `500m`             |
| `resources.limits.memory`   | KubeVela controller's memory limit                                           | `1Gi`              |
| `resources.requests.cpu`    | KubeVela controller's cpu request                                            | `50m`              |
| `resources.requests.memory` | KubeVela controller's memory request                                         | `20Mi`             |
| `extraEnvs`                 | Extra environment variables to inject into the KubeVela controller container | `[]`               |
| `webhookService.type`       | KubeVela webhook service type                                                | `ClusterIP`        |
| `webhookService.port`       | KubeVela webhook service port                                                | `9443`             |
| `healthCheck.port`          | KubeVela health check port                                                   | `9440`             |

### KubeVela controller optimization parameters

| Name                                                         | Description                                                                                                                                                                                                                      | Value   |
| ------------------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------- |
| `optimize.cachedGvks`                                        | Optimize types of resources to be cached.                                                                                                                                                                                        | `""`    |
| `optimize.markWithProb`                                      | Optimize ResourceTracker GC by only run mark with probability. Side effect: outdated ResourceTracker might not be able to be removed immediately.                                                                                | `0.1`   |
| `optimize.disableComponentRevision`                          | Optimize componentRevision by disabling the creation and gc                                                                                                                                                                      | `true`  |
| `optimize.disableApplicationRevision`                        | Optimize ApplicationRevision by disabling the creation and gc.                                                                                                                                                                   | `false` |
| `optimize.enableInMemoryWorkflowContext`                     | Optimize workflow by use in-memory context.                                                                                                                                                                                      | `false` |
| `optimize.disableResourceApplyDoubleCheck`                   | Optimize workflow by ignoring resource double check after apply.                                                                                                                                                                 | `false` |
| `optimize.enableResourceTrackerDeleteOnlyTrigger`            | Optimize resourcetracker by only trigger reconcile when resourcetracker is deleted.                                                                                                                                              | `true`  |
| `featureGates.gzipResourceTracker`                           | compress ResourceTracker using gzip (good) before being stored. This is reduces network throughput when dealing with huge ResourceTrackers.                                                                                      | `false` |
| `featureGates.zstdResourceTracker`                           | compress ResourceTracker using zstd (fast and good) before being stored. This is reduces network throughput when dealing with huge ResourceTrackers. Note that zstd will be prioritized if you enable other compression options. | `true`  |
| `featureGates.applyOnce`                                     | if enabled, the apply-once feature will be applied to all applications, no state-keep and no resource data storage in ResourceTracker                                                                                            | `false` |
| `featureGates.multiStageComponentApply`                      | if enabled, the multiStageComponentApply feature will be combined with the stage field in TraitDefinition to complete the multi-stage apply.                                                                                     | `true`  |
| `featureGates.gzipApplicationRevision`                       | compress apprev using gzip (good) before being stored. This is reduces network throughput when dealing with huge apprevs.                                                                                                        | `false` |
| `featureGates.zstdApplicationRevision`                       | compress apprev using zstd (fast and good) before being stored. This is reduces network throughput when dealing with huge apprevs. Note that zstd will be prioritized if you enable other compression options.                   | `true`  |
| `featureGates.preDispatchDryRun`                             | enable dryrun before dispatching resources. Enable this flag can help prevent unsuccessful dispatch resources entering resourcetracker and improve the user experiences of gc but at the cost of increasing network requests.    | `true`  |
| `featureGates.validateComponentWhenSharding`                 | enable component validation in webhook when sharding mode enabled                                                                                                                                                                | `false` |
| `featureGates.disableWebhookAutoSchedule`                    | disable auto schedule for application mutating webhook when sharding enabled                                                                                                                                                     | `false` |
| `featureGates.disableBootstrapClusterInfo`                   | disable the cluster info bootstrap at the starting of the controller                                                                                                                                                             | `false` |
| `featureGates.informerCacheFilterUnnecessaryFields`          | filter unnecessary fields for informer cache                                                                                                                                                                                     | `true`  |
| `featureGates.sharedDefinitionStorageForApplicationRevision` | use definition cache to reduce duplicated definition storage for application revision, must be used with InformerCacheFilterUnnecessaryFields                                                                                    | `true`  |
| `featureGates.disableWorkflowContextConfigMapCache`          | disable the workflow context's configmap informer cache                                                                                                                                                                          | `true`  |
| `featureGates.enableCueValidation`                           | enable the strict cue validation for cue required parameter fields                                                                                                                                                               | `false` |
| `featureGates.enableApplicationStatusMetrics`                | enable application status metrics and structured logging                                                                                                                                                                         | `false` |
| `featureGates.validateResourcesExist`                        | enable webhook validation to check if resource types referenced in definition templates exist in the cluster                                                                                                                     | `false` |
| `featureGates.enableApplicationScopedPolicies`               | enable Application-scoped PolicyDefinitions that transform Application CR before rendering (Alpha)                                                                                                                               | `false` |
| `featureGates.enableGlobalPolicies`                          | enable automatic discovery and application of global PolicyDefinitions to all Applications (Alpha)                                                                                                                               | `false` |
| `featureGates.enableCueExpVariable`                          | inject the CUE_EXPERIMENT env var (evalv3=0,keepvalidators=0) into the controller to disable experimental CUE features during the v0.14.x migration window                                                                       | `true`  |
| `featureGates.disableWorkflowHTTP`                           | disable outbound HTTP from workflow request/webhook steps                                                                                                                                                                        | `false` |
| `featureGates.blockPrivateHTTPAddresses`                     | block workflow outbound HTTP to RFC-1918 and ULA destinations                                                                                                                                                                    | `false` |

### Legacy behaviour parameters

| Name                                | Description                                                                                                                                                                                                                                                                                                     | Value   |
| ----------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------- |
| `legacy.clusterScopedReads`         | Keep kube get and list from templates and workflow steps reaching cluster-scoped objects (--legacy-cluster-scoped-reads)                                                                                                                                                                                        | `audit` |
| `legacy.clusterScopedWrites`        | Keep cluster-scoped writes by definitions outside the system definition namespace, and by Applications outside it that their Namespace does not allow (--legacy-cluster-scoped-writes)                                                                                                                          | `audit` |
| `legacy.crossNamespaceReads`        | Keep kube get and list from templates and workflow steps reaching any namespace and other clusters (--legacy-cross-namespace-reads)                                                                                                                                                                             | `audit` |
| `legacy.crossNamespaceWrites`       | Keep definitions installed outside the system definition namespace writing to any namespace and other clusters, and Applications outside the system definition namespace writing into it (--legacy-cross-namespace-writes)                                                                                      | `audit` |
| `legacy.fluxTreeLabels`             | Keep counting every object carrying a Flux HelmRelease's or Kustomization's name and namespace labels as its child in the resource tree, not only what it manages (--legacy-flux-tree-labels)                                                                                                                   | `audit` |
| `legacy.namespacedPackages`         | Keep loading CueX Packages from every namespace, not only the system definition namespace (--legacy-namespaced-packages)                                                                                                                                                                                        | `audit` |
| `legacy.packageProviderInsecureTLS` | Keep calling CueX Package providers over HTTPS without verifying their certificate (--legacy-package-provider-insecure-tls)                                                                                                                                                                                     | `audit` |
| `legacy.pinnedRevisionOwner`        | Keep letting an Application pinned with app.oam.dev/publishVersion render from an ApplicationRevision the controller did not create for it (--legacy-pinned-revision-owner)                                                                                                                                     | `audit` |
| `legacy.platformPolicyHelm`         | Keep letting Application-scoped and global policies installed in the system definition namespace import vela/helm (--legacy-platform-policy-helm)                                                                                                                                                               | `audit` |
| `legacy.refObjectsClusterScoped`    | Keep letting ref-objects refer to cluster-scoped kinds when --ref-objects-available-scope=namespace (--legacy-ref-objects-cluster-scoped)                                                                                                                                                                       | `audit` |
| `legacy.revisionWrites`             | Keep letting users other than vela-core and revisionWriters create ApplicationRevisions or change what they render from, except revisions an Application controls, which no setting covers while vela-core's own identity is resolved; when it is not, those follow this setting too (--legacy-revision-writes) | `audit` |
| `legacy.serviceAccountRoleVerbs`    | Keep letting the service-account trait grant a ServiceAccount outside vela-system escalate or bind on roles, clusterroles or every resource (*), impersonate on users, groups, serviceaccounts, uids, userextras/<key> or every resource, or the * verb on any of those (--legacy-service-account-role-verbs)   | `audit` |
| `legacy.terraformSharedCache`       | Keep reading a remote Terraform module whose own clone fails from a same-named definition's clone of it in another namespace (--legacy-terraform-shared-cache)                                                                                                                                                  | `audit` |
| `legacy.workflowContextReference`   | Keep copying into an ApplicationRevision the workflow context ConfigMap its Application's status names when that is not the Application's own (--legacy-workflow-context-reference)                                                                                                                             | `audit` |
| `legacy.workloadReadProviders`      | Keep vela/kube #Get and #List callable from component, trait and default-scope policy templates; not recommended and never documented (--legacy-workload-read-providers)                                                                                                                                        | `audit` |

### ApplicationRevision parameters

| Name              | Description                                                                                                                                                                                                           | Value |
| ----------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----- |
| `revisionWriters` | Users, or groups as group:<name>, besides vela-core that may create ApplicationRevisions or change their spec, owner references, labels or annotations, such as a backup tool that restores them (--revision-writers) | `[]`  |

### Builtin definitions parameters

| Name                                           | Description                                                           | Value                                                                             |
| ---------------------------------------------- | --------------------------------------------------------------------- | --------------------------------------------------------------------------------- |
| `builtinDefinitions.job.image.repository`      | Image the builtin definitions Job runs kubectl from                   | `alpine/k8s`                                                                      |
| `builtinDefinitions.job.image.tag`             | Image tag of the builtin definitions Job                              | `1.34.13@sha256:4011c68d73de6803987509ad1ab9520124a27e31484e3f0e45f95a74ecac7a45` |
| `builtinDefinitions.job.image.pullPolicy`      | Image pull policy of the builtin definitions Job                      | `IfNotPresent`                                                                    |
| `builtinDefinitions.job.rolloutTimeoutSeconds` | How long the Job waits for the controller to roll out before applying | `300`                                                                             |
| `builtinDefinitions.job.applyRetries`          | How many times the Job applies the definitions before failing         | `6`                                                                               |

### MultiCluster parameters

| Name                                                          | Description                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      | Value                                                                            |
| ------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------- |
| `multicluster.enabled`                                        | Whether to enable multi-cluster                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  | `true`                                                                           |
| `multicluster.metrics.enabled`                                | Whether to enable multi-cluster metrics collect                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  | `false`                                                                          |
| `multicluster.clusterGateway.direct`                          | controller will connect to ClusterGateway directly instead of going to Kubernetes APIServer                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      | `true`                                                                           |
| `multicluster.clusterGateway.replicaCount`                    | ClusterGateway replica count                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     | `1`                                                                              |
| `multicluster.clusterGateway.port`                            | ClusterGateway port                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              | `9443`                                                                           |
| `multicluster.clusterGateway.image.repository`                | ClusterGateway image repository                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  | `oamdev/cluster-gateway`                                                         |
| `multicluster.clusterGateway.image.tag`                       | ClusterGateway image tag, optionally with an @sha256 digest to pin the image                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     | `v1.9.3@sha256:65893ce462d3a5f325e16514c076466499ed666dd6c68f67c52970f510326dbe` |
| `multicluster.clusterGateway.image.pullPolicy`                | ClusterGateway image pull policy                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 | `IfNotPresent`                                                                   |
| `multicluster.clusterGateway.resources.requests.cpu`          | ClusterGateway cpu request                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                       | `50m`                                                                            |
| `multicluster.clusterGateway.resources.requests.memory`       | ClusterGateway memory request                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                    | `20Mi`                                                                           |
| `multicluster.clusterGateway.resources.limits.cpu`            | ClusterGateway cpu limit                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                         | `500m`                                                                           |
| `multicluster.clusterGateway.resources.limits.memory`         | ClusterGateway memory limit                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      | `200Mi`                                                                          |
| `multicluster.clusterGateway.secureTLS.enabled`               | Whether to enable secure TLS. When secure TLS and multicluster.enabled are on and cert-manager is off, the chart starts vela-core with --cluster-gateway-tls-secret, so vela-core generates the cluster-gateway serving cert at startup and sets the APIService caBundle when the APIService points at the chart's cluster-gateway Service                                                                                                                                                                                                                                                                                                                                                                                                                                                                                       | `true`                                                                           |
| `multicluster.clusterGateway.secureTLS.certPath`              | Path to the certificate file                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     | `/etc/k8s-cluster-gateway-certs`                                                 |
| `multicluster.clusterGateway.secureTLS.certManager.enabled`   | Whether to enable cert-manager                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   | `false`                                                                          |
| `multicluster.clusterGateway.clientGroupIdentityPenetration`  | Have cluster-gateway send requests from users in group kubevela:client (the kubeconfigs vela auth gen-kubeconfig generates for a user) to managed clusters as those users, so each managed cluster's RBAC applies to them. Managed clusters must be joined with a credential that can impersonate users, groups and userextras. Needs cluster-gateway v1.9.3 or later: while this is on, the chart refuses a multicluster.clusterGateway.image.tag older than v1.9.3 or a v1.9.3 or v1.10.0 prerelease, such as the previous chart's default tag that helm upgrade --reuse-values keeps (set the tag, or upgrade without --reuse-values); a tag that is not a version is not checked. Set false only to keep the earlier behaviour, where, with authentication.enabled false, those requests use the cluster's stored credential | `true`                                                                           |
| `multicluster.clusterGateway.serviceMonitor.enabled`          | Whether to enable service monitor                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                | `false`                                                                          |
| `multicluster.clusterGateway.serviceMonitor.additionalLabels` | Additional labels for service monitor                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            | `{}`                                                                             |

### Test parameters

| Name                  | Description         | Value                |
| --------------------- | ------------------- | -------------------- |
| `test.app.repository` | Test app repository | `oamdev/hello-world` |
| `test.app.tag`        | Test app tag        | `v1`                 |
| `test.k8s.repository` | Test k8s repository | `oamdev/alpine-k8s`  |
| `test.k8s.tag`        | Test k8s tag        | `1.18.2`             |

### Common parameters

| Name                                           | Description                                                                                                                                                        | Value                |
| ---------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------ | -------------------- |
| `imagePullSecrets`                             | Image pull secrets                                                                                                                                                 | `[]`                 |
| `nameOverride`                                 | Override name                                                                                                                                                      | `""`                 |
| `fullnameOverride`                             | Fullname override                                                                                                                                                  | `""`                 |
| `serviceAccount.create`                        | Specifies whether a service account should be created                                                                                                              | `true`               |
| `serviceAccount.annotations`                   | Annotations to add to the service account                                                                                                                          | `{}`                 |
| `serviceAccount.name`                          | The name of the service account to use. If not set and create is true, a name is generated using the fullname template                                             | `nil`                |
| `nodeSelector`                                 | Node selector                                                                                                                                                      | `{}`                 |
| `tolerations`                                  | Tolerations                                                                                                                                                        | `[]`                 |
| `affinity`                                     | Affinity                                                                                                                                                           | `{}`                 |
| `rbac.create`                                  | Specifies whether a RBAC role should be created                                                                                                                    | `true`               |
| `logDebug`                                     | Enable debug logs for development purpose                                                                                                                          | `false`              |
| `devLogs`                                      | Enable formatted logging support for development purpose                                                                                                           | `false`              |
| `logFilePath`                                  | If non-empty, write log files in this path                                                                                                                         | `""`                 |
| `logFileMaxSize`                               | Defines the maximum size a log file can grow to. Unit is megabytes. If the value is 0, the maximum file size is unlimited.                                         | `1024`               |
| `admissionWebhookTimeout`                      | Timeout seconds for admission webhooks                                                                                                                             | `10`                 |
| `kubeClient.qps`                               | The qps for reconcile clients                                                                                                                                      | `400`                |
| `kubeClient.burst`                             | The burst for reconcile clients                                                                                                                                    | `600`                |
| `authentication.enabled`                       | Enable authentication framework for applications                                                                                                                   | `false`              |
| `authentication.withUser`                      | Application authentication will impersonate as the request User (must be true for security)                                                                        | `true`               |
| `authentication.defaultUser`                   | Application authentication will impersonate as the User if no user provided or withUser is false                                                                   | `kubevela:vela-core` |
| `authentication.groupPattern`                  | Application authentication will impersonate as the request Group that matches the pattern                                                                          | `kubevela:*`         |
| `authorization.definitionValidationEnabled`    | Enable definition permission validation for RBAC checks on definitions                                                                                             | `false`              |
| `sharding.enabled`                             | When sharding enabled, the controller will run as master mode. Refer to https://github.com/kubevela/kubevela/blob/master/design/vela-core/sharding.md for details. | `false`              |
| `sharding.schedulableShards`                   | The shards available for scheduling. If empty, dynamic discovery will be used.                                                                                     | `""`                 |
| `core.metrics.enabled`                         | Enable metrics for vela-core                                                                                                                                       | `false`              |
| `core.metrics.serviceMonitor.enabled`          | Enable service monitor for metrics                                                                                                                                 | `false`              |
| `core.metrics.serviceMonitor.additionalLabels` | Additional labels for service monitor                                                                                                                              | `{}`                 |


## Admission webhook access

By default any client that can reach the webhook Service (any pod in the cluster) can POST
AdmissionReviews to vela-core directly, bypassing the API server's authentication and RBAC, and
drive the admission evaluation. Both controls below are off by default; turn on one or both to keep
callers to the kube-apiserver.

| Name                                          | Description                                                                                                                                                       | Value    |
| --------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------- |
| `admissionWebhooks.clientAuth.enabled`        | Require every webhook caller to present a client cert signed by the CA in `caSecretName` (mutual TLS); vela-core gets `--webhook-client-ca-file`. Not with `admissionWebhooks.appConversion.enabled`. | `false`  |
| `admissionWebhooks.clientAuth.caSecretName`   | Secret in the release namespace holding the PEM CA that signs the kube-apiserver's admission client cert. Required with `clientAuth.enabled`.                       | `""`     |
| `admissionWebhooks.clientAuth.caSecretKey`    | Key of that Secret holding the CA.                                                                                                                                 | `ca.crt` |
| `admissionWebhooks.networkPolicy.enabled`     | Render a NetworkPolicy that admits only the peers in `from` to the webhook port of vela-core's pods; every other TCP port stays open. Needs `admissionWebhooks.enabled`, Kubernetes 1.25 or later and a CNI that enforces NetworkPolicy. | `false`  |
| `admissionWebhooks.networkPolicy.from`        | NetworkPolicyPeer list (`ipBlock`, `namespaceSelector`, `podSelector`) allowed to reach the webhook port. Must not be empty when enabled.                           | `[]`     |

**Mutual TLS (`clientAuth`).** The kube-apiserver presents a client cert to admission webhooks only
when its AdmissionConfiguration tells it to, so this needs control of the API server flags
(self-managed control planes, kubeadm, kind). Issue a client cert from a CA you keep, store the CA in
the Secret named by `caSecretName` (create it before installing or enabling `clientAuth`; the pod
cannot start without it), and start the API server with
`--admission-control-config-file` pointing at:

```yaml
apiVersion: apiserver.config.k8s.io/v1
kind: AdmissionConfiguration
plugins:
  - name: ValidatingAdmissionWebhook
    configuration:
      apiVersion: apiserver.config.k8s.io/v1
      kind: WebhookAdmissionConfiguration
      kubeConfigFile: /etc/kubernetes/admission/webhook-kubeconfig.yaml
  - name: MutatingAdmissionWebhook
    configuration:
      apiVersion: apiserver.config.k8s.io/v1
      kind: WebhookAdmissionConfiguration
      kubeConfigFile: /etc/kubernetes/admission/webhook-kubeconfig.yaml
```

where the kubeconfig has a user entry named after the webhook Service host
(`vela-core-webhook.vela-system.svc` for a release in `vela-system`; the Service listens on 443,
so the name carries no port):

```yaml
apiVersion: v1
kind: Config
users:
  - name: vela-core-webhook.vela-system.svc
    user:
      client-certificate: /etc/kubernetes/admission/vela-webhook-client.crt
      client-key: /etc/kubernetes/admission/vela-webhook-client.key
```

vela-core reads the CA at startup, so restart it after rotating the CA. The API server calls CRD
conversion webhooks without this client cert, so `clientAuth` cannot be combined with
`admissionWebhooks.appConversion.enabled`; the chart and vela-core both refuse the combination.

**NetworkPolicy (`networkPolicy`).** Works where the API server flags are out of reach. The API
server is usually not a pod, so express it as an `ipBlock`: on most managed clusters the control
plane reaches the nodes from a fixed private range (for example the GKE control-plane CIDR, or the
VPC/subnet range on EKS and AKS), and on self-managed clusters the API server endpoints are listed
by `kubectl get endpoints kubernetes -n default`. With a webhook `failurePolicy` of `Fail`, a `from`
that leaves the API server out blocks every write the webhooks cover, so verify it on a test
cluster first. The rule that keeps vela-core's other ports open uses port ranges (`endPort`), which
need Kubernetes 1.25 or later and a CNI that supports `endPort`; where it is ignored, only the
first port of each range stays open, which can cut off metrics and health probes. The chart refuses
to render it below Kubernetes 1.25 (pass `--kube-version` to `helm template`). It is only rendered
with `admissionWebhooks.enabled`.

```yaml
admissionWebhooks:
  networkPolicy:
    enabled: true
    from:
      - ipBlock:
          cidr: 172.16.0.0/28
```

**Control planes that reach nodes through konnectivity.** On clusters whose control plane talks to
the nodes through a konnectivity (apiserver-network-proxy) tunnel, which includes recent GKE and AKS
versions and many hosted control planes, the API server's webhook call arrives at vela-core from the
konnectivity agent running on a node, not from the control-plane range, so an `ipBlock` for the
control plane blocks every admission. Check with `kubectl get pods -A -o wide | grep konnectivity`:

- Agent pods on the pod network: allow them by namespace and labels (the label differs between
  providers; read it from `kubectl get pods -n kube-system --show-labels | grep konnectivity`):

  ```yaml
  admissionWebhooks:
    networkPolicy:
      enabled: true
      from:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: kube-system
          podSelector:
            matchLabels:
              k8s-app: konnectivity-agent
  ```

- Agent pods with `hostNetwork: true`: their source address is the node's, so allow the nodes'
  range as an `ipBlock` (which admits anything else running on the nodes' network too).

How the API server reaches the webhook depends on the provider and can change with an upgrade, so a
NetworkPolicy has to be checked again after control-plane upgrades. Mutual TLS (`clientAuth`) does
not depend on the network path at all: where the API server flags can be set, it is the robust
option, and the NetworkPolicy can be added beside it.

## Uninstallation

### Vela CLI 

To uninstall KubeVela, you can just run the following command by vela CLI:

```shell
vela uninstall --force
```

### Helm CLI

**Notice**: You must disable all the addons before uninstallation, this is a script for convenience. 

```shell
#! /bin/sh
addon=$(vela addon list|grep enabled|awk {'print $1'})

fluxcd=false
for var in ${addon[*]}
do
  if [ $var == "fluxcd" ]; then
      fluxcd=true
      continue
      else
        vela addon disable $var
  fi
done
if [ $fluxcd ]; then
    vela addon disable fluxcd
fi
```

Make sure all existing KubeVela resources deleted before uninstallation:
```shell
kubectl delete applicationrevisions.core.oam.dev --all
kubectl delete applications.core.oam.dev --all
kubectl delete componentdefinitions.core.oam.dev --all
kubectl delete definitionrevisions.core.oam.dev --all
kubectl delete policies.core.oam.dev --all
kubectl delete policydefinitions.core.oam.dev --all
kubectl delete resourcetrackers.core.oam.dev --all
kubectl delete traitdefinitions.core.oam.dev --all
kubectl delete workflows.core.oam.dev --all
kubectl delete workflowstepdefinitions.core.oam.dev --all
kubectl delete workloaddefinitions.core.oam.dev --all
```

To uninstall the KubeVela helm release:

```shell
$ helm uninstall -n vela-system kubevela
```

Finally, this command will remove all the Kubernetes resources associated with KubeVela and remove this chart release.

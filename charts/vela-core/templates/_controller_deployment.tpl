{{- /*
The controller's Deployment: the master's when .Shard is empty, otherwise the worker shard named .Shard's, which runs
the same controller under the vela-core-shard-manager addon's names, serving no webhook. Takes the root context with
Shard set.
*/}}
{{- define "kubevela.controllerDeployment" -}}
apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ include "kubevela.fullname" . }}{{ if .Shard }}-{{ .Shard }}{{ end }}
  namespace: {{ .Release.Namespace }}
  labels:
    controller.oam.dev/name: vela-core
  {{- include "kubevela.labels" . | nindent 4 }}
    {{- if .Shard }}
    controller.core.oam.dev/shard-id: {{ .Shard | quote }}
    {{- end }}
spec:
  {{- if .Shard }}
  replicas: {{ dig "sharding" "shardReplicas" 1 .Values.AsMap }}
  selector:
    matchLabels:
  {{- include "kubevela.shardSelectorLabels" . | nindent 6 }}
  {{- else }}
  replicas: {{ .Values.replicaCount }}
  selector:
    matchLabels:
  {{- include "kubevela.selectorLabels" . | nindent 6 }}
  {{- end }}
  template:
    metadata:
      labels:
    {{- if .Shard }}
    {{- include "kubevela.shardSelectorLabels" . | nindent 8 }}
    {{- else }}
    {{- include "kubevela.selectorLabels" . | nindent 8 }}
        {{ if .Values.sharding.enabled }}
        controller.core.oam.dev/shard-id: master
        {{ end }}
    {{- end }}
      annotations:
          prometheus.io/path: /metrics
          prometheus.io/port: "8080"
          prometheus.io/scrape: "true"
    spec:
      {{- with .Values.imagePullSecrets }}
      imagePullSecrets:
      {{- toYaml . | nindent 8 }}
      {{- end }}
      serviceAccountName: {{ include "kubevela.serviceAccountName" . }}
      securityContext:
      {{- toYaml .Values.podSecurityContext | nindent 8 }}
      containers:
        - name: {{ .Release.Name }}
          securityContext:
          {{- toYaml .Values.securityContext | nindent 12 }}
          args:
            - "--metrics-addr=:8080"
            - "--enable-leader-election"
            {{ if ne .Values.logFilePath "" }}
            - "--log-file-path={{ .Values.logFilePath }}"
            - "--log-file-max-size={{ .Values.logFileMaxSize }}"
            {{ end }}
            {{ if .Values.logDebug }}
            - "--log-debug=true"
            {{ end }}
            {{- /* Values from before evalIsolation existed (helm upgrade --reuse-values) lack it: use the values.yaml defaults. hasKey, not default, so that a set false or 0 is kept. Passed with the webhooks off too: the controller's Helm post-render follows the isolation setting. */}}
            {{- $ei := .Values.admissionWebhooks.evalIsolation | default dict }}
            {{- $evalEnabled := ternary $ei.enabled true (hasKey $ei "enabled") }}
            {{- if not (kindIs "bool" $evalEnabled) }}
            {{- fail (printf "admissionWebhooks.evalIsolation.enabled must be true or false, not a string or number; got %v" $evalEnabled) }}
            {{- end }}
            - "--admission-eval-isolation={{ $evalEnabled }}"
            {{- /* Each value is checked as its flag checks it, so a bad one fails the install or upgrade instead of the controller's start. */}}
            - "--admission-eval-memory={{ include "kubevela.byteQuantity" (dict "key" "admissionWebhooks.evalIsolation.memory" "value" (ternary $ei.memory "256Mi" (hasKey $ei "memory")) "allowZero" false "example" "256Mi") }}"
            - "--admission-eval-timeout={{ include "kubevela.goDuration" (dict "key" "admissionWebhooks.evalIsolation.timeout" "value" (ternary $ei.timeout "5s" (hasKey $ei "timeout")) "example" "5s or 1m30s") }}"
            - "--admission-eval-application-threshold={{ include "kubevela.byteQuantity" (dict "key" "admissionWebhooks.evalIsolation.applicationThreshold" "value" (ternary $ei.applicationThreshold "64Ki" (hasKey $ei "applicationThreshold")) "allowZero" true "example" "64Ki") }}"
            - "--admission-render-budget={{ include "kubevela.byteQuantity" (dict "key" "admissionWebhooks.evalIsolation.renderBudget" "value" (ternary $ei.renderBudget 0 (hasKey $ei "renderBudget")) "allowZero" true "example" "256Ki") }}"
            {{ if and .Values.admissionWebhooks.enabled (not .Shard) }}
            - "--use-webhook=true"
            - "--webhook-port={{ .Values.webhookService.port }}"
            - "--webhook-cert-dir={{ .Values.admissionWebhooks.certificate.mountPath }}"
            {{- if dig "admissionWebhooks" "clientAuth" "enabled" false .Values.AsMap }}
            {{- if not .Values.admissionWebhooks.clientAuth.caSecretName }}
            {{- fail "admissionWebhooks.clientAuth.caSecretName must name the Secret that holds the CA of the kube-apiserver's admission client cert" }}
            {{- end }}
            {{- if .Values.admissionWebhooks.appConversion.enabled }}
            {{- fail "admissionWebhooks.clientAuth cannot be used with admissionWebhooks.appConversion: the API server calls conversion webhooks without a client cert" }}
            {{- end }}
            - "--webhook-client-ca-file=/etc/k8s-webhook-client-ca/{{ .Values.admissionWebhooks.clientAuth.caSecretKey | default "ca.crt" }}"
            {{- end }}
            {{ if include "kubevela.webhookRuntimeCerts" . }}
            - "--webhook-tls-secret={{ .Release.Namespace }}/{{ template "kubevela.fullname" . }}-admission"
            - "--webhook-configuration={{ template "kubevela.fullname" . }}-admission"
            - "--webhook-failure-policy={{ .Values.admissionWebhooks.failurePolicy }}"
            {{ if .Values.admissionWebhooks.appConversion.enabled }}
            - "--webhook-conversion-crds=applications.core.oam.dev"
            {{ end }}
            {{ end }}
            {{ end }}
            {{ if ne .Values.optimize.cachedGvks "" }}
            - "--optimize-cached-gvks={{ .Values.optimize.cachedGvks }}"
            {{ end }}
            {{ if .Values.optimize.markWithProb }}
            - "--optimize-mark-with-prob={{ .Values.optimize.markWithProb }}"
            {{ end }}
            {{ if .Values.optimize.disableComponentRevision }}
            - "--optimize-disable-component-revision"
            {{ end }}
            {{ if .Values.optimize.disableApplicationRevision }}
            - "--optimize-disable-application-revision"
            {{ end }}
            {{ if .Values.optimize.enableInMemoryWorkflowContext }}
            - "--optimize-enable-in-memory-workflow-context"
            {{ end }}
            {{ if .Values.optimize.disableResourceApplyDoubleCheck }}
            - "--optimize-disable-resource-apply-double-check"
            {{ end }}
            {{ if not .Values.optimize.enableResourceTrackerDeleteOnlyTrigger }}
            - "--optimize-enable-resource-tracker-delete-only-trigger=false"
            {{ end }}
            - "--health-addr=:{{ .Values.healthCheck.port }}"
            - "--system-definition-namespace={{ include "systemDefinitionNamespace" . }}"
            - "--application-revision-limit={{ .Values.applicationRevisionLimit }}"
            - "--definition-revision-limit={{ .Values.definitionRevisionLimit }}"
            {{ if .Values.multicluster.enabled }}
            - "--enable-cluster-gateway"
            {{ if include "kubevela.clusterGatewayRuntimeCerts" . }}
            - "--cluster-gateway-tls-secret={{ .Release.Namespace }}/{{ template "kubevela.fullname" . }}-cluster-gateway-tls-v2"
            - "--cluster-gateway-service={{ .Release.Namespace }}/{{ .Release.Name }}-cluster-gateway-service"
            {{ end }}
            {{ if .Values.multicluster.clusterGateway.direct }}
            - "--cluster-gateway-url={{ .Release.Name }}-cluster-gateway-service:{{ .Values.multicluster.clusterGateway.port }}"
            {{ if .Values.multicluster.clusterGateway.secureTLS.enabled }}
            {{ if .Values.multicluster.clusterGateway.secureTLS.certManager.enabled }}
            - "--cluster-gateway-ca-file=/cluster-gateway-tls-cert/ca.crt"
            {{ else }}
            - "--cluster-gateway-ca-file=/cluster-gateway-tls-cert/ca"
            {{ end }}
            {{ end }}
            {{ end }}
            {{ end }}
            {{ if .Values.multicluster.metrics.enabled }}
            - "--enable-cluster-metrics"
            {{ end }}
            - "--application-re-sync-period={{ .Values.controllerArgs.reSyncPeriod }}"
            - "--application-default-auto-revision={{ .Values.controllerArgs.defaultAutoRevision }}"
            - "--application-default-apply-policy-updates={{ .Values.controllerArgs.defaultApplyPolicyUpdates }}"
            - "--application-default-apply-data-changes={{ .Values.controllerArgs.defaultApplyDataChanges }}"
            - "--legacy-definition-revision-pins={{ .Values.controllerArgs.legacyDefinitionRevisionPins }}"
            - "--allow-crate-revision-pins={{ .Values.controllerArgs.allowCrateRevisionPins }}"
            - "--application-default-auto-update={{ .Values.controllerArgs.defaultAutoUpdate }}"
            - "--allow-namespace-global-policies={{ .Values.controllerArgs.allowNamespaceGlobalPolicies }}"
            - "--allow-skip-global-policies={{ .Values.controllerArgs.allowSkipGlobalPolicies }}"
            - "--legacy-cross-namespace-reads={{ include "kubevela.legacyMode" .Values.legacy.crossNamespaceReads }}"
            - "--legacy-cross-namespace-writes={{ include "kubevela.legacyMode" .Values.legacy.crossNamespaceWrites }}"
            - "--legacy-cluster-scoped-reads={{ include "kubevela.legacyMode" .Values.legacy.clusterScopedReads }}"
            - "--legacy-cluster-scoped-writes={{ include "kubevela.legacyMode" .Values.legacy.clusterScopedWrites }}"
            - "--enable-definition-cluster-scoped-types={{ .Values.controllerArgs.enableDefinitionClusterScopedTypes }}"
            - "--legacy-workload-read-providers={{ include "kubevela.legacyMode" .Values.legacy.workloadReadProviders }}"
            - "--legacy-namespaced-packages={{ include "kubevela.legacyMode" .Values.legacy.namespacedPackages }}"
            - "--legacy-package-provider-insecure-tls={{ include "kubevela.legacyMode" .Values.legacy.packageProviderInsecureTLS }}"
            - "--legacy-ref-objects-cluster-scoped={{ include "kubevela.legacyMode" .Values.legacy.refObjectsClusterScoped }}"
            - "--legacy-revision-writes={{ include "kubevela.legacyMode" .Values.legacy.revisionWrites }}"
            - "--legacy-pinned-revision-owner={{ include "kubevela.legacyMode" .Values.legacy.pinnedRevisionOwner }}"
            - "--legacy-platform-policy-helm={{ include "kubevela.legacyMode" .Values.legacy.platformPolicyHelm }}"
            - "--legacy-flux-tree-labels={{ include "kubevela.legacyMode" .Values.legacy.fluxTreeLabels }}"
            - "--legacy-service-account-role-verbs={{ include "kubevela.legacyMode" .Values.legacy.serviceAccountRoleVerbs }}"
            - "--legacy-terraform-shared-cache={{ include "kubevela.legacyMode" .Values.legacy.terraformSharedCache }}"
            - "--legacy-workflow-context-reference={{ include "kubevela.legacyMode" .Values.legacy.workflowContextReference }}"
            {{- with .Values.revisionWriters }}
            - "--revision-writers={{ join "," . }}"
            {{- end }}
            - "--concurrent-reconciles={{ .Values.concurrentReconciles }}"
            - "--kube-api-qps={{ .Values.kubeClient.qps }}"
            - "--kube-api-burst={{ .Values.kubeClient.burst }}"
            - "--max-workflow-wait-backoff-time={{ .Values.workflow.backoff.maxTime.waitState }}"
            - "--max-workflow-failed-backoff-time={{ .Values.workflow.backoff.maxTime.failedState }}"
            - "--max-workflow-step-error-retry-times={{ .Values.workflow.step.errorRetryTimes }}"
            - "--max-for-each-items={{ .Values.workflow.step.forEachMaxItems }}"
            {{- $maxBytes := .Values.workflow.http.maxResponseBytes }}
            {{- $wholeBytes := false }}
            {{- if kindIs "float64" $maxBytes }}
            {{- $wholeBytes = eq $maxBytes (floor $maxBytes) }}
            {{- else }}
            {{- $wholeBytes = regexMatch "^[0-9]+$" (toString $maxBytes) }}
            {{- end }}
            {{- if or (not $wholeBytes) (le (int64 $maxBytes) 0) }}
            {{- fail (printf "workflow.http.maxResponseBytes must be a positive whole number of bytes, such as 1048576; got %v" $maxBytes) }}
            {{- end }}
            - "--max-workflow-http-timeout={{ include "kubevela.goDuration" (dict "key" "workflow.http.maxTimeout" "value" .Values.workflow.http.maxTimeout "example" "60s or 1m30s") }}"
            - "--max-workflow-http-response-bytes={{ .Values.workflow.http.maxResponseBytes | int64 }}"
            - "--workflow-http-deny-config-template-name={{ .Values.workflow.httpDeny.configTemplateName | default "" }}"
            - "--enable-external-package-for-default-compiler={{ .Values.workflow.enableExternalPackageForDefaultCompiler }}"
            - "--enable-external-package-watch-for-default-compiler={{ .Values.workflow.enableExternalPackageWatchForDefaultCompiler }}"
            - "--enable-cue-version-compatibility={{ .Values.workflow.enableCUEVersionCompatibility }}"
            - "--cue-compatibility-cache-size={{ .Values.workflow.cueCompatibilityCacheSize }}"
            - "--cue-upgrade-list-concat-enabled={{ .Values.workflow.cueUpgradeListConcatEnabled }}"
            - "--cue-upgrade-error-field-label-enabled={{ .Values.workflow.cueUpgradeErrorFieldLabelEnabled }}"
            - "--cue-upgrade-bool-default-guard-enabled={{ .Values.workflow.cueUpgradeBoolDefaultGuardEnabled }}"
            - "--cue-upgrade-generic-default-guard-enabled={{ .Values.workflow.cueUpgradeGenericDefaultGuardEnabled }}"
            - "--cue-upgrade-keepvalidators-singleton-enabled={{ .Values.workflow.cueUpgradeKeepValidatorsSingletonEnabled }}"
            - "--cue-upgrade-evalv3-selfref-guard-enabled={{ .Values.workflow.cueUpgradeEvalv3SelfRefGuardEnabled }}"
            - "--helm-chart-max-bytes={{ dig "helmChart" "maxBytes" 0 .Values.AsMap | int64 }}"
            - "--helm-cache-max-bytes={{ .Values.helmCache.maxBytes | int64 }}"
            - "--helm-cache-sweep-interval={{ .Values.helmCache.sweepInterval }}"
            - "--helm-cache-immutable-ttl={{ .Values.helmCache.immutableTTL }}"
            - "--helm-cache-mutable-ttl={{ .Values.helmCache.mutableTTL }}"
            - "--source-cache-max-bytes={{ dig "sourceCache" "maxBytes" 0 .Values.AsMap | int64 }}"
            {{- /* Values from before compressedSpec existed (helm upgrade --reuse-values) lack it: use the values.yaml default. */}}
            {{- $cs := .Values.compressedSpec | default dict }}
            {{- /* At least 8Mi, as the flag requires: the zstd decoder works in an 8 MiB window whatever the ceiling, so a lower one would not bound the decode's memory. */}}
            - "--max-decompressed-spec-bytes={{ include "kubevela.byteQuantity" (dict "key" "compressedSpec.maxDecompressedBytes" "value" (ternary $cs.maxDecompressedBytes "64Mi" (hasKey $cs "maxDecompressedBytes")) "allowZero" false "example" "128Mi" "min" 8388608 "minText" "8Mi (8388608 bytes), the zstd decoder's window") }}"
            - "--feature-gates=EnableSuspendOnFailure={{- .Values.workflow.enableSuspendOnFailure | toString -}}"
            - "--feature-gates=GzipResourceTracker={{- .Values.featureGates.gzipResourceTracker | toString -}}"
            - "--feature-gates=AuthenticateApplication={{- .Values.authentication.enabled | toString -}}"
            - "--feature-gates=ZstdResourceTracker={{- .Values.featureGates.zstdResourceTracker | toString -}}"
            - "--feature-gates=ApplyOnce={{- .Values.featureGates.applyOnce | toString -}}"
            - "--feature-gates=MultiStageComponentApply= {{- .Values.featureGates.multiStageComponentApply | toString -}}"
            - "--feature-gates=GzipApplicationRevision={{- .Values.featureGates.gzipApplicationRevision | toString -}}"
            - "--feature-gates=ZstdApplicationRevision={{- .Values.featureGates.zstdApplicationRevision | toString -}}"
            - "--feature-gates=PreDispatchDryRun={{- .Values.featureGates.preDispatchDryRun | toString -}}"
            - "--feature-gates=DisableBootstrapClusterInfo={{- .Values.featureGates.disableBootstrapClusterInfo | toString -}}"
            - "--feature-gates=InformerCacheFilterUnnecessaryFields={{- .Values.featureGates.informerCacheFilterUnnecessaryFields | toString -}}"
            - "--feature-gates=SharedDefinitionStorageForApplicationRevision={{- .Values.featureGates.sharedDefinitionStorageForApplicationRevision | toString -}}"
            - "--feature-gates=DisableWorkflowContextConfigMapCache={{- .Values.featureGates.disableWorkflowContextConfigMapCache | toString -}}"
            - "--feature-gates=EnableCueValidation={{- .Values.featureGates.enableCueValidation | toString -}}"
            - "--feature-gates=EnableApplicationStatusMetrics={{- .Values.featureGates.enableApplicationStatusMetrics | toString -}}"
            - "--feature-gates=ValidateResourcesExist={{- .Values.featureGates.validateResourcesExist | toString -}}"
            - "--feature-gates=EnableApplicationScopedPolicies={{- .Values.featureGates.enableApplicationScopedPolicies | toString -}}"
            - "--feature-gates=EnableGlobalPolicies={{- .Values.featureGates.enableGlobalPolicies | toString -}}"
            - "--feature-gates=EnableAddonComponent={{- .Values.featureGates.enableAddonComponent | toString -}}"
            - "--feature-gates=EnableCrateComponent={{- .Values.featureGates.enableCrateComponent | toString -}}"
            - "--feature-gates=RestrictDefinitionNamespaces={{- .Values.featureGates.restrictDefinitionNamespaces | toString -}}"
            - "--feature-gates=EnableSourceAutoUpdate={{- .Values.featureGates.enableSourceAutoUpdate | toString -}}"
            - "--feature-gates=EnableCelExpressions={{- .Values.featureGates.enableCelExpressions | toString -}}"
            - "--feature-gates=RequireCelExpressionOptIn={{- .Values.featureGates.requireCelExpressionOptIn | toString -}}"
            - "--feature-gates=ValidateUndeclaredParameters={{- .Values.featureGates.validateUndeclaredParameters | toString -}}"
            - "--feature-gates=EnableDefinitionInheritance={{- .Values.featureGates.enableDefinitionInheritance | toString -}}"
            - "--feature-gates=AutoMigrateLegacyConfigs={{- .Values.featureGates.autoMigrateLegacyConfigs | toString -}}"
            {{- if .Values.configMigration.grandfatherUnverified }}
            - "--config-migration-grandfather-unverified=true"
            {{- end }}
            - "--feature-gates=DisableWorkflowHTTP={{- .Values.featureGates.disableWorkflowHTTP | toString -}}"
            - "--feature-gates=BlockPrivateHTTPAddresses={{- .Values.featureGates.blockPrivateHTTPAddresses | toString -}}"
            - "--feature-gates=ValidateDefinitionPermissions={{ .Values.authorization.definitionValidationEnabled | toString -}}"
            {{ if .Values.authentication.enabled }}
            {{- if not .Values.admissionWebhooks.enabled }}
            {{- fail "authentication.enabled needs admissionWebhooks.enabled: the mutating webhook records who wrote an Application, and without it anyone who can write an Application chooses the identity it runs as" }}
            {{- end }}
            {{- if and (include "kubevela.webhookRuntimeCerts" .) (eq (toString .Values.admissionWebhooks.failurePolicy) "Ignore") }}
            {{- fail "authentication.enabled does not go with admissionWebhooks.failurePolicy=Ignore: an Application is then admitted whenever the webhook cannot be reached, with whatever identity its author wrote. Set admissionWebhooks.failurePolicy to Fail" }}
            {{- end }}
            - "--feature-gates=VerifyApplicationIdentity={{ .Values.authentication.verifyIdentity | default false | toString }}"
            {{ if .Values.authentication.withUser }}
            - "--authentication-with-user"
            {{ end }}
            - "--authentication-default-user={{ .Values.authentication.defaultUser }}"
            - "--authentication-group-pattern={{ .Values.authentication.groupPattern }}"
            {{ end }}
            {{ if .Values.sharding.enabled }}
            - "--enable-sharding"
            {{- if .Shard }}
            - "--shard-id={{ .Shard }}"
            {{- else }}
            - "--schedulable-shards={{ .Values.sharding.schedulableShards | default (join "," (dig "sharding" "shards" (list) .Values.AsMap)) }}"
            {{- end }}
            - "--feature-gates=ValidateComponentWhenSharding={{- .Values.featureGates.validateComponentWhenSharding | toString -}}"
            - "--feature-gates=DisableWebhookAutoSchedule={{- .Values.featureGates.disableWebhookAutoSchedule | toString -}}"
            {{ end }}
            - "--dev-logs={{ .Values.devLogs }}"
          image: {{ .Values.imageRegistry }}{{ .Values.image.repository }}:{{ .Values.image.tag }}
          imagePullPolicy: {{ quote .Values.image.pullPolicy }}
          env:
            - name: POD_NAMESPACE
              valueFrom:
                fieldRef:
                  apiVersion: v1
                  fieldPath: metadata.namespace
          {{- with .Values.extraEnvs }}
          {{- toYaml . | nindent 12 }}
          {{- end }}
          {{- if .Values.featureGates.enableCueExpVariable }}
            - name: CUE_EXPERIMENT
              value: "evalv3=0,keepvalidators=0"
          {{- end }}
          resources:
          {{- toYaml (ternary (dig "sharding" "shardResources" dict .Values.AsMap) .Values.resources (and (not (empty .Shard)) (not (empty (dig "sharding" "shardResources" dict .Values.AsMap))))) | nindent 12 }}
          {{- /* A worker shard serves no webhook, so it has no certificate to mount. */}}
          {{- $needAdmissionTLS := and .Values.admissionWebhooks.enabled (not .Shard) }}
          {{- $needClusterGatewayTLS := and .Values.multicluster.enabled .Values.multicluster.clusterGateway.secureTLS.enabled .Values.multicluster.clusterGateway.direct }}
          {{- /* With runtime certs, vela-core creates the Secret itself and cannot
                 mount it. It writes the files into an emptyDir at startup. */}}
          {{- $webhookRuntime := include "kubevela.webhookRuntimeCerts" . }}
          {{- $gatewayRuntime := include "kubevela.clusterGatewayRuntimeCerts" . }}
          {{- $webhookClientCA := and $needAdmissionTLS (dig "admissionWebhooks" "clientAuth" "enabled" false .Values.AsMap) }}
          {{ if .Values.admissionWebhooks.enabled }}
          ports:
            {{- if not .Shard }}
            - containerPort: {{ .Values.webhookService.port }}
              name: webhook-server
              protocol: TCP
            {{- end }}
            - containerPort: {{ .Values.healthCheck.port }}
              name: healthz
              protocol: TCP
          readinessProbe:
            httpGet:
              path: /readyz
              port: healthz
            initialDelaySeconds: {{ .Values.readinessProbe.initialDelaySeconds }}
            periodSeconds: {{ .Values.readinessProbe.periodSeconds }}
            timeoutSeconds: {{ .Values.readinessProbe.timeoutSeconds }}
            failureThreshold: {{ .Values.readinessProbe.failureThreshold }}
            successThreshold: {{ .Values.readinessProbe.successThreshold }}
          livenessProbe:
            httpGet:
              path: /healthz
              port: healthz
            initialDelaySeconds: {{ .Values.livenessProbe.initialDelaySeconds }}
            periodSeconds: {{ .Values.livenessProbe.periodSeconds }}
            timeoutSeconds: {{ .Values.livenessProbe.timeoutSeconds }}
            failureThreshold: {{ .Values.livenessProbe.failureThreshold }}
            successThreshold: {{ .Values.livenessProbe.successThreshold }}
          {{ end }}
          {{ if or $needAdmissionTLS $needClusterGatewayTLS $webhookClientCA }}
          volumeMounts:
            {{ if $needAdmissionTLS }}
            - mountPath: {{ .Values.admissionWebhooks.certificate.mountPath }}
              name: tls-cert-vol
              {{- if not $webhookRuntime }}
              readOnly: true
              {{- end }}
            {{ end }}
            {{ if $needClusterGatewayTLS }}
            - mountPath: /cluster-gateway-tls-cert
              name: tls-cert-vol-cg
              {{- if not $gatewayRuntime }}
              readOnly: true
              {{- end }}
            {{ end }}
            {{- if $webhookClientCA }}
            - mountPath: /etc/k8s-webhook-client-ca
              name: webhook-client-ca
              readOnly: true
            {{- end }}
          {{ end }}
      {{ if or $needAdmissionTLS $needClusterGatewayTLS $webhookClientCA }}
      volumes:
        {{ if $needAdmissionTLS }}
        - name: tls-cert-vol
          {{- if $webhookRuntime }}
          emptyDir: {}
          {{- else }}
          secret:
            defaultMode: 420
            secretName: {{ template "kubevela.fullname" . }}-admission
          {{- end }}
        {{ end }}
        {{ if $needClusterGatewayTLS }}
        - name: tls-cert-vol-cg
          {{- if $gatewayRuntime }}
          emptyDir: {}
          {{- else }}
          secret:
            defaultMode: 420
            secretName: {{ template "kubevela.fullname" . }}-cluster-gateway-tls-v2
          {{- end }}
      {{ end }}
        {{- if $webhookClientCA }}
        - name: webhook-client-ca
          secret:
            defaultMode: 420
            secretName: {{ .Values.admissionWebhooks.clientAuth.caSecretName }}
        {{- end }}
      {{ end }}
      {{- with .Values.nodeSelector }}
      nodeSelector:
      {{- toYaml . | nindent 8 }}
      {{- end }}
      affinity:
      {{ if .Values.affinity }}
        {{- toYaml .Values.affinity | nindent 8 }}
      {{ else }}
        podAntiAffinity:
          preferredDuringSchedulingIgnoredDuringExecution:
            - podAffinityTerm:
                labelSelector:
                  matchLabels:
                    {{- if .Shard }}
                    {{- include "kubevela.shardSelectorLabels" . | nindent 20 }}
                    {{- else }}
                    {{- include "kubevela.selectorLabels" . | nindent 20 }}
                    {{- end }}
                topologyKey: kubernetes.io/hostname
              weight: 100
      {{ end }}
      {{- with .Values.tolerations }}
      tolerations:
    {{- toYaml . | nindent 8 }}
  {{- end }}
{{- end -}}

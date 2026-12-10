{{/* vim: set filetype=mustache: */}}
{{/*
Expand the name of the chart.
*/}}
{{- define "kubevela.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "kubevela.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- $name := default .Chart.Name .Values.nameOverride -}}
{{- if contains $name .Release.Name -}}
{{- .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}
{{- end -}}

{{/*
Create chart name and version as used by the chart label.
*/}}
{{- define "kubevela.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{/*
Common labels
*/}}
{{- define "kubevela.labels" -}}
helm.sh/chart: {{ include "kubevela.chart" . }}
{{ include "kubevela.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end -}}

{{/*
Selector labels
*/}}
{{- define "kubevela.selectorLabels" -}}
app.kubernetes.io/name: {{ include "kubevela.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{/*
Selector labels of the vela-cluster-core pods. They differ from kubevela.selectorLabels
on purpose: the vela-core Deployment, its webhook Service and anything else that selects
vela-core pods must not match vela-cluster-core, which runs from the same image.
*/}}
{{- define "kubevela-cluster-core.selectorLabels" -}}
app.kubernetes.io/name: {{ include "kubevela-cluster-core.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{/*
The app.kubernetes.io/name label of the vela-cluster-core pods: kubevela.name, cut so the label fits 63
characters, plus -cluster-core. It never equals kubevela.name, which the vela-core selectors match (they
stay as on master, so upgrades keep working), so those selectors never match a vela-cluster-core pod.
The first form can equal kubevela.name only when that name is 62 or 63 characters long and ends in
-cluster-core; the second form is shorter than such a name, so it cannot equal it.
*/}}
{{- define "kubevela-cluster-core.name" -}}
{{- $name := include "kubevela.name" . -}}
{{- $label := printf "%s-cluster-core" ($name | trunc 50 | trimSuffix "-") -}}
{{- if eq $label $name -}}
{{- $label = printf "%s-cluster-core" ($name | trunc 48 | trimSuffix "-") -}}
{{- end -}}
{{- $label -}}
{{- end -}}

{{- define "kubevela-cluster-gateway.selectorLabels" -}}
app.kubernetes.io/name: {{ include "kubevela.name" . }}-cluster-gateway
app.kubernetes.io/instance: {{ .Release.Name }}-cluster-gateway
{{- end -}}

{{/*
Create the name of the service account to use
*/}}
{{- define "kubevela.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
    {{ default (include "kubevela.fullname" .) .Values.serviceAccount.name }}
{{- else -}}
    {{ default "default" .Values.serviceAccount.name }}
{{- end -}}
{{- end -}}

{{/*
systemDefinitionNamespace value defaulter
*/}}
{{- define "systemDefinitionNamespace" -}}
{{- if .Values.systemDefinitionNamespace -}}
    {{ .Values.systemDefinitionNamespace }}
{{- else -}}
    {{ .Release.Namespace }}
{{- end -}}
{{- end -}}

{{/*
Credential cache TTL for vela-cluster-core, in seconds, as an integer.

There is no upper limit. The cache only holds kubeconfig credentials, and one is reused
until the earlier of this value and its own expiry, so a larger value takes effect for a
credential with a distant expiry, such as a long-lived client certificate. The earlier
limit of 900 came from the EKS token lifetime, which no longer passes through
vela-cluster-core.

Zero and below disable caching, which restores per-reconcile materialization.
*/}}
{{- define "kubevela.clusterCore.credentialCacheTTLSeconds" -}}
{{- int .Values.clusterCore.credentialCacheTTLSeconds -}}
{{- end -}}

{{/*
definitionRestrictions renders spec.restrictions for one builtin definition.

The chart regenerates these definitions on every upgrade, so a restriction on one
is declared in values and stamped on at render time rather than edited in the
cluster.

Takes a dict of "name" (the definition) and "root" (the chart context), and emits
nothing when no restriction applies.
*/}}
{{- define "definitionRestrictions" -}}
{{- $restrictions := dict -}}
{{- with .root.Values.definitionRestrictions -}}
{{-   with .default -}}
{{-     $restrictions = . -}}
{{-   end -}}
{{-   with .overrides -}}
{{-     if hasKey . $.name -}}
{{-       $restrictions = index . $.name -}}
{{-     end -}}
{{-   end -}}
{{- end -}}
{{- if and (hasKey $restrictions "quota") (not (has .kind (list "ComponentDefinition" "TraitDefinition"))) -}}
{{-   fail (printf "definitionRestrictions would put a quota on %s %q, and only components and traits are counted. A quota under `default` reaches every builtin; under `overrides` it has to name a ComponentDefinition or TraitDefinition." .kind .name) -}}
{{- end -}}
{{- if $restrictions }}
{{ printf "restrictions:\n%s" (toYaml $restrictions | indent 2) | indent 2 }}
{{- end -}}
{{- end -}}

{{/*
builtinDefinitions indexes the files under definitions/ by kind, as YAML mapping
each kind to its "resource" (plural, for kubectl) and the "names" of its
definitions.

The definitions are applied by a post-install/post-upgrade Job rather than as
part of the release, so the webhook that validates them is the one shipped in
this release, not the pod being replaced.
*/}}
{{- define "kubevela.builtinDefinitions" -}}
{{- $index := dict -}}
{{- range $path, $_ := .Files.Glob "definitions/*.yaml" -}}
{{-   $def := tpl ($.Files.Get $path) $ | fromYaml -}}
{{-   $kind := $def.kind -}}
{{-   $entry := get $index $kind | default (dict "resource" (printf "%ss.core.oam.dev" (lower $kind)) "names" list) -}}
{{-   $_ := set $entry "names" (append $entry.names $def.metadata.name) -}}
{{-   $_ := set $index $kind $entry -}}
{{- end -}}
{{- toYaml $index -}}
{{- end -}}

{{/*
builtinDefinitionsConfigMap names the ConfigMap holding the builtin definitions
of one kind. Takes a dict of "kind" and "root" (the chart context).
*/}}
{{- define "kubevela.builtinDefinitionsConfigMap" -}}
{{- printf "%s-builtin-%ss" (include "kubevela.fullname" .root) (lower .kind) -}}
{{- end -}}

{{/*
Returns "true" when vela-core manages the admission webhook serving cert
itself (--webhook-tls-secret). The alternatives are cert-manager and a Secret
that the user supplies.
*/}}
{{- define "kubevela.webhookRuntimeCerts" -}}
{{- if and .Values.admissionWebhooks.enabled .Values.admissionWebhooks.patch.enabled (not .Values.admissionWebhooks.certManager.enabled) -}}true{{- end -}}
{{- end -}}

{{/*
Returns "true" when the chart manages the cluster-gateway APIService: the
APIService does not exist yet, or a Helm release created it. An APIService
without Helm annotations belongs to an external controller, and the chart does
not touch it.
*/}}
{{- define "kubevela.clusterGatewayAPIServiceManaged" -}}
{{- $apiSvc := lookup "apiregistration.k8s.io/v1" "APIService" "" "v1alpha1.cluster.core.oam.dev" -}}
{{- if or (not $apiSvc) (dig "metadata" "annotations" "meta.helm.sh/release-name" "" $apiSvc) -}}true{{- end -}}
{{- end -}}

{{/*
Returns "true" when vela-core manages the cluster-gateway serving cert itself
(--cluster-gateway-tls-secret on vela-core). This is the default. The
alternatives are cert-manager and, with
multicluster.clusterGateway.manageServingCert, cluster-gateway itself.
*/}}
{{- define "kubevela.clusterGatewayRuntimeCerts" -}}
{{- if and .Values.multicluster.enabled .Values.multicluster.clusterGateway.secureTLS.enabled (not .Values.multicluster.clusterGateway.secureTLS.certManager.enabled) (not .Values.multicluster.clusterGateway.manageServingCert) -}}true{{- end -}}
{{- end -}}

{{/*
The --spoke-dial-policy value for cluster-gateway, or empty to render no flag. An explicit value wins.
Without one, denyPrivate passes private only when an opt-in feature that already needs a newer gateway
image is on, so the released image, which lacks the flag, is never started with it.
*/}}
{{- define "kubevela.clusterGatewayDialPolicy" -}}
{{- $gw := .Values.multicluster.clusterGateway -}}
{{- $raw := $gw.spokeDialPolicy -}}
{{- if not (or (kindIs "invalid" $raw) (kindIs "string" $raw)) -}}
{{- fail (printf "multicluster.clusterGateway.spokeDialPolicy must be none, metadata or private, got %v" $raw) -}}
{{- end -}}
{{- $policy := toString ($raw | default "") -}}
{{- if and $policy (not (has $policy (list "none" "metadata" "private"))) -}}
{{- fail (printf "multicluster.clusterGateway.spokeDialPolicy must be none, metadata or private, got %q" $policy) -}}
{{- end -}}
{{- if $policy -}}
{{- $policy -}}
{{- else if and .Values.clusterCore.spokeEndpoint.denyPrivate (or (and $gw.credentialProviders $gw.credentialProviders.enabled) (include "kubevela.clusterGatewaySelfManagedCerts" .)) -}}
private
{{- end -}}
{{- end -}}

{{/*
Returns "true" when cluster-gateway manages its serving cert itself
(--cluster-gateway-tls-secret on cluster-gateway), which
multicluster.clusterGateway.manageServingCert turns on. It needs a
cluster-gateway build that has that flag.
*/}}
{{- define "kubevela.clusterGatewaySelfManagedCerts" -}}
{{- if and .Values.multicluster.enabled .Values.multicluster.clusterGateway.secureTLS.enabled (not .Values.multicluster.clusterGateway.secureTLS.certManager.enabled) .Values.multicluster.clusterGateway.manageServingCert -}}true{{- end -}}
{{- end -}}

{{/*
Returns the webhooks of an existing webhook configuration as JSON, keyed by
webhook name. Takes a dict of "kind" and "name" (the configuration).
*/}}
{{- define "kubevela.existingWebhooks" -}}
{{- $hooks := dict -}}
{{- $existing := lookup "admissionregistration.k8s.io/v1" .kind "" .name -}}
{{- if $existing -}}
{{- range $existing.webhooks -}}{{- $_ := set $hooks .name . -}}{{- end -}}
{{- end -}}
{{- toJson $hooks -}}
{{- end -}}

{{/*
Returns "true" when vela-cluster-core manages the SpokeCluster webhook serving
cert itself (--webhook-tls-secret), the same way vela-core does for its own
webhooks. The alternatives are cert-manager and a Secret that the user supplies.
*/}}
{{- define "kubevela.clusterCoreWebhookRuntimeCerts" -}}
{{- if and .Values.featureGates.enableClusterInfrastructure .Values.clusterCore.webhook.enabled .Values.admissionWebhooks.patch.enabled (not .Values.admissionWebhooks.certManager.enabled) -}}true{{- end -}}
{{- end -}}

{{/*
Renders the caBundle line of one webhook. Takes a dict of "root", "hooks"
(from kubevela.existingWebhooks) and "name" (the webhook), and optionally
"runtime", which says whether the serving process manages the cert; it
defaults to kubevela.webhookRuntimeCerts. It keeps a valid
caBundle that is already in the cluster, so that an upgrade does not break
admission. When the serving process manages the cert, it renders no
placeholder, because that process sets the caBundle at startup.
*/}}
{{- define "kubevela.webhookCABundle" -}}
{{- $ca := dig .name "clientConfig" "caBundle" "" .hooks -}}
{{- $runtime := ternary .runtime (include "kubevela.webhookRuntimeCerts" .root) (hasKey . "runtime") -}}
{{- if $runtime -}}
{{- if and $ca (ne $ca "Cg==") }}caBundle: {{ $ca }}{{ end -}}
{{- else -}}
caBundle: {{ default "Cg==" $ca }}
{{- end -}}
{{- end -}}

{{/*
Renders the failurePolicy line of one webhook. Takes a dict of "root", "hooks",
"name" and "policy", and optionally "runtime" as for kubevela.webhookCABundle.
When the serving process manages the cert, webhooks start as Ignore until it
serves and sets admissionWebhooks.failurePolicy itself, and the chart keeps the
live policy on upgrade. With cert-manager or a supplied cert nothing
else sets it, so "policy" applies from the start.
*/}}
{{- define "kubevela.webhookFailurePolicy" -}}
{{- $live := dig .name "failurePolicy" "" .hooks -}}
{{- $runtime := ternary .runtime (include "kubevela.webhookRuntimeCerts" .root) (hasKey . "runtime") -}}
{{- if and $runtime $live -}}
failurePolicy: {{ $live }}
{{- else if $runtime -}}
failurePolicy: Ignore
{{- else -}}
failurePolicy: {{ .policy }}
{{- end -}}
{{- end -}}

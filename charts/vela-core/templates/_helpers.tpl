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
A worker shard's selector labels: an instance of its own, so the webhook Service and the master's selector never match
its pods, as the vela-core-shard-manager addon labelled them. Takes the root context with Shard set.
*/}}
{{- define "kubevela.shardSelectorLabels" -}}
app.kubernetes.io/name: {{ include "kubevela.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}-slave
controller.core.oam.dev/shard-id: {{ .Shard | quote }}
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
kubevela.byteQuantity renders the byte count .value (at values key .key) as its flag takes it, or
fails with the reason. It takes a whole number of bytes, or a string in the Kubernetes quantity
grammar the controller parses with resource.ParseQuantity (1.5Gi, 512Mi, 1e9, 1e+9, 2k, .5Ki). It
must be positive, or with .allowZero non-negative, a whole number of bytes (stricter than the
controller, which rounds 256m, a quarter of a byte, up to 1: that is a typo for 256M or 256Mi), at
most 9223372036854775807 (the controller's int64), and at least .min when given. A number renders as
a whole number; a string renders as given.
*/}}
{{- define "kubevela.byteQuantity" -}}
{{- $v := .value -}}
{{- $msg := printf "%s must be a %s whole number of bytes or a quantity such as %s" .key (ternary "non-negative" "positive" .allowZero) .example -}}
{{- $maxMsg := printf "%s must be at most 9223372036854775807 bytes, the most the controller can hold" .key -}}
{{- $bytes := 0.0 -}}
{{- $out := "" -}}
{{- if or (kindIs "float64" $v) (kindIs "int" $v) (kindIs "int64" $v) -}}
{{- if or (lt (float64 $v) 0.0) (and (not .allowZero) (eq (float64 $v) 0.0)) (ne (float64 $v) (floor $v)) -}}
{{- fail (printf "%s; got %v" $msg $v) -}}
{{- end -}}
{{- /* A float64 of 2^63 or more does not fit an int64; an int or int64 always does. */ -}}
{{- if and (kindIs "float64" $v) (ge $v 9223372036854775807.0) -}}
{{- fail (printf "%s; got %v" $maxMsg $v) -}}
{{- end -}}
{{- $bytes = float64 $v -}}
{{- $out = toString (int64 $v) -}}
{{- else -}}
{{- $s := toString $v -}}
{{- $re := "^[+]?([0-9]+(\\.[0-9]*)?|\\.[0-9]+)(Ki|Mi|Gi|Ti|Pi|Ei|n|u|m|k|M|G|T|P|E|[eE][+-]?[0-9]+)?$" -}}
{{- if not (regexMatch $re $s) -}}
{{- fail (printf "%s; got %q" $msg $s) -}}
{{- end -}}
{{- $num := regexReplaceAll $re $s "${1}" -}}
{{- $suffix := regexReplaceAll $re $s "${3}" -}}
{{- $nonZero := regexMatch "[1-9]" $num -}}
{{- if and (not .allowZero) (not $nonZero) -}}
{{- fail (printf "%s; got %q" $msg $s) -}}
{{- end -}}
{{- if $nonZero -}}
{{- $binary := dict "Ki" 1024.0 "Mi" 1048576.0 "Gi" 1073741824.0 "Ti" 1099511627776.0 "Pi" 1125899906842624.0 "Ei" 1152921504606846976.0 -}}
{{- $decimal := dict "" "0" "n" "-9" "u" "-6" "m" "-3" "k" "3" "M" "6" "G" "9" "T" "12" "P" "15" "E" "18" -}}
{{- $exp := "" -}}
{{- if hasKey $binary $suffix -}}
{{- /* A power of two scales a float exactly. */ -}}
{{- $bytes = mulf (float64 $num) (index $binary $suffix) -}}
{{- else -}}
{{- /* Parsed as one decimal float, so 1.1k is exactly 1100. */ -}}
{{- $exp = ternary (index $decimal $suffix) (regexReplaceAll "^[eE]" $suffix "") (hasKey $decimal $suffix) -}}
{{- $bytes = float64 (printf "%se%s" $num $exp) -}}
{{- end -}}
{{- if eq $bytes 0.0 -}}
{{- /* Past the float range: a huge exponent overflows, a tiny one is a fraction of a byte. */ -}}
{{- if hasPrefix "-" $exp -}}
{{- fail (printf "%s; got %q" $msg $s) -}}
{{- end -}}
{{- fail (printf "%s; got %q" $maxMsg $s) -}}
{{- end -}}
{{- if ne $bytes (floor $bytes) -}}
{{- fail (printf "%s; got %q" $msg $s) -}}
{{- end -}}
{{- $digits := regexReplaceAll "^0+" $num "" -}}
{{- if and (eq $suffix "") (regexMatch "^[0-9]+$" $num) -}}
{{- /* A plain whole number is compared exactly, digit by digit, not as a float. */ -}}
{{- if or (gt (len $digits) 19) (and (eq (len $digits) 19) (gt $digits "9223372036854775807")) -}}
{{- fail (printf "%s; got %q" $maxMsg $s) -}}
{{- end -}}
{{- else if ge $bytes 9223372036854775807.0 -}}
{{- fail (printf "%s; got %q" $maxMsg $s) -}}
{{- end -}}
{{- end -}}
{{- $out = $s -}}
{{- end -}}
{{- if and .min (lt $bytes (float64 .min)) -}}
{{- fail (printf "%s must be at least %s; got %v" .key .minText $v) -}}
{{- end -}}
{{- $out -}}
{{- end -}}

{{/*
kubevela.goDuration renders the duration .value (at values key .key) as its flag takes it, or fails
with the reason. It takes the grammar the controller parses with time.ParseDuration (5s, 1m30s,
1.5s, .5s, 500ms, 10us), must be positive, and at most 2562047h47m16.854775807s, the largest
time.Duration (a value within a microsecond of it may be refused, as it is summed as a float).
*/}}
{{- define "kubevela.goDuration" -}}
{{- $s := toString .value -}}
{{- $msg := printf "%s must be a positive Go duration with a unit, such as %s; got %q" .key .example $s -}}
{{- $part := "([0-9]+\\.?[0-9]*|\\.[0-9]+)(ns|us|µs|μs|ms|s|m|h)" -}}
{{- if not (regexMatch (printf "^[+]?(%s)+$" $part) $s) -}}
{{- fail $msg -}}
{{- end -}}
{{- $units := dict "ns" 1.0 "us" 1000.0 "µs" 1000.0 "μs" 1000.0 "ms" 1000000.0 "s" 1000000000.0 "m" 60000000000.0 "h" 3600000000000.0 -}}
{{- $ns := 0.0 -}}
{{- range regexFindAll $part $s -1 -}}
{{- $n := regexReplaceAll "^([0-9.]+).*$" . "${1}" -}}
{{- $u := regexReplaceAll "^[0-9.]+" . "" -}}
{{- /* time.ParseDuration drops each part's fraction of a nanosecond. */ -}}
{{- $ns = addf $ns (floor (mulf (float64 $n) (index $units $u))) -}}
{{- end -}}
{{- if lt $ns 1.0 -}}
{{- fail $msg -}}
{{- end -}}
{{- if ge $ns 9223372036854775807.0 -}}
{{- fail (printf "%s must be at most 2562047h47m16.854775807s, the largest Go duration; got %q" .key $s) -}}
{{- end -}}
{{- $s -}}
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
(--cluster-gateway-tls-secret). The alternative is cert-manager.
*/}}
{{- define "kubevela.clusterGatewayRuntimeCerts" -}}
{{- if and .Values.multicluster.enabled .Values.multicluster.clusterGateway.secureTLS.enabled (not .Values.multicluster.clusterGateway.secureTLS.certManager.enabled) -}}true{{- end -}}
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
Renders the caBundle line of one webhook. Takes a dict of "root", "hooks"
(from kubevela.existingWebhooks) and "name" (the webhook). It keeps a valid
caBundle that is already in the cluster, so that an upgrade does not break
admission. When vela-core manages the cert, it renders no placeholder, because
vela-core sets the caBundle at startup.
*/}}
{{- define "kubevela.webhookCABundle" -}}
{{- $ca := dig .name "clientConfig" "caBundle" "" .hooks -}}
{{- if include "kubevela.webhookRuntimeCerts" .root -}}
{{- if and $ca (ne $ca "Cg==") }}caBundle: {{ $ca }}{{ end -}}
{{- else -}}
caBundle: {{ default "Cg==" $ca }}
{{- end -}}
{{- end -}}

{{/*
Renders the failurePolicy line of one webhook. Takes a dict of "root", "hooks",
"name" and "policy". When vela-core manages the cert, webhooks start as Ignore
until it serves and sets admissionWebhooks.failurePolicy itself, and the chart
keeps the live policy on upgrade. With cert-manager or a supplied cert nothing
else sets it, so "policy" applies from the start.
*/}}
{{- define "kubevela.webhookFailurePolicy" -}}
{{- $live := dig .name "failurePolicy" "" .hooks -}}
{{- if and (include "kubevela.webhookRuntimeCerts" .root) $live -}}
failurePolicy: {{ $live }}
{{- else if include "kubevela.webhookRuntimeCerts" .root -}}
failurePolicy: Ignore
{{- else -}}
failurePolicy: {{ .policy }}
{{- end -}}
{{- end -}}

{{/*
A --legacy-* flag's value: off, audit or on. YAML reads a bare off as false
and on as true, so those map back.
*/}}
{{- define "kubevela.legacyMode" -}}
{{- $v := lower (toString .) -}}
{{- if eq $v "false" -}}off
{{- else if eq $v "true" -}}on
{{- else if has $v (list "off" "audit" "on") -}}{{ $v }}
{{- else -}}{{ fail (printf "legacy settings must be off, audit or on; got %q" (toString .)) }}
{{- end -}}
{{- end -}}

#!/usr/bin/env bash
# Checks a running KubeVela 1.11 cluster for what the 1.12 upgrade refuses or changes, and prints a
# fix for each finding. It only reads: kubectl get and list, kubectl api-resources and api-versions,
# helm get values, helm get manifest and helm list, and renders the release manifest with kubectl
# create --dry-run=client. It also reads the Helm release records (Secrets) of helmchart components
# outside the system namespace, keeping only the kind and name of each object they install.
#
# Usage:
#   hack/preupgrade-check-1.12.sh [--release NAME] [--namespace NS] [--json] [-v | -q] [--resolve] [--from-dir DIR]
#     --release     Helm release name (default kubevela)
#     --namespace   release namespace (default vela-system)
#     --json        print the findings as JSON
#     -v            also list each check (numbered 1 to 46 in the analysis below) with its finding count
#     -q            print only the summary line
#     --resolve     resolve the hostnames workflow steps call, from this machine (not from the
#                   cluster, whose DNS can differ), and check the addresses too
#     --from-dir    read captured files from DIR instead of the cluster (see collect below for names);
#                   with --resolve, the captured hosts are resolved afresh
#
# Exit codes: 0 no errors, 1 errors found, 2 the check could not run (a missing tool, no cluster,
# KubeVela not installed).
#
# Needs kubectl, jq, base64 and gzip. helm is optional: without it the release values are not read,
# and the checks that depend on them assume the gates the controller runs with now and the 1.12
# defaults. zstd is needed to read ResourceTrackers compressed with it (the chart's default,
# featureGates.zstdResourceTracker): without it each such tracker is reported as unread
# (resourcetrackers-unread), and the checks that read trackers are incomplete for its Application.
#
# Findings are judged for the controller version running now. A change that was backported to the
# running version already applies, so an object it refuses is reported as a warning that it fails
# today, with the same fix; before the backport it is an error the upgrade introduces. A controller
# already on 1.12 gets one line saying so (an info finding with --json) and exit 0.
set -euo pipefail

release=kubevela
namespace=vela-system
format=text
verbosity=normal
from_dir=""
resolve=false

while [ $# -gt 0 ]; do
	case "$1" in
	--release) release="$2"; shift ;;
	--namespace) namespace="$2"; shift ;;
	--json) format=json ;;
	-v | --verbose) verbosity=verbose ;;
	-q | --quiet) verbosity=quiet ;;
	--resolve) resolve=true ;;
	--from-dir) from_dir="$2"; shift ;;
	-h | --help) sed -n '2,32p' "$0"; exit 0 ;;
	*) echo "error: unknown argument $1" >&2; exit 2 ;;
	esac
	shift
done

command -v jq >/dev/null || { echo "error: jq is not installed" >&2; exit 2; }

tmp="$(mktemp -d)"
chmod 700 "$tmp"
trap 'rm -rf "$tmp"' EXIT

# Definitions shared by the collector's queries and the analysis.
read -r -d '' lib <<'JQ' || true
def items($f): ($f[0] // {}) | (.items // []);
def nn: "\(.metadata.namespace)/\(.metadata.name)";
def trim: gsub("^\\s+|\\s+$"; "");
# $v, or $d when $v is unset; unlike $v // $d, a false $v stays false.
def orelse($v; $d): if $v == null then $d else $v end;
def byname($l): reduce $l[] as $d ({}; .[$d | nn] = $d);

# The steps an Application runs: its own, or those of the Workflow it references (its namespace,
# then the system one), with sub-steps.
def appsteps($wfidx; $sysns):
  .metadata.namespace as $appns
  | (if ((.spec.workflow.steps // []) | length) > 0 then .spec.workflow.steps
     elif (.spec.workflow.ref // "") != "" then
       (($wfidx[$appns + "/" + .spec.workflow.ref] // $wfidx[$sysns + "/" + .spec.workflow.ref]).steps // [])
     else [] end)
  | .[] | ., (.subSteps // [])[];

# A step's definition name, without the revision a type such as notification@v1.2.0 pins.
def steptype: (.type // "") | split("@")[0];

# The URLs an HTTP step calls, with where each sits in its properties: a literal url, or the
# Secret key a webhook or notification reads it from.
def stepurls:
  .properties as $p | steptype as $t
  | if $t == "request" then [{at: "url", url: $p.url}]
    elif $t == "webhook" then [{at: "url", url: $p.url.value?, secret: $p.url.secretRef?}]
    elif $t == "notification" then
      [("lark", "dingding", "slack") as $k | select($p[$k] != null)
        | {at: "\($k).url", url: $p[$k].url.value?, secret: $p[$k].url.secretRef?}]
    else [] end
  | map(select((.url | type == "string") or (.secret | type == "object")));

def urlhost:
  sub("^[A-Za-z][A-Za-z0-9+.-]*://"; "") | sub("[/?#].*$"; "") | sub("^.*@"; "")
  | if startswith("[") then (capture("^\\[(?<h>[^\\]]*)\\]").h // "") else sub(":[0-9]*$"; "") end
  | ascii_downcase | rtrimstr(".");
def isip: test("^[0-9]{1,3}(\\.[0-9]{1,3}){3}$") or (test(":") and test("^[0-9a-f:.]+$"));

# controlledby($a): the object's controller reference (the first marked controller, as
# metav1.GetControllerOf reads it) names Application $a: its UID, the core.oam.dev group and the
# Application kind (pkg/appfile/parser.go controlledByApplication).
def controlledby($a):
  ([(.metadata.ownerReferences // [])[] | select(.controller == true)] | first) as $c
  | $c != null and $c.uid == $a.metadata.uid and $c.kind == "Application"
    and (($c.apiVersion // "") | split("/") | if length == 2 then .[0] else "" end) == "core.oam.dev";
JQ

# collect writes one file per kind into $tmp. Every list is read cluster wide. A kind the cluster
# does not serve is written as an empty list only where that is expected (Argo CD).
collect() {
	command -v kubectl >/dev/null || { echo "error: kubectl is not installed" >&2; exit 2; }
	if ! err="$(kubectl get --raw /version 2>&1 >/dev/null)"; then
		echo "error: cannot reach the cluster: $err" >&2
		exit 2
	fi
	if ! kubectl get crd applications.core.oam.dev -o json >"$tmp/crd-applications.json" 2>"$tmp/err"; then
		echo "error: KubeVela is not installed (no applications.core.oam.dev CRD): $(cat "$tmp/err")" >&2
		exit 2
	fi
	if command -v helm >/dev/null; then
		if ! helm get values "$release" -n "$namespace" -o json >"$tmp/helm-values.json" 2>"$tmp/err"; then
			echo "error: cannot read the values of release $release in $namespace: $(cat "$tmp/err")" >&2
			exit 2
		fi
		helm list -n "$namespace" --filter "^${release}\$" -o json >"$tmp/helm-release.json"
		collect_chart_objects
	fi
	local kind file fields
	for kind in applications.core.oam.dev:applications workflows.core.oam.dev:workflows \
		componentdefinitions.core.oam.dev:componentdefinitions traitdefinitions.core.oam.dev:traitdefinitions \
		policydefinitions.core.oam.dev:policydefinitions workflowstepdefinitions.core.oam.dev:workflowstepdefinitions \
		definitionrevisions.core.oam.dev:definitionrevisions namespaces:namespaces; do
		file="${kind#*:}"
		# Definitions keep their managedFields, which show an in-place edit of a builtin.
		fields=""
		case "$file" in *definitions) fields=--show-managed-fields ;; esac
		if ! kubectl get "${kind%%:*}" -A -o json $fields >"$tmp/$file.json" 2>"$tmp/err"; then
			echo "error: cannot list ${kind%%:*}: $(cat "$tmp/err")" >&2
			exit 2
		fi
	done
	# Only where each tracked object is: a tracker can hold whole manifests. A compressed tracker
	# (the chart's default, featureGates.zstdResourceTracker) keeps its list in spec.compression,
	# which decode_trackers reads.
	if ! kubectl get resourcetrackers.core.oam.dev -o json 2>"$tmp/err" | jq '{items: [.items[] | {
		metadata: {name: .metadata.name, labels: (.metadata.labels // {})},
		spec: {managedResources: [(.spec.managedResources // [])[] | {cluster, apiVersion, kind, namespace, name, deleted}],
			compression: (.spec.compression // null)}}]}' \
		>"$tmp/resourcetrackers.json"; then
		echo "error: cannot list resourcetrackers: $(cat "$tmp/err")" >&2
		exit 2
	fi
	# Every ApplicationRevision by metadata only, for the revisions checks: which Application it names,
	# its owner, its hash, and the field managers that wrote what it renders from (its spec, owner
	# references or app.oam.dev/* labels, outside the status subresource). applicationrevisions.json
	# holds only those pinned Applications render from.
	if ! kubectl get applicationrevisions.core.oam.dev -A -o json --show-managed-fields 2>"$tmp/err" | jq '{items: [.items[] | {metadata: {
			name: .metadata.name, namespace: .metadata.namespace,
			labels: ((.metadata.labels // {}) | with_entries(select(.key == "app.oam.dev/name" or .key == "app.oam.dev/app-revision-hash"))),
			ownerReferences: [(.metadata.ownerReferences // [])[] | {apiVersion, kind, name, uid, controller}]},
		writers: [(.metadata.managedFields // [])[] | select((.subresource // "") == "")
			| select(.fieldsV1 | has("f:spec") or ((.["f:metadata"] // {}) | has("f:ownerReferences")
				or ((.["f:labels"] // {}) | keys | any(startswith("f:app.oam.dev/")))))
			| .manager] | unique}]}' \
		>"$tmp/applicationrevisions-all.json"; then
		echo "error: cannot list applicationrevisions: $(cat "$tmp/err")" >&2
		exit 2
	fi
	if ! kubectl get configmaps -A -l config.oam.dev/catalog=velacore-config -o json >"$tmp/configmaps.json" 2>"$tmp/err"; then
		echo "error: cannot list config template ConfigMaps: $(cat "$tmp/err")" >&2
		exit 2
	fi
	# The HTTP guard's deny lists: ConfigMaps in the controller's namespace labelled with the
	# deny template's name.
	local deny_template
	deny_template="$(jq -r '.workflow.httpDeny.configTemplateName // "vela-core-http-deny"' "$tmp/helm-values.json" 2>/dev/null || echo vela-core-http-deny)"
	if ! kubectl get configmaps -n "$namespace" -l "config.oam.dev/type=$deny_template" -o json >"$tmp/deny-configmaps.json" 2>"$tmp/err"; then
		echo "error: cannot list the HTTP deny ConfigMaps: $(cat "$tmp/err")" >&2
		exit 2
	fi
	# Config Secrets keep their metadata and the objects-reference key only; a Helm repository's
	# also keeps its URL's scheme and host and whether it sets a CA or skips TLS verification.
	if ! kubectl get secrets -A -l config.oam.dev/catalog=velacore-config -o json 2>"$tmp/err" |
		jq "$lib"'.items |= map(.data as $d
			| .data = {"objects-reference": ($d["objects-reference"] // null)}
			| if .metadata.labels["config.oam.dev/type"] == "helm-repository" then
				.helmRepo = (($d.url // "" | @base64d) as $u | {scheme: ($u | capture("^(?<s>[A-Za-z][A-Za-z0-9+.-]*)://").s // "" | ascii_downcase),
					host: ($u | urlhost), hasCA: (($d.caFile // "") != ""),
					skipVerify: (($d.insecureSkipTLSVerify // "" | @base64d) == "true")})
			  else . end)' >"$tmp/secrets.json"; then
		echo "error: cannot list config Secrets: $(cat "$tmp/err")" >&2
		exit 2
	fi
	# The release's cluster-gateway Deployment carries the same name label, so the controller's is
	# told apart by its own.
	if ! kubectl get deployments -n "$namespace" -l "app.kubernetes.io/instance=$release,controller.oam.dev/name=vela-core" \
		-o json >"$tmp/deployment.json" 2>"$tmp/err"; then
		echo "error: cannot read the vela-core Deployment: $(cat "$tmp/err")" >&2
		exit 2
	fi
	if [ "$(jq '.items | length' "$tmp/deployment.json")" = 0 ]; then
		echo "error: no vela-core Deployment of release $release in namespace $namespace (pass --release and --namespace)" >&2
		exit 2
	fi
	# Node labels and PriorityClasses, for the affinity trait. Without permission to list them the
	# check runs without them.
	kubectl get nodes -o json >"$tmp/nodes.json" 2>/dev/null || rm -f "$tmp/nodes.json"
	kubectl get priorityclasses -o json >"$tmp/priorityclasses.json" 2>/dev/null || rm -f "$tmp/priorityclasses.json"
	# The Jobs KubeVela applied, by name and labels only, for the task check. Without permission to
	# list them the check runs without them.
	kubectl get jobs -A -l app.oam.dev/component -o json 2>/dev/null |
		jq '{items: [.items[] | {metadata: {namespace: .metadata.namespace, name: .metadata.name, labels: .metadata.labels}}]}' \
			>"$tmp/jobs.json" 2>/dev/null || rm -f "$tmp/jobs.json"
	# CueX Packages, cluster wide, for the packages check. A cluster without the CRD has none.
	if kubectl get crd packages.cue.oam.dev >/dev/null 2>&1; then
		if ! kubectl get packages.cue.oam.dev -A -o json >"$tmp/packages.json" 2>"$tmp/err"; then
			echo "error: cannot list packages.cue.oam.dev: $(cat "$tmp/err")" >&2
			exit 2
		fi
	fi
	# The mutating webhooks, without their caBundle, for the Application entry authentication relies
	# on. Without permission to list them the check runs without them.
	kubectl get mutatingwebhookconfigurations -o json 2>/dev/null |
		jq '{items: [.items[] | {metadata: {name: .metadata.name}, webhooks: [(.webhooks // [])[]
			| {name, failurePolicy, namespaceSelector, objectSelector, clientConfig: {service: .clientConfig.service}}]}]}' \
			>"$tmp/mutatingwebhookconfigurations.json" 2>/dev/null || rm -f "$tmp/mutatingwebhookconfigurations.json"
	# The addon registries, each kept to its key, its name, the Secrets its credentials name and
	# whether it holds a credential inline; no token or password reaches the temp dir. Without the
	# ConfigMap, or permission to read it, the check runs without them.
	kubectl get configmap -n vela-system vela-addon-registry -o json 2>/dev/null |
		jq "$lib"'{items: [(.data.registries // "{}") | fromjson | to_entries[] | .key as $k | .value as $r | {key: $k, name: ($r.name // $k),
			refs: ({git: $r.git.tokenSecretRef?, gitee: $r.gitee.tokenSecretRef?, gitlab: $r.gitlab.tokenSecretRef?,
				helm: $r.helm.tokenSecretRef?, oci: $r.oci.tokenSecretRef?} | with_entries(select((.value // "") != ""))),
			inline: any($r.git.token?, $r.gitee.token?, $r.gitlab.token?, $r.helm.password?, $r.oci.token?; (. // "") != ""),
			helmPassword: (($r.helm.password? // "") != ""),
			helm: ($r.helm.url? // null | if . == null then null
				else {scheme: (capture("^(?<s>[A-Za-z][A-Za-z0-9+.-]*)://").s // "" | ascii_downcase), host: urlhost} end)}]}' \
			>"$tmp/addon-registries.json" 2>/dev/null ||
		rm -f "$tmp/addon-registries.json"
	if kubectl get crd applications.argoproj.io >/dev/null 2>&1; then
		kubectl get applications.argoproj.io -A -o json >"$tmp/argocd-applications.json" 2>"$tmp/err" ||
			echo '{"items":[]}' >"$tmp/argocd-applications.json"
	fi
	collect_secret_hosts
	collect_helm_releases
	collect_pinned_revisions
	collect_api_resources
	collect_workflow_contexts
	collect_flux
}

# collect_api_resources writes the kinds the cluster serves, by group with their scope, and every
# served group version. An aggregated API that does not answer leaves the list partial, which the
# analysis reads as not knowing what is unserved.
collect_api_resources() {
	local partial=false
	kubectl api-resources --no-headers >"$tmp/api-resources.txt" 2>/dev/null || partial=true
	kubectl api-versions >"$tmp/api-versions.txt" 2>/dev/null || partial=true
	if [ -s "$tmp/api-resources.txt" ] && [ -s "$tmp/api-versions.txt" ]; then
		awk 'NF >= 4 {print $1 "\t" $(NF-2) "\t" $(NF-1) "\t" $NF}' "$tmp/api-resources.txt" |
			jq -Rn --argjson partial "$partial" --rawfile v "$tmp/api-versions.txt" '{
				items: [inputs | split("\t") | {resource: .[0], group: (.[1] | if contains("/") then split("/")[0] else "" end), kind: .[3], namespaced: (.[2] == "true")}] | unique,
				versions: ($v | split("\n") | map(select(. != ""))), partial: $partial}' >"$tmp/api-resources.json"
	fi
	rm -f "$tmp/api-resources.txt" "$tmp/api-versions.txt"
}

# collect_chart_objects reads the release's objects with their managedFields, and the manifest they
# were rendered from, to find fields changed outside Helm. ConfigMap and Secret data keep their keys
# only. A
# failure is recorded as {"error": ...} in helm-objects.json, and the check reports it as info.
collect_chart_objects() {
	local strip='del(.status) | (.data, .stringData, .binaryData) |= (if type == "object" then map_values("") else . end)'
	if helm get manifest "$release" -n "$namespace" >"$tmp/manifest.yaml" 2>"$tmp/err" &&
		kubectl create --dry-run=client -o json -f "$tmp/manifest.yaml" 2>"$tmp/err" |
		jq -s "{items: [.[] | if .kind == \"List\" then .items[] else . end | $strip]}" >"$tmp/helm-manifest.json" &&
		kubectl get -f "$tmp/manifest.yaml" -o json --show-managed-fields --ignore-not-found 2>"$tmp/err" |
		jq -s "{items: [.[] | if .kind == \"List\" then .items[] else . end | $strip]}" >"$tmp/helm-objects.json"; then
		:
	else
		head -n 1 "$tmp/err" | jq -Rs '{error: (. | rtrimstr("\n"))}' >"$tmp/helm-objects.json"
	fi
	rm -f "$tmp/manifest.yaml"
}

# steps_query lists, one per line, what jq program $1 derives from every step the Applications run.
steps_query() {
	jq -r -n --arg sysns "$namespace" --slurpfile apps "$tmp/applications.json" --slurpfile wfs "$tmp/workflows.json" \
		"$lib"'
		byname(items($wfs)) as $wfidx
		| items($apps)[] as $a | $a | appsteps($wfidx; $sysns) | '"$1"
}

# collect_secret_hosts reads each Secret key a webhook or notification step takes its URL from, and
# keeps only the URL's host. The value itself is never written or printed. A Secret that cannot be
# read is recorded with the reason, and its URL left unchecked.
collect_secret_hosts() {
	local ns name key host err
	echo '{"items":[' >"$tmp/secret-hosts.json"
	local sep=""
	steps_query 'stepurls[] | select(.secret.name != null) | [$a.metadata.namespace, .secret.name, (.secret.key // "")] | @tsv' |
		sort -u >"$tmp/secret-refs.tsv"
	while IFS="$(printf '\t')" read -r ns name key; do
		[ -n "$name" ] || continue
		if host="$(kubectl get secret -n "$ns" "$name" -o go-template="{{index .data \"$key\"}}" 2>"$tmp/err" |
			jq -Rr "$lib"' @base64d | urlhost' 2>/dev/null)"; then
			printf '%s{"namespace":"%s","name":"%s","key":"%s","host":%s}\n' "$sep" "$ns" "$name" "$key" \
				"$(printf '%s' "$host" | jq -Rs .)" >>"$tmp/secret-hosts.json"
		else
			err="$(head -n 1 "$tmp/err")"
			printf '%s{"namespace":"%s","name":"%s","key":"%s","skipped":%s}\n' "$sep" "$ns" "$name" "$key" \
				"$(printf '%s' "${err:-no such key}" | jq -Rs .)" >>"$tmp/secret-hosts.json"
		fi
		sep=","
	done <"$tmp/secret-refs.tsv"
	echo ']}' >>"$tmp/secret-hosts.json"
}

# collect_workflow_contexts reads, by metadata only, the workflow context ConfigMap each
# Application's status.workflow.contextBackend names in the Application's own namespace, for the
# workflow-context-reference check. One that does not exist is left out; one that cannot be read
# is recorded with the reason.
collect_workflow_contexts() {
	local ns name
	jq -r '.items[] | .metadata.namespace as $ns | (.status.workflow.contextBackend // {}) as $r
		| select(($r.name // "") != "" and (($r.namespace // "") == "" or $r.namespace == $ns))
		| [$ns, $r.name] | @tsv' "$tmp/applications.json" | sort -u | while IFS="$(printf '\t')" read -r ns name; do
			if kubectl get configmap -n "$ns" "$name" -o json --ignore-not-found >"$tmp/ctx.json" 2>"$tmp/err"; then
				[ -s "$tmp/ctx.json" ] || continue
				jq -c '{metadata: {namespace: .metadata.namespace, name: .metadata.name, ownerReferences: (.metadata.ownerReferences // [])}}' "$tmp/ctx.json"
			else
				jq -nc --arg ns "$ns" --arg n "$name" --arg e "$(head -n 1 "$tmp/err")" '{metadata: {namespace: $ns, name: $n}, error: $e}'
			fi
		done | jq -s '{items: .}' >"$tmp/workflow-contexts.json"
	rm -f "$tmp/ctx.json"
}

# collect_flux reads, when Flux is installed, the HelmReleases and Kustomizations KubeVela applied
# (labelled app.oam.dev/name) with what decides which objects they manage, and every object of the
# kinds the resource tree lists under them that carries a Flux release's labels, by metadata only.
# The labels are listed in separate calls: a selector on one does not find the other.
collect_flux() {
	local kinds=deployments.apps,statefulsets.apps,configmaps,secrets,services,persistentvolumeclaims,ingresses.networking.k8s.io,serviceaccounts,roles.rbac.authorization.k8s.io,rolebindings.rbac.authorization.k8s.io
	local found=false label
	: >"$tmp/flux.jsonl"
	if kubectl get crd helmreleases.helm.toolkit.fluxcd.io >/dev/null 2>&1; then
		found=true
		kubectl get helmreleases.helm.toolkit.fluxcd.io -A -l app.oam.dev/name -o json 2>/dev/null |
			jq -c '.items[] | {kind: "HelmRelease", metadata: {namespace: .metadata.namespace, name: .metadata.name},
				namespaces: ([.metadata.namespace, (.spec.targetNamespace // empty), ((.status.history // [])[] | .namespace // empty)] | unique)}' \
			>>"$tmp/flux.jsonl" || true
	fi
	if kubectl get crd kustomizations.kustomize.toolkit.fluxcd.io >/dev/null 2>&1; then
		found=true
		kubectl get kustomizations.kustomize.toolkit.fluxcd.io -A -l app.oam.dev/name -o json 2>/dev/null |
			jq -c '.items[] | {kind: "Kustomization", metadata: {namespace: .metadata.namespace, name: .metadata.name},
				namespaces: ([.metadata.namespace, (.spec.targetNamespace // empty)] | unique),
				inventory: (if .status.inventory.entries then [.status.inventory.entries[] | .id] else null end)}' \
			>>"$tmp/flux.jsonl" || true
	fi
	if $found; then
		for label in helm.toolkit.fluxcd.io/name kustomize.toolkit.fluxcd.io/name; do
			kubectl get "$kinds" -A -l "$label" -o json 2>/dev/null |
				jq -c '.items[] | {kind: "child", apiVersion, objkind: .kind, metadata: {namespace: .metadata.namespace, name: .metadata.name,
					labels: ((.metadata.labels // {}) | with_entries(select(.key | test("toolkit\\.fluxcd\\.io/(name|namespace)$"))))}}' \
				>>"$tmp/flux.jsonl" || true
		done
	fi
	jq -s '{items: (. | unique)}' "$tmp/flux.jsonl" >"$tmp/flux.json"
	rm -f "$tmp/flux.jsonl"
}

# collect_helm_releases finds what the Helm releases of helmchart components outside the system
# namespace hold, for the helm-cluster-scoped check: the release record of each (the Secret Helm
# stores the deployed release in; decode_helm_releases keeps only each object's kind and name), and
# the kinds the cluster serves cluster-scoped. A release record that cannot be read is recorded with
# the reason; a component with no deployed release is skipped. Releases are looked for on this
# cluster only.
collect_helm_releases() {
	local ns name
	# A discovery error on one API group still lists the others, so the list is used as read.
	{ kubectl api-resources --namespaced=false --no-headers 2>/dev/null || true; } | awk 'NF >= 3 {print $(NF-2) "\t" $NF}' |
		jq -R 'split("\t") | {group: (.[0] | if test("/") then split("/")[0] else "" end), kind: .[1]}' |
		jq -s '{items: .}' >"$tmp/cluster-scoped-kinds.json" 2>/dev/null || rm -f "$tmp/cluster-scoped-kinds.json"
	jq -r --arg sysns "$namespace" '.items[] | select(.metadata.namespace != $sysns) | .metadata.namespace as $appns
		| (.spec.components // [])[] | select((.type // "") | split("@")[0] == "helmchart")
		| [(.properties.release.namespace? // $appns), (.properties.release.name? // .name)] | @tsv' "$tmp/applications.json" |
		sort -u | while IFS="$(printf '\t')" read -r ns name; do
			[ -n "$name" ] || continue
			if kubectl get secrets -n "$ns" -l "owner=helm,name=$name,status=deployed" -o json >"$tmp/release.json" 2>"$tmp/err"; then
				jq -c --arg ns "$ns" --arg n "$name" '.items | sort_by(.metadata.labels.version | tonumber? // 0) | last
					| select(. != null) | {namespace: $ns, name: $n,
						secret: {metadata: {namespace: .metadata.namespace, name: .metadata.name, labels: .metadata.labels},
							data: {release: .data.release}}}' "$tmp/release.json"
			else
				jq -nc --arg ns "$ns" --arg n "$name" --arg e "$(head -n 1 "$tmp/err")" '{namespace: $ns, name: $n, error: $e}'
			fi
		done | jq -s '{items: .}' >"$tmp/helm-release-secrets.json"
	rm -f "$tmp/release.json"
}

# decode_helm_releases turns each release record in helm-release-secrets.json into the objects its
# manifest and hooks create, as {apiVersion, kind, name}, in helm-releases.json, and removes the
# records: they hold the release's values. A record is base64 (the Secret's encoding) of base64 of
# the gzipped release JSON, as Helm's Secret storage driver writes it.
decode_helm_releases() {
	[ -f "$tmp/helm-release-secrets.json" ] || return 0
	local i n data
	n="$(jq '.items | length' "$tmp/helm-release-secrets.json")"
	: >"$tmp/helm-releases.jsonl"
	for ((i = 0; i < n; i++)); do
		data="$(jq -r --argjson i "$i" '.items[$i].secret.data.release // empty' "$tmp/helm-release-secrets.json")"
		if [ -z "$data" ]; then
			jq -c --argjson i "$i" '.items[$i] | {namespace, name, error: (.error // "the release record has no data")}' \
				"$tmp/helm-release-secrets.json" >>"$tmp/helm-releases.jsonl"
			continue
		fi
		if printf '%s' "$data" | b64decode 2>/dev/null | b64decode >"$tmp/release.bin" 2>/dev/null &&
			{ if [ "$(head -c 2 "$tmp/release.bin" | od -An -tx1 | tr -d ' \n')" = 1f8b ]; then gzip -dc <"$tmp/release.bin"; else cat "$tmp/release.bin"; fi; } |
			jq -r '(.manifest // ""), ((.hooks // [])[] | .manifest // "") | "---\n" + .' >"$tmp/release.yaml" 2>/dev/null; then
			# The top-level kind and apiVersion of each document, and the name under metadata, as
			# Helm writes them: one document per ---, keys at the start of the line.
			awk '
				function val(s) { sub(/^[^:]*:[ \t]*/, "", s); sub(/[ \t]+#.*$/, "", s); sub(/[ \t]+$/, "", s); gsub(/^["\047]|["\047]$/, "", s); return s }
				function flush() { if (kind != "") print api "\t" kind "\t" name; api = ""; kind = ""; name = ""; meta = 0 }
				/^---/ { flush(); next }
				/^apiVersion:/ { api = val($0); meta = 0; next }
				/^kind:/ { kind = val($0); meta = 0; next }
				/^metadata:/ { meta = 1; next }
				/^[^ \t#]/ { meta = 0 }
				meta && name == "" && /^  name:/ { name = val($0) }
				END { flush() }' "$tmp/release.yaml" |
				jq -R 'split("\t") | {apiVersion: .[0], kind: .[1], name: (.[2] // "")}' |
				jq -sc --argjson i "$i" --slurpfile r "$tmp/helm-release-secrets.json" \
					'{namespace: $r[0].items[$i].namespace, name: $r[0].items[$i].name, objects: .}' >>"$tmp/helm-releases.jsonl"
		else
			jq -c --argjson i "$i" '.items[$i] | {namespace, name, error: "the release record does not decode"}' \
				"$tmp/helm-release-secrets.json" >>"$tmp/helm-releases.jsonl"
		fi
	done
	jq -s '{items: .}' "$tmp/helm-releases.jsonl" >"$tmp/helm-releases.json"
	rm -f "$tmp/helm-releases.jsonl" "$tmp/helm-release-secrets.json" "$tmp/release.bin" "$tmp/release.yaml"
}

# collect_pinned_revisions reads, for each Application pinned with app.oam.dev/publishVersion, the
# ApplicationRevision its status.latestRevision names, keeping who created it (owner references,
# labels) and its publishVersion. One that cannot be read is recorded with the reason.
collect_pinned_revisions() {
	local ns name
	jq -r '.items[] | select((.metadata.annotations // {})["app.oam.dev/publishVersion"] != null)
		| select((.status.latestRevision.name // "") != "") | [.metadata.namespace, .status.latestRevision.name] | @tsv' \
		"$tmp/applications.json" | sort -u | while IFS="$(printf '\t')" read -r ns name; do
			if kubectl get applicationrevisions.core.oam.dev -n "$ns" "$name" -o json --ignore-not-found >"$tmp/apprev.json" 2>"$tmp/err"; then
				[ -s "$tmp/apprev.json" ] || continue
				jq -c '{metadata: {namespace: .metadata.namespace, name: .metadata.name, labels: (.metadata.labels // {}),
					annotations: ((.metadata.annotations // {}) | with_entries(select(.key == "app.oam.dev/publishVersion"))),
					ownerReferences: (.metadata.ownerReferences // [])}}' "$tmp/apprev.json"
			else
				jq -nc --arg ns "$ns" --arg n "$name" --arg e "$(head -n 1 "$tmp/err")" '{metadata: {namespace: $ns, name: $n}, error: $e}'
			fi
		done | jq -s '{items: .}' >"$tmp/applicationrevisions.json"
	rm -f "$tmp/apprev.json"
}

# resolve_host prints the addresses this machine resolves a hostname to, one per line.
resolve_host() {
	if command -v getent >/dev/null; then
		getent ahosts "$1" 2>/dev/null | awk '{print $1}'
	elif command -v dscacheutil >/dev/null; then
		dscacheutil -q host -a name "$1" 2>/dev/null | awk '/^ip(v6)?_address:/ {print $2}'
	elif command -v dig >/dev/null; then
		dig +short A "$1" 2>/dev/null
		dig +short AAAA "$1" 2>/dev/null
	fi
}

# collect_resolved resolves every host the steps call, from a literal URL or a Secret's.
collect_resolved() {
	local host
	echo '{}' >"$tmp/resolved.json"
	for host in $({
		steps_query 'stepurls[] | select(.url != null) | .url | urlhost'
		jq -r "$lib"' .items[] | .host // empty | urlhost' "$tmp/secret-hosts.json"
	} | jq -Rr "$lib"' select(isip | not)' | sort -u); do
		resolve_host "$host" | { grep -E '^[0-9a-fA-F:.]+$' || true; } | sort -u | jq -R . | jq -s --arg h "$host" '{($h): .}' >"$tmp/one.json"
		jq -s '.[0] * .[1]' "$tmp/resolved.json" "$tmp/one.json" >"$tmp/merged.json"
		mv "$tmp/merged.json" "$tmp/resolved.json"
	done
}

if [ -n "$from_dir" ]; then
	[ -d "$from_dir" ] || { echo "error: --from-dir $from_dir is not a directory" >&2; exit 2; }
	[ -f "$from_dir/crd-applications.json" ] || { echo "error: $from_dir has no crd-applications.json" >&2; exit 2; }
	cp "$from_dir"/*.json "$tmp/"
else
	collect
fi

# b64decode decodes standard base64 from stdin (GNU base64 -d, or -D on older macOS).
b64decode() {
	if base64 -d </dev/null >/dev/null 2>&1; then base64 -d; else base64 -D; fi
}

# decode_trackers reads the managed resources of every compressed ResourceTracker: spec.compression.data is base64 of the JSON list,
# compressed as spec.compression.type says (zstd or gzip; github.com/kubevela/pkg/util/compression).
# A tracker that cannot be read here (zstd is not installed, or the data does not decode) keeps no
# list and records why in .undecoded, which the analysis reports: its Application's checks are
# incomplete, never passed. PREUPGRADE_ZSTD names the zstd command (default zstd).
decode_trackers() {
	local zstd_cmd="${PREUPGRADE_ZSTD:-zstd}" i type data out
	: >"$tmp/rt-decoded.jsonl"
	jq -r '.items | to_entries[]
		| select((.value.spec.compression.type // "") != "")
		| "\(.key)\t\(.value.spec.compression.type)\t\(.value.spec.compression.data // "")"' "$tmp/resourcetrackers.json" |
		while IFS="$(printf '\t')" read -r i type data; do
			case "$type" in
			zstd)
				if ! command -v "$zstd_cmd" >/dev/null; then
					jq -nc --argjson i "$i" '{i: $i, why: "it is compressed with zstd, and zstd is not installed where this check runs"}'
					continue
				fi
				: >"$tmp/err"
				out="$(printf '%s' "$data" | b64decode 2>>"$tmp/err" | "$zstd_cmd" -dcq 2>>"$tmp/err")" || out=""
				;;
			gzip)
				: >"$tmp/err"
				out="$(printf '%s' "$data" | b64decode 2>>"$tmp/err" | gzip -dc 2>>"$tmp/err")" || out=""
				;;
			*)
				jq -nc --argjson i "$i" --arg t "$type" '{i: $i, why: "its compression type \($t) is not one this check knows"}'
				continue
				;;
			esac
			if [ -z "$out" ] || ! printf '%s' "$out" | jq -ce --argjson i "$i" \
				'if type == "array" then {i: $i, managedResources: [.[] | {cluster, apiVersion, kind, namespace, name, deleted}]}
				else error("not a list") end' 2>/dev/null; then
				jq -nc --argjson i "$i" --arg t "$type" --arg e "$(sed -n '/[^[:space:]]/{p;q;}' "$tmp/err")" \
					'{i: $i, why: "its \($t) data does not decode\(if $e != "" then " (\($e))" else "" end)"}'
			fi
		done >"$tmp/rt-decoded.jsonl"
	jq --slurpfile d "$tmp/rt-decoded.jsonl" '
		reduce $d[] as $r (.; if $r.why then .items[$r.i].undecoded = $r.why
			else .items[$r.i].spec.managedResources = $r.managedResources end)
		| .items |= map(if .spec.compression then .spec |= del(.compression) else . end)' \
		"$tmp/resourcetrackers.json" >"$tmp/rt.json"
	mv "$tmp/rt.json" "$tmp/resourcetrackers.json"
	rm -f "$tmp/rt-decoded.jsonl"
}

# Lists that are absent are empty; the helm files stay absent, which the analysis reports.
for f in applications workflows componentdefinitions traitdefinitions policydefinitions workflowstepdefinitions \
	definitionrevisions namespaces configmaps deny-configmaps secrets secret-hosts deployment argocd-applications packages \
	resourcetrackers helm-releases cluster-scoped-kinds applicationrevisions addon-registries \
	applicationrevisions-all workflow-contexts flux; do
	[ -s "$tmp/$f.json" ] || echo '{"items":[]}' >"$tmp/$f.json"
done
decode_trackers
decode_helm_releases
if $resolve; then
	echo "note: --resolve looks hostnames up from this machine, not from the cluster, whose DNS can answer differently" >&2
	collect_resolved
fi
[ -s "$tmp/resolved.json" ] || echo '{}' >"$tmp/resolved.json"
[ -s "$tmp/api-resources.json" ] || echo '{}' >"$tmp/api-resources.json"
nodes_read=true
if [ ! -s "$tmp/nodes.json" ]; then
	nodes_read=false
	echo '{"items":[]}' >"$tmp/nodes.json"
fi
jobs_read=true
if [ ! -s "$tmp/jobs.json" ]; then
	jobs_read=false
	echo '{"items":[]}' >"$tmp/jobs.json"
fi
mwh_read=true
if [ ! -s "$tmp/mutatingwebhookconfigurations.json" ]; then
	mwh_read=false
	echo '{"items":[]}' >"$tmp/mutatingwebhookconfigurations.json"
fi
pcs_read=true
if [ ! -s "$tmp/priorityclasses.json" ]; then
	pcs_read=false
	echo '{"items":[]}' >"$tmp/priorityclasses.json"
fi
helm_read=true
if [ ! -f "$tmp/helm-values.json" ]; then
	helm_read=false
	echo '{}' >"$tmp/helm-values.json"
	echo '[]' >"$tmp/helm-release.json"
fi
[ -f "$tmp/helm-release.json" ] || echo '[]' >"$tmp/helm-release.json"
[ -s "$tmp/helm-objects.json" ] || echo '{"error":"not read"}' >"$tmp/helm-objects.json"
[ -s "$tmp/helm-manifest.json" ] || echo '{"items":[]}' >"$tmp/helm-manifest.json"

# The analysis: one finding per object and problem, as {level, check, object, problem, fix, link}.
read -r -d '' analysis <<'JQ' || true
def guide($a): "https://kubevela.io/docs/upgrade-guides/v1.12/#" + $a;
def f($level; $check; $object; $problem; $fix; $link):
  {level: $level, check: $check, object: $object, problem: $problem, fix: $fix, link: $link};

# A version as [major, minor, patch, release], a pre-release sorting before its release.
def semver:
  (capture("(?<a>[0-9]+)\\.(?<b>[0-9]+)\\.(?<c>[0-9]+)(?<pre>-[0-9A-Za-z.-]+)?") // null)
  | if . == null then null else [(.a | tonumber), (.b | tonumber), (.c | tonumber), (if .pre then 0 else 1 end)] end;

# The release each change shipped in, from the tags: v1.11.1 carries the trait conflict webhook and
# the HTTP guard's deny lists; v1.11.2 the loopback denial, the timeout bounds, the Application
# namespace rule for helmchart sources, Terraform SSH keys and config steps, and the vela-cli Job's
# account. A change with no entry is in no released 1.11, so every 1.11 meets it first at 1.12.
def first_version: {
  "trait-conflicts": "1.11.1", "http-deny": "1.11.1", "http-loopback": "1.11.2", "http-timeout": "1.11.2",
  "helm-sources": "1.11.2", "terraform-ssh": "1.11.2", "vela-cli-account": "1.11.2", "config-steps": "1.11.2"};

($values[0] // {}) as $vals
| ($vals.systemDefinitionNamespace // $ns | if . == "" or . == null then $ns else . end) as $sysns
| (items($deploy)[0].spec.template.spec.containers[0] // {}) as $ctr
| ($ctr.args // []) as $args
| ([$args[] | select(startswith("--feature-gates=")) | ltrimstr("--feature-gates=") | split(",")[]
    | select(contains("=")) | split("=") | {(.[0]): (.[1] == "true")}] | add // {}) as $now
# A flag's value, as --name=value or as --name followed by the value.
| def arg($n): [range($args | length) as $i | $args[$i]
    | if startswith("--" + $n + "=") then ltrimstr("--" + $n + "=")
      elif . == "--" + $n then ($args[$i + 1] // empty) else empty end] | last;
# legacyset($k): legacy.$k is audit or on, keeping what 1.12 refuses. The release's value wins; else
# the controller's --legacy-<k> flag, which 1.11 patches after 1.11.2 carry, or vela-core started by hand.
  def legacyset($k):
    (if (($vals.legacy // {}) | has($k)) then $vals.legacy[$k]
     else arg("legacy-" + ($k | gsub("(?<u>[A-Z]+)"; "-" + (.u | ascii_downcase)))) // "off" end
     | tostring | ascii_downcase) as $m | ($m == "audit" or $m == "on" or $m == "true");

# The controller version running now: its image tag, else its version label, else the chart's.
  ([($ctr.image // "" | sub("@.*$"; "") | if test(":") then split(":") | last else "" end),
    (items($deploy)[0].metadata.labels["app.kubernetes.io/version"] // ""),
    ($release[0][0].chart // "" | ltrimstr("vela-core-"))]
   | map(select(semver != null)) | first // null) as $runningStr
| ($runningStr | if . == null then null else semver end) as $running
| def since($change): first_version[$change] != null and $running != null and $running >= (first_version[$change] | semver);
  def vlabel: if $runningStr == null then "an unknown version" else "v" + ($runningStr | ltrimstr("v")) end;

# A finding whose change may already apply: reported as failing today once the running version
# carries it, otherwise as what 1.12 refuses.
  def fx($change; $level; $check; $object; $detail; $refusal; $fix; $link):
    if since($change) then
      f("warn"; $check; $object; "already refused on \(vlabel) (since \(first_version[$change])): \($detail)"; $fix; $link)
    else f($level; $check; $object; "\($detail); \($refusal)"; $fix; $link) end;

# What the upgrade will run with: the release's values over the 1.12 defaults. Without the values,
# the gates the controller runs with now.
  def gate($value; $gate; $default):
    if $helmRead then (if $value == null then $default else $value end)
    else (if $now[$gate] == null then $default else $now[$gate] end) end;
  {BlockPrivateHTTPAddresses: gate($vals.featureGates.blockPrivateHTTPAddresses; "BlockPrivateHTTPAddresses"; false),
   DisableWorkflowHTTP: gate($vals.featureGates.disableWorkflowHTTP; "DisableWorkflowHTTP"; false),
   RestrictDefinitionNamespaces: gate($vals.featureGates.restrictDefinitionNamespaces; "RestrictDefinitionNamespaces"; true),
   AuthenticateApplication: gate($vals.authentication.enabled; "AuthenticateApplication"; false),
   EnableGlobalPolicies: gate($vals.featureGates.enableGlobalPolicies; "EnableGlobalPolicies"; false),
   EnableApplicationScopedPolicies: gate($vals.featureGates.enableApplicationScopedPolicies; "EnableApplicationScopedPolicies"; false),
   allowNamespaceGlobalPolicies: ($vals.controllerArgs.allowNamespaceGlobalPolicies // false),
   allowSkipGlobalPolicies: ($vals.controllerArgs.allowSkipGlobalPolicies // false)} as $after

# Go's time.ParseDuration, to seconds; null when it does not parse.
| def duration:
    if . == "0" or . == "+0" or . == "-0" then 0
    elif test("^[+-]?(([0-9]+(\\.[0-9]*)?|\\.[0-9]+)(ns|us|µs|μs|ms|s|m|h))+$") then
      (if startswith("-") then -1 else 1 end) as $sign
      | ([scan("([0-9]*\\.?[0-9]*)(ns|us|µs|μs|ms|s|m|h)") | (.[0] | tonumber) *
          ({"ns": 1e-9, "us": 1e-6, "µs": 1e-6, "μs": 1e-6, "ms": 1e-3, "s": 1, "m": 60, "h": 3600}[.[1]])] | add) * $sign
    else null end;
  (arg("max-workflow-http-timeout") // "60s") as $maxNowStr
| (if $helmRead then ($vals.workflow.http.maxTimeout // "60s") else $maxNowStr end) as $maxAfterStr
| ($maxNowStr | duration // 60) as $maxNow
| ($maxAfterStr | duration // 60) as $maxAfter

| byname(items($cdefs)) as $cidx | byname(items($tdefs)) as $tidx | byname(items($pdefs)) as $pidx
| byname(items($sdefs)) as $sidx | byname(items($wfs)) as $wfidx | byname(items($revs)) as $revidx
| def steps: appsteps($wfidx; $sysns);

# Definitions resolve as GetCapabilityDefinition does: the Application's namespace first, then the
# system one; type@vN reads the DefinitionRevision <type>-vN, falling back to the live definition.
  def resolve($kind; $type; $appns):
    ({"c": $cidx, "t": $tidx, "p": $pidx, "s": $sidx}[$kind]) as $idx
    | ($type | split("@")) as $parts
    | ($idx[$appns + "/" + $parts[0]] // $idx[$sysns + "/" + $parts[0]]) as $live
    | if ($parts | length) > 1 then
        ($parts[0] + "-" + $parts[1]) as $rn
        | ($revidx[$appns + "/" + $rn] // $revidx[$sysns + "/" + $rn]) as $rev
        | ({"c": "componentDefinition", "t": "traitDefinition", "p": "policyDefinition", "s": "workflowStepDefinition"}[$kind]) as $field
        | if $rev != null and $rev.spec[$field] != null then ($rev.spec[$field] + {_revision: $rev.metadata.name}) else $live end
      else $live end;

# A component renders a Job when it is a task whose definition, if one can be seen, has a Job
# workload; hasjob is whether the Jobs read include that component's.
  def rendersjob($c; $appns):
    (($c.type // "") | split("@")[0] == "task")
    and ((resolve("c"; $c.type; $appns).spec.workload.definition.kind? // "Job") == "Job");
  def hasjob($a; $c):
    any(items($jobs)[]; .metadata.labels["app.oam.dev/component"] == $c.name
      and .metadata.labels["app.oam.dev/name"] == $a.metadata.name
      and (.metadata.labels["app.oam.dev/namespace"] // .metadata.namespace) == $a.metadata.namespace);

# A Kubernetes label selector (labels.Parse) against a label map. A term this does not understand
# matches nothing, as an unparseable selector does.
  def termmatch($l):
    if test("^!\\s*[A-Za-z0-9./_-]+$") then ($l | has(ltrimstr("!") | trim) | not)
    elif test("^\\S+\\s+notin\\s*\\(") then
      capture("^(?<k>\\S+)\\s+notin\\s*\\((?<v>[^)]*)\\)$") as $m
      | ($m.v | split(",") | map(trim)) as $vs
      | (($l | has($m.k) | not) or (($vs | index($l[$m.k])) == null))
    elif test("^\\S+\\s+in\\s*\\(") then
      capture("^(?<k>\\S+)\\s+in\\s*\\((?<v>[^)]*)\\)$") as $m
      | ($m.v | split(",") | map(trim)) as $vs
      | (($l | has($m.k)) and (($vs | index($l[$m.k])) != null))
    elif test("^[A-Za-z0-9./_-]+\\s*[<>]\\s*-?[0-9]+$") then
      capture("^(?<k>[A-Za-z0-9./_-]+)\\s*(?<op>[<>])\\s*(?<n>-?[0-9]+)$") as $m
      | ($l[$m.k] // "") as $v
      | ($v | test("^-?[0-9]+$")) and
        (if $m.op == ">" then ($v | tonumber) > ($m.n | tonumber) else ($v | tonumber) < ($m.n | tonumber) end)
    elif test("!=") then (split("!=") | map(trim)) as [$k, $v] | ($l[$k] != $v)
    elif test("=") then (split("=") | map(select(. != "")) | map(trim)) as [$k, $v] | ($l[$k] == $v)
    elif test("^[A-Za-z0-9./_-]+$") then ($l | has(.))
    else false end;
  def selmatch($expr; $l):
    ($expr | trim) as $e
    | if $e == "" then true
      else [$e | scan("(?:[^,(]|\\([^)]*\\))+") | trim | select(. != "")] | all(termmatch($l)) end;
# A metav1.LabelSelector (matchLabels, matchExpressions) against a label map.
  def lsmatch($sel; $l):
    all(($sel.matchLabels // {}) | to_entries[]; $l[.key] == .value)
    and all(($sel.matchExpressions // [])[];
      . as $e | ($l | has($e.key)) as $has
      | if $e.operator == "In" then $has and (($e.values // []) | index($l[$e.key])) != null
        elif $e.operator == "NotIn" then ($has | not) or (($e.values // []) | index($l[$e.key])) == null
        elif $e.operator == "Exists" then $has
        elif $e.operator == "DoesNotExist" then ($has | not)
        else false end);

# A node against a nodeSelector map and required NodeSelectorTerms (ORed; an empty term matches
# nothing), as the scheduler reads them.
  def nodereq($r; $l):
    ($l | has($r.key)) as $has | ($l[$r.key] // "") as $v | ($r.values // []) as $vs
    | if $r.operator == "In" then $has and ($vs | index($v)) != null
      elif $r.operator == "NotIn" then ($has | not) or ($vs | index($v)) == null
      elif $r.operator == "Exists" then $has
      elif $r.operator == "DoesNotExist" then ($has | not)
      elif $r.operator == "Gt" or $r.operator == "Lt" then
        $has and ($v | test("^-?[0-9]+$")) and (($vs[0] // "") | test("^-?[0-9]+$"))
        and (if $r.operator == "Gt" then ($v | tonumber) > ($vs[0] | tonumber) else ($v | tonumber) < ($vs[0] | tonumber) end)
      else false end;
  def nodefits($sel; $terms):
    (.metadata.labels // {}) as $l | {"metadata.name": .metadata.name} as $fields
    | all($sel | to_entries[]; $l[.key] == .value)
      and ($terms == null or any($terms[];
        (((.matchExpressions // []) + (.matchFields // [])) | length) > 0
        and all((.matchExpressions // [])[]; nodereq(.; $l)) and all((.matchFields // [])[]; nodereq(.; $fields))));

# managedFields paths (FieldsV1 keys): whether the chart's manifest object sets one, a readable
# form of it, and the fields vela-core itself sets at runtime.
  def chartsets($pth):
    reduce $pth[] as $e (.;
      if . == null then null
      elif ($e | startswith("f:")) then (if type == "object" then .[$e[2:]] else null end)
      elif ($e | startswith("k:")) then ($e[2:] | fromjson) as $k
        | (if type == "array" then ([.[] | . as $i | select(all($k | to_entries[]; $i[.key] == .value))] | first) else null end)
      elif ($e | startswith("v:")) then ($e[2:] | fromjson) as $v | (if type == "array" and (index([$v]) != null) then $v else null end)
      else null end)
    | . != null;
  def fieldpath:
    map(if startswith("f:") then "." + .[2:]
        elif startswith("k:") then "[" + (.[2:] | fromjson | to_entries | map("\(.key)=\(.value | tojson)") | join(",")) + "]"
        elif startswith("v:") then "[=\(.[2:])]" else . end) | join("");
  def runtimefield($pth):
    $pth[-1] == "f:caBundle" or ($pth[0] == "f:webhooks" and $pth[-1] == "f:failurePolicy")
    or $pth == ["f:metadata", "f:annotations", "f:deployment.kubernetes.io/revision"];

# traitConflictRuleMatches in pkg/webhook/core.oam.dev/v1beta1/application/validation.go.
  def rulematch($rule; $t):
    ($t.spec.definitionRef.name // "") as $ref
    | if $rule == "*" then true
      elif ($rule | startswith("labelSelector:")) then selmatch($rule | ltrimstr("labelSelector:"); $t.metadata.labels // {})
      elif $rule == $t.metadata.name then true
      elif $ref != "" and $rule == $ref then true
      elif ($rule | startswith("*.")) then ($ref | index(".")) as $i | ($i != null and $ref[$i + 1:] == ($rule | ltrimstr("*.")))
      else false end;
  def conflicts($a; $b): any(($a.spec.conflictsWith // [])[]; rulematch(.; $b));

# path.Match, as definition restrictions and namespace patterns use it. A pattern path.Match
# refuses matches nothing, as in nsrestrict.
  def globtok: "\\\\.|\\[\\^?(?:(?:\\\\.|[^\\]\\\\-])(?:-(?:\\\\.|[^\\]\\\\-]))?)+\\]|[^\\[\\\\]";
  def globvalid: test("^(?:" + globtok + ")*$");
  def reesc: gsub("(?<c>[^A-Za-z0-9_])"; "\\\(.c)");
  def globre:
    [scan(globtok)] | map(
      if . == "*" then "[^/]*" elif . == "?" then "[^/]"
      elif startswith("\\") then .[1:] | reesc
      elif startswith("[") then
        (if .[1:2] == "^" then ["[^", .[2:-1]] else ["[", .[1:-1]] end) as [$open, $body]
        | $open + ([$body | scan("\\\\.|.")] | map(if . == "-" then . elif startswith("\\") then .[1:] | reesc else reesc end) | join("")) + "]"
      else reesc end) | join("");
  def globmatch($p): . as $s | ($p | globvalid) and ($s | test("^" + ($p | globre) + "$"));

# Whether Go's regexp.Compile refuses an expression. jq's Oniguruma takes constructs RE2 leaves out
# (lookaround, backreferences, possessive and nested repeats, more escapes and flags) and refuses
# some RE2 takes, so the syntax is checked here token by token. Unicode class names are not.
  def goescape($inclass):
    .[1:] as $e
    | if $e == "" then false
      elif ($e | test("^x[0-9A-Fa-f]{2}$")) or ($e | test("^p\\{[A-Za-z_]+\\}$")) then true
      elif ($e | test("^x\\{[0-9A-Fa-f]+\\}$")) then ($e[2:-1] | ascii_downcase | sub("^0+"; "")) | (length < 6) or (length == 6 and . <= "10ffff")
      elif ($e | test("^[0-7]+$")) then ($e | test("^(0[0-7]{0,2}|[1-7][0-7]{1,2})$"))
      elif ($e | test("^[A-Za-z]$")) then ($inclass | if . then "dDsSwWpPafnrtv" else "AbBzdDsSwWpPafnrtv" end | contains($e))
      elif ($e | test("^[0-9]$")) then false
      else ($e | explode[0]) < 128 end;
  def gosetclass: startswith("[:") or test("^\\\\[dDsSwWpP]");
  def goclass:
    (.[1:-1] | ltrimstr("^")) as $in
    | [$in | scan("\\[:\\^?[A-Za-z]*:\\]|\\\\(?:x\\{[0-9A-Fa-f]+\\}|x[0-9A-Fa-f]{2}|p\\{[A-Za-z_]+\\}|[0-7]{1,3}|.)?|.")] as $t
    | all($t[]; if startswith("[:") then (ltrimstr("[:") | ltrimstr("^") | rtrimstr(":]")) as $n
          | ["alnum", "alpha", "ascii", "blank", "cntrl", "digit", "graph", "lower", "print", "punct", "space", "upper", "word", "xdigit"] | index($n) != null
        elif startswith("\\") then goescape(true) else true end)
      and all(range(1; ($t | length) - 1); . as $i | ($t[$i] != "-")
        or (($t[$i - 1] | gosetclass | not) and ($t[$i + 1] | gosetclass | not)
          and (($t[$i - 1] | length) != 1 or ($t[$i + 1] | length) != 1 or ($t[$i - 1] | explode[0]) <= ($t[$i + 1] | explode[0]))));
  def gorefuses:
    [scan("\\\\Q.*?(?:\\\\E|$)|\\[\\^?\\]?(?:\\[:\\^?[A-Za-z]*:\\]|\\\\.|[^\\]\\\\])*\\]|\\\\(?:x\\{[0-9A-Fa-f]+\\}|x[0-9A-Fa-f]{2}|p\\{[A-Za-z_]+\\}|[0-7]{1,3}|.)?|\\(\\?(?:P?<[A-Za-z0-9_]+>|[imsU]*(?:-[imsU]*)?[:)])|\\(\\?|\\{[0-9]+(?:,[0-9]*)?\\}|.")]
    | reduce .[] as $k ({prev: "open", depth: 0, bad: false};
        if .bad then .
        elif ($k | startswith("\\Q")) then (if ($k | IN("\\Q", "\\Q\\E")) then . else .prev = "atom" end)
        elif ($k | startswith("[")) then (if ($k | length) > 1 and ($k | goclass) then .prev = "atom" else .bad = true end)
        elif ($k | startswith("\\")) then (if ($k | goescape(false)) then .prev = "atom" else .bad = true end)
        elif $k == "(?" then .bad = true
        elif ($k | startswith("(?")) and ($k | endswith(")")) then .prev = "open"
        elif ($k | startswith("(")) then .prev = "open" | .depth += 1
        elif $k == ")" then .depth -= 1 | .prev = "atom" | (if .depth < 0 then .bad = true else . end)
        elif $k == "|" then .prev = "open"
        elif $k == "?" and .prev == "rep" then .prev = "lazy"
        elif ($k | IN("*", "+", "?")) or ($k | test("^\\{[0-9]")) then
          if .prev != "atom" then .bad = true
          elif ($k | startswith("{")) and ([$k | scan("[0-9]+") | tonumber] | any(. > 1000) or (length == 2 and .[0] > .[1])) then .bad = true
          else .prev = "rep" end
        else .prev = "atom" end)
    | .bad or .depth != 0;

# Addresses as bit strings, for CIDR matching.
  def hex2n: explode | map(if . >= 97 then . - 87 elif . >= 65 then . - 55 else . - 48 end) | reduce .[] as $d (0; . * 16 + $d);
  def bits($w): . as $n | [range($w - 1; -1; -1) as $i | (($n / pow(2; $i)) | floor) % 2 | tostring] | join("");
  def v6groups:
    (if test("::") then (split("::") as [$a, $b]
        | ($a | if . == "" then [] else split(":") end) as $x
        | ($b | if . == "" then [] else split(":") end) as $y
        | $x + [range(8 - ($x | length) - ($y | length)) | "0"] + $y)
     else split(":") end) | map(("0000" + .)[-4:] | ascii_downcase);
  def ipbits:
    if test("^[0-9]{1,3}(\\.[0-9]{1,3}){3}$") then {fam: 4, bits: (split(".") | map(tonumber | bits(8)) | join(""))}
    elif test("^::ffff:[0-9]{1,3}(\\.[0-9]{1,3}){3}$") then ltrimstr("::ffff:") | ipbits
    elif test(":") and test("^[0-9a-f:]+$") then
      v6groups as $g
      | if ($g | length) == 8 and all($g[]; test("^[0-9a-f]{4}$")) then {fam: 6, bits: ($g | map(hex2n | bits(16)) | join(""))} else null end
    else null end;
  def cidrof: (split("/") as [$ip, $len] | ($ip | ascii_downcase | ipbits) as $b
    | if $b == null then null else {fam: $b.fam, prefix: $b.bits[0:(if $len then ($len | tonumber) else ($b.bits | length) end)]} end);
  def nat64: if .fam == 6 and (.bits | startswith("0000000001100100111111111001101100000000000000000000000000000000000000000000000000000000"[0:96]))
    then {fam: 4, bits: .bits[96:]} else null end;

# The HTTP guard's deny entries (kubevela/workflow httpguard, cmd/core/app/http_policy.go), each
# with whether it applies now and after the upgrade.
  ("http-deny" | since(.)) as $guardNow
| ("http-loopback" | since(.)) as $loopNow
| [ ( (["169.254.0.0/16", "a link-local address (169.254.0.0/16, cloud metadata)"], ["fe80::/10", "a link-local address (fe80::/10)"],
     ["fd00:ec2::254", "a cloud metadata address (fd00:ec2::254)"], ["100.100.100.200", "a cloud metadata address (100.100.100.200)"])
    | {cidr: (.[0] | cidrof), why: .[1], now: $guardNow, after: true} ),
    ( (["127.0.0.0/8", "a loopback address (127.0.0.0/8)"], ["::1", "the loopback address (::1)"],
     ["0.0.0.0/8", "an unspecified address (0.0.0.0/8)"], ["::", "the unspecified address (::)"],
     ["64:ff9b:1::/48", "a local-use NAT64 address (64:ff9b:1::/48)"])
    | {cidr: (.[0] | cidrof), why: .[1], now: $loopNow, after: true} ),
    (["10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"][]
    | {cidr: cidrof, why: "a private address (\(.), refused with blockPrivateHTTPAddresses)",
       now: ($guardNow and ($now.BlockPrivateHTTPAddresses // false)), after: $after.BlockPrivateHTTPAddresses}),
    {host: "metadata.google.internal", why: "a cloud metadata host (metadata.google.internal)", now: $guardNow, after: true},
    ( items($deny)[] as $cm | ($cm.data.denyCIDRs // "", $cm.data.denyHosts // "") as $text
      | $text | split("\n")[] | sub("#.*$"; "") | trim | select(. != "") | ascii_downcase | rtrimstr(".")
      | (if (cidrof) != null then {cidr: cidrof} elif startswith("*.") then {suffix: ltrimstr("*.")} else {host: .} end)
        + {why: "in the deny list ConfigMap \($cm | nn)", now: $guardNow, after: true} ),
    ( select($helmRead and orelse($vals.workflow.httpDeny.defaultConfig.enabled; true))
      | ($vals.workflow.httpDeny.defaultConfig.denyCIDRs // [])[], ($vals.workflow.httpDeny.defaultConfig.denyHosts // [])[]
      | ascii_downcase | rtrimstr(".")
      | (if (cidrof) != null then {cidr: cidrof} elif startswith("*.") then {suffix: ltrimstr("*.")} else {host: .} end)
        + {why: "in workflow.httpDeny.defaultConfig in the values", now: false, after: true} ) ] as $denies
| def ipdenied($ip): ($ip | ipbits) as $b
    | if $b == null then [] else [$b, ($b | nat64) | select(. != null)] as $forms
      | [$denies[] | select(.cidr != null) | . as $d | select(any($forms[]; .fam == $d.cidr.fam and (.bits | startswith($d.cidr.prefix))))] end;
  def hostdenied($h):
    if $h | isip then ipdenied($h)
    else [$denies[] | select(.host == $h or (.suffix as $sfx | $sfx != null and $h != $sfx and ($h | endswith("." + $sfx))))]
      + (if $h == "localhost" or ($h | endswith(".localhost")) then ipdenied("127.0.0.1") | map(.why = "localhost, which resolves to " + .why) else [] end)
      + [($resolved[0][$h] // [])[] as $ip | ipdenied($ip)[] | .why = "\($h) resolves to \($ip) on this machine (resolved on this machine, not in the cluster), \(.why)"]
    end;

# Builtin definitions the 1.12 chart ships, by kind; it stamps definitionRestrictions on them.
  {"ComponentDefinition": "addon crate cron-task daemon helmchart k8s-objects raw ref-objects statefulset task webservice worker",
   "TraitDefinition": "affinity annotations command configmap container-image container-ports cpuscaler env expose gateway hostalias hpa ingress ingress-1-20 init-container json-merge-patch json-patch k8s-update-strategy labels lifecycle nocalhost node-affinity podsecuritycontext pure-ingress pvc resource scaler securitycontext service-account service-binding sidecar startup-probe storage topologyspreadconstraints volumes",
   "PolicyDefinition": "apply-once envbinding garbage-collect override read-only replication resource-update shared-resource take-over topology",
   "WorkflowStepDefinition": "apply-application apply-application-in-parallel apply-component apply-deployment apply-object apply-remaining apply-terraform-config apply-terraform-provider build-push-image check-metrics clean-jobs collect-service-endpoints create-config delete-config depends-on-app deploy deploy-cloud-resource deploy-components deploy2env deploy2runtime export-data export-service export2config export2secret generate-jdbc-connection list-config notification print-message-in-status read-config read-object request restart-workflow share-cloud-resource step-group suspend vela-cli webhook"}
  | map_values(split(" ")) as $builtins
| ({overrides: {addon: {namespaces: ["vela-system"]}, "vela-cli": {namespaces: ["vela-system"]}}} * (if $helmRead then ($vals.definitionRestrictions // {}) else {} end)) as $dr
| (reduce items($nss)[] as $n ({}; .[$n.metadata.name] = (($n.metadata.labels // {}) + {"kubernetes.io/metadata.name": $n.metadata.name}))) as $nslabels
# nsrestrict.Of: the restrictions in the spec (the chart stamps them on its builtins) when they
# restrict namespaces, else the definition.oam.dev/restrict-namespaces annotation.
| def restrictionsOf($kind; $d):
    (if $d._revision == null and $d.metadata.namespace == $sysns and (($builtins[$kind] // []) | index($d.metadata.name)) != null
     then ($dr.overrides[$d.metadata.name] // $dr.default // null) else null end) as $stamped
    | ([($d.metadata.annotations["definition.oam.dev/restrict-namespaces"] // "") | split(",")[] | trim | select(. != "")]) as $ann
    | if $stamped != null and ((($stamped.namespaces // []) | length) > 0 or $stamped.namespaceSelector != null) then $stamped
      elif ($ann | length) > 0 then {namespaces: $ann}
      else null end;
  def allows($r; $appns):
    $r == null
    or any(($r.namespaces // [])[]; . as $p | $appns | globmatch($p))
    or ($r.namespaceSelector != null and $nslabels[$appns] != null and lsmatch($r.namespaceSelector; $nslabels[$appns]));
  def describe($r):
    [(if (($r.namespaces // []) | length) > 0 then ($r.namespaces | join(", ")) else empty end),
     (if $r.namespaceSelector != null then "namespaces matching \($r.namespaceSelector | tojson)" else empty end)] | join(" or ");

  ($after.AuthenticateApplication) as $authn
# The group pattern 1.12 holds stored groups to: each * is any run of characters, matched anywhere
# in a group (pkg/auth/userinfo.go groupPatternExpr).
| ((if $helmRead then $vals.authentication.groupPattern else arg("authentication-group-pattern") end) // "kubevela:*") as $gpat
| ($gpat | gsub("\\*"; ".*")) as $gre
| ($gre | gorefuses) as $gbad
| (reduce items($secrets)[] as $s ({}; .[$s | nn] = $s)) as $sidxs
| (reduce (items($cms)[] | select(.metadata.name | startswith("config-template-"))) as $c ({}; .[$c | nn] = $c)) as $tmpls
| (reduce items($shosts)[] as $h ({}; .["\($h.namespace)/\($h.name)/\($h.key)"] = $h)) as $hostOf
# The template ConfigMaps config Secrets were made from, by the type label and the template's
# namespace annotation (vela-system when unset).
| ([items($secrets)[] | select((.metadata.labels["config.oam.dev/type"] // "") != "")
    | "\(.metadata.annotations["config.oam.dev/template-namespace"] // "vela-system")/config-template-\(.metadata.labels["config.oam.dev/type"])"]
   | unique) as $usedTmpls
| def shared_config($name):
    ($sidxs["vela-system/" + $name].metadata.labels["config.oam.dev/type"] // "") as $t
    | $t != "" and ($tmpls["vela-system/config-template-" + $t] != null);
  def shared_template($template): ($template | split("/") | last) as $t | $tmpls["vela-system/config-template-" + $t] != null;

# What the 1.12 Config controller refuses as an output (config_controller.go checkOutputs): a
# cluster-scoped kind, a kind the cluster does not serve, and an RBAC or KubeVela kind from a
# template outside vela-system. Scope and serving come from discovery, when it was read.
($apires[0] // {}) as $api
| ($api.items != null) as $apiRead
| (reduce ($api.items // [])[] as $r ({}; .["\($r.group)/\($r.kind)"] = $r.namespaced)) as $scopeOf
| def outputrefusal($av; $kind; $system):
    ($av | if contains("/") then split("/")[0] else "" end) as $g
    | if $apiRead and $scopeOf["\($g)/\($kind)"] == false and ($system | not) then "cluster-scoped, which only a template in vela-system may emit"
      elif $apiRead and $scopeOf["\($g)/\($kind)"] == false then null
      elif $apiRead and ($api.partial | not) and ($scopeOf["\($g)/\($kind)"] == null or (($api.versions // []) | index($av)) == null) then "not served by this cluster"
      elif ($system | not) and ($g == "rbac.authorization.k8s.io" or $g == "oam.dev" or ($g | endswith(".oam.dev"))) then "an \($g) kind, which only a template in vela-system may emit"
      else null end;
# The apiVersion and kind pairs written as literals in a template's outputs, in either order.
  def outputkinds:
    (.data.template // "") | ([match("\\boutputs\\s*:").offset] | first) as $at
    | if $at == null then [] else .[$at:]
      | [ (scan("\\bapiVersion\\s*:\\s*\"([^\"]+)\"[^{}]*?\\bkind\\s*:\\s*\"([A-Za-z0-9]+)\"") | {av: .[0], kind: .[1]}),
          (scan("\\bkind\\s*:\\s*\"([A-Za-z0-9]+)\"[^{}]*?\\bapiVersion\\s*:\\s*\"([^\"]+)\"") | {av: .[1], kind: .[0]}) ] | unique end;
# Legacy templates are system-scoped in vela-system and namespace-scoped elsewhere (LegacyTemplateScope).
# Besides the kinds, a template outside vela-system may not emit a service account token Secret (as
# its output or one of its outputs), and no template a ConfigMap named config-template-*
# (config_controller.go checkOutputs); both are read from the template's text.
  (reduce ($tmpls | to_entries[]) as $e ({};
    ($e.value.metadata.namespace == "vela-system") as $system | ($e.value.data.template // "") as $cue
    | [ ($e.value | outputkinds[] | . + {why: outputrefusal(.av; .kind; $system)} | select(.why != null)),
        ( select(($system | not) and ($cue | test("\"kubernetes\\.io/service-account-token\"")))
          | {kind: "Secret", av: "v1", why: "of type kubernetes.io/service-account-token, which only a template in vela-system may emit"} ),
        ( select($cue | test("\\bname\\s*:\\s*\"config-template-"))
          | {kind: "ConfigMap", av: "v1", why: "named config-template-*, which would be read as a config template, so no template may emit one"} ) ] as $r
    | if ($r | length) > 0 then .[$e.key] = $r else . end)) as $refusedTmpls
# The cluster-scoped kinds a system template emits: only a Config in vela-system may have them.
| (reduce ($tmpls | to_entries[] | select(.value.metadata.namespace == "vela-system")) as $e ({};
    [$e.value | outputkinds[] | (.av | if contains("/") then split("/")[0] else "" end) as $g
      | select($apiRead and $scopeOf["\($g)/\(.kind)"] == false) | .kind] as $k
    | if ($k | length) > 0 then .[$e.key] = $k else . end)) as $clusterTmpls
|
# On 1.12 already, the upgrade's findings describe changes that have happened: report only that.
(if $running != null and $running >= [1, 12, 0, 0] then
  [f("info"; "version"; "Deployment \(items($deploy)[0] | nn)";
     "vela-core is already on \(vlabel); this check is for the upgrade from 1.11, so there is nothing to check";
     "nothing to do here; run the check against a 1.11 cluster before it upgrades";
     guide("check-your-cluster-first"))]
else [
# 1. Trait conflicts.
  ( items($apps)[] as $a | $a.metadata.namespace as $appns
    | ($a.spec.components // [])[] as $c
    | [($c.traits // [])[] | resolve("t"; .type; $appns) | select(. != null)] as $defs
    | range(0; $defs | length) as $i | range($i + 1; $defs | length) as $j
    | select(conflicts($defs[$i]; $defs[$j]) or conflicts($defs[$j]; $defs[$i]))
    | fx("trait-conflicts"; "error"; "trait-conflicts"; "Application \($a | nn)";
        "component \($c.name): traits \($defs[$i].metadata.name) and \($defs[$j].metadata.name) conflict (conflictsWith), so every update is refused";
        "1.12 refuses the next spec change";
        "remove trait \($defs[$j].metadata.name) or \($defs[$i].metadata.name) from component \($c.name), or drop the rule from the TraitDefinition's spec.conflictsWith";
        guide("trait-conflicts")) ),

# 2. Helm values.
  ( if $helmRead then
      ($release[0][0].chart // "" | ltrimstr("vela-core-")) as $chart
      | f("info"; "helm-values"; "Release \($ns)/\($rel)";
          # The 1.12 chart refuses the gateway tag --reuse-values keeps (the previous chart's default, or a pin
          # older than v1.10.0 or a v1.10.0 prerelease) unless clientGroupIdentityPenetration is false.
          ($vals.multicluster.clusterGateway.image.tag // null
           | if . == null then true
             else (tostring | sub("@.*$"; "")) as $t
               | ($t | test("^v?[0-9]+\\.[0-9]+\\.[0-9]+(-[0-9A-Za-z.-]+)?$")) and (($t | semver) < [1, 10, 0, 1]) end) as $gwRefused
          | (if ($chart | test("^1\\.11\\.[01]$"))
                or ((($vals.multicluster.clusterGateway.clientGroupIdentityPenetration | tostring) != "false") and $gwRefused)
           then "chart \($chart): helm upgrade --reuse-values fails to render the 1.12 chart with these values"
           else "chart \($chart): helm upgrade --reuse-values keeps the \($chart) image values, so vela-core and cluster-gateway are not upgraded" end);
          "upgrade with your own values file (-f), or --reset-then-reuse-values (Helm 3.14 and later), never --reuse-values";
          guide("3-upgrade-the-chart")),
      ( $vals.image.tag // empty | select(startswith("v1.12") | not)
        | f("error"; "helm-values"; "Release \($ns)/\($rel)";
            "the values pin image.tag \(.), so the upgrade keeps that controller image";
            "remove image.tag from your values file, or set it to the 1.12 tag you are installing";
            guide("3-upgrade-the-chart")) ),
      ( ($vals.multicluster.clusterGateway.clientGroupIdentityPenetration | tostring) as $penetration
        | $vals.multicluster.clusterGateway.image.tag // empty
        | select((startswith("v1.10") and ($penetration == "false" or (startswith("v1.10.0-") | not))) | not)
        | f("error"; "helm-values"; "Release \($ns)/\($rel)";
            "the values pin multicluster.clusterGateway.image.tag \(.); 1.12 ships v1.10.0";
            "remove multicluster.clusterGateway.image.tag from your values file";
            guide("3-upgrade-the-chart")) )
    else
      f("info"; "helm-values"; "Release \($ns)/\($rel)";
        "the release values were not read (no helm), so the checks that use them assume the running gates and the 1.12 defaults";
        "install helm and run again, or check the values yourself: no image.tag pin, and the global policy, restriction and HTTP settings";
        guide("3-upgrade-the-chart"))
    end ),

# 3. CRDs.
  ( f("info"; "crds"; "CustomResourceDefinitions";
      "helm upgrade does not update the chart's crds/, and 1.12 adds the Config, ConfigTemplate and SourceDefinition CRDs";
      "before helm upgrade: helm pull kubevela/vela-core --version <1.12 version> --untar && kubectl apply --server-side --force-conflicts -f vela-core/crds/";
      guide("1-apply-the-v112-crds-server-side")),
    ( [items($crd)[0] // $crd[0] | .spec.versions[]? | select(.name == "v1beta1")
        | .schema.openAPIV3Schema.properties.status.properties.appliedApplicationPolicies] | first
      | select(. == null)
      | f("info"; "crds"; "CustomResourceDefinition applications.core.oam.dev";
          "the Application CRD is older than 1.11's (no status.appliedApplicationPolicies): an earlier upgrade skipped the CRDs";
          "apply the 1.12 CRDs as above before helm upgrade; it brings the 1.11 fields too";
          guide("1-apply-the-v112-crds-server-side")) ) ),

# 4. Credentials in other namespaces.
  ( items($apps)[] as $a | $a.metadata.namespace as $appns
    | ([($a.spec.policies // [])[] | select(.type == "topology") | .properties.namespace // empty | select(. != $appns)] | first) as $topons
    | ($a.spec.components // [])[] | select(.type == "helmchart") as $c | ($c.properties // {}) as $p
    | ( ($p.valuesFrom // [])[] | select((.namespace // "") != "" and .namespace != $appns)
        | fx("helm-sources"; "error"; "cross-namespace-credentials"; "Application \($a | nn)";
            "component \($c.name): valuesFrom \(.kind) \(.namespace)/\(.name) is outside the Application's namespace";
            "1.12 refuses it";
            "copy \(.kind) \(.name) into namespace \($appns) and drop valuesFrom[].namespace";
            guide("helm-components")) ),
      ( $p.chart.auth.secretRef? // empty | select((.namespace // "") != "" and .namespace != $appns)
        | fx("helm-sources"; "error"; "cross-namespace-credentials"; "Application \($a | nn)";
            "component \($c.name): chart.auth.secretRef \(.namespace)/\(.name) is outside the Application's namespace";
            "1.12 refuses it";
            "copy Secret \(.name) into namespace \($appns) and drop chart.auth.secretRef.namespace";
            guide("helm-components")) ),
      ( ($p.release.namespace // "") as $relns
        | ([($p.valuesFrom // [])[] | select((.namespace // "") == "") | "\(.kind) \(.name)"]
           + [($p.chart.auth.secretRef? // empty) | select((.namespace // "") == "") | "Secret \(.name)"]) as $unset
        | select(($unset | length) > 0)
        | ( select($relns != "" and $relns != $appns and ("helm-sources" | since(.) | not))
            | f("warn"; "cross-namespace-credentials"; "Application \($a | nn)";
                "component \($c.name): sources without a namespace (\($unset | join(", "))); \(vlabel) reads them from the release namespace \($relns), 1.12 only from \($appns)";
                "create \($unset | join(", ")) in namespace \($appns) before upgrading";
                guide("helm-components")) ),
          ( select($topons != null)
            | f("warn"; "cross-namespace-credentials"; "Application \($a | nn)";
                "component \($c.name): sources without a namespace (\($unset | join(", "))); under the topology namespace \($topons) 1.11 reads them from \($topons), 1.12 only from \($appns)";
                "create \($unset | join(", ")) in namespace \($appns) before upgrading";
                guide("helm-components")) ) ) ),
  ( items($apps)[] as $a | $a.metadata.namespace as $appns
    | $a | steps | select(steptype | IN("read-config", "list-config", "create-config", "delete-config")) as $s
    | ($s | steptype) as $st | ($s.properties // {}) as $p
    | ( select(($p.namespace // "") != "" and $p.namespace != $appns)
        | ({"read-config": "get", "list-config": "list", "create-config": "create", "delete-config": "delete"}[$st]) as $verb
        | select(($st == "read-config" and $p.namespace == "vela-system" and shared_config($p.name // "")) or
                 ($st == "list-config" and $p.namespace == "vela-system" and shared_template($p.template // "")) | not)
        | if $authn then
            f("warn"; "cross-namespace-credentials"; "Application \($a | nn)";
              "step \($s.name) (\($s.type)) reaches config \($p.namespace)/\($p.name // "*"); 1.12 allows it only if the Application's user may \($verb) configs there";
              "grant the Application's user \($verb) on configs.config.oam.dev in namespace \($p.namespace), or move the config to \($appns)";
              guide("config-templates-and-configs"))
          else
            fx("config-steps"; "error"; "cross-namespace-credentials"; "Application \($a | nn)";
              "step \($s.name) (\($s.type)) reaches config \($p.namespace)/\($p.name // "*") outside the Application's namespace";
              "1.12 refuses it";
              "move the config into namespace \($appns) and drop the step's namespace property (a shared config in vela-system made from a vela-system template stays readable)";
              guide("config-templates-and-configs"))
          end ),
      ( select($st == "create-config" and (($p.template // "") | contains("/")))
        | ($p.template | split("/")[0]) as $tns
        | select($tns != "vela-system" and $tns != ($p.namespace // $appns))
        | f("error"; "cross-namespace-credentials"; "Application \($a | nn)";
            "step \($s.name) (create-config) uses template \($p.template) from another namespace; 1.12 refuses a namespace-scoped template from elsewhere";
            "move template \($p.template | split("/")[1]) into vela-system or namespace \($appns), and name it there";
            guide("config-templates-and-configs")) ) ),
  ( items($sdefs)[] | select((.spec.schematic.cue.template // "") | test("tls_config"))
    | f("info"; "cross-namespace-credentials"; "WorkflowStepDefinition \(nn)";
        "its template sets tls_config: 1.12 reads that TLS Secret only from the namespace of the Application running the step";
        "check that each Application using step type \(.metadata.name) has the Secret in its own namespace";
        guide("workflow")) ),
  ( items($cdefs)[] | . as $d | (.spec.schematic.terraform // {}) as $tf
    | select($tf.type == "remote")
    | $tf.gitCredentialsSecretReference? // empty
    | select((.namespace // "") != "" and .namespace != $d.metadata.namespace)
    | fx("terraform-ssh"; "error"; "cross-namespace-credentials"; "ComponentDefinition \($d | nn)";
        "gitCredentialsSecretReference \(.namespace)/\(.name) is outside the definition's namespace, so the module's variables cannot be read";
        "1.12 refuses it";
        "copy Secret \(.name) into namespace \($d.metadata.namespace) and set gitCredentialsSecretReference.namespace to \($d.metadata.namespace)";
        guide("definitions-crates-and-addons")) ),

# 5. Workflow HTTP guard and limits.
  ( items($apps)[] as $a
    | $a | steps as $s
    | ( select($after.DisableWorkflowHTTP) | $s | stepurls | select(length > 0)
        | if $now.DisableWorkflowHTTP // false then
            f("warn"; "http-guard"; "Application \($a | nn)";
              "already refused: step \($s.name) (\($s.type)) makes a workflow HTTP request, and disableWorkflowHTTP is on";
              "turn featureGates.disableWorkflowHTTP off, or remove the step"; guide("workflow"))
          else
            f("error"; "http-guard"; "Application \($a | nn)";
              "step \($s.name) (\($s.type)) makes a workflow HTTP request; with featureGates.disableWorkflowHTTP on in the values 1.12 refuses every one";
              "turn featureGates.disableWorkflowHTTP off, or remove the step"; guide("workflow"))
          end ),
      ( $s | stepurls[] as $u
        | (if $u.url != null then {host: ($u.url | urlhost), from: ""}
           else ($hostOf["\($a.metadata.namespace)/\($u.secret.name)/\($u.secret.key // "")"] // {skipped: "not collected"})
             | if .host != null then {host: (.host | urlhost), from: " (from Secret \(.namespace)/\(.name))"}
               else {skipped: .skipped, secret: "\($a.metadata.namespace)/\($u.secret.name)"} end end) as $t
        | if $t.skipped != null then
            f("info"; "http-guard"; "Application \($a | nn)";
              "step \($s.name) (\($s.type)) takes its \($u.at) from Secret \($t.secret), which could not be read (\($t.skipped)), so its host was not checked";
              "check that the URL in Secret \($t.secret) is not a metadata, link-local, loopback or denied address";
              guide("workflow"))
          else
            hostdenied($t.host) as $hits | select(($hits | length) > 0)
            | ($hits | map(select(.after))) as $later | select(($later | length) > 0)
            | if any($hits[]; .now) then
                f("warn"; "http-guard"; "Application \($a | nn)";
                  "already refused on \(vlabel): step \($s.name) (\($s.type)) calls \($t.host) at \($u.at)\($t.from), \(([$hits[] | select(.now)] | first).why)";
                  "point \($u.at) at an address the controller may call, such as the Service's cluster DNS name";
                  guide("workflow"))
              else
                f("error"; "http-guard"; "Application \($a | nn)";
                  "step \($s.name) (\($s.type)) calls \($t.host) at \($u.at)\($t.from), \($later[0].why): the 1.12 HTTP guard refuses it";
                  "point \($u.at) at an address the controller may call, such as the Service's cluster DNS name";
                  guide("workflow"))
              end
          end ),
      ( $s | select(steptype | IN("request", "webhook", "notification")) | .properties.timeout? // empty
        | select(type == "string") as $t | ($t | duration) as $d
        | (if $d == null then "has timeout \"\($t)\", which is not a duration with a unit"
           elif $d <= 0 then "has timeout \"\($t)\", and a timeout must be greater than zero"
           elif $d > $maxAfter then "has timeout \"\($t)\", over the controller's maximum \($maxAfterStr)"
           else null end) as $why
        | select($why != null)
        | ($d == null or $d <= 0 or $d > $maxNow) as $failsNow
        | (if $d == null then "set timeout to a Go duration with a unit, such as \"\($t | if test("^[0-9]+$") then . + "s" else "30s" end)\""
           elif $d <= 0 then "set timeout to a positive duration up to \($maxAfterStr), or leave it out for 3s"
           else "lower timeout to \($maxAfterStr) or less, or raise workflow.http.maxTimeout in the chart values" end) as $fix
        | if $failsNow and ("http-timeout" | since(.)) then
            f("warn"; "http-guard"; "Application \($a | nn)";
              "already refused on \(vlabel) (since \(first_version["http-timeout"])): step \($s.name) (\($s.type)) \($why)"; $fix; guide("workflow"))
          else
            f("error"; "http-guard"; "Application \($a | nn)"; "step \($s.name) (\($s.type)) \($why); 1.12 refuses it"; $fix; guide("workflow"))
          end ) ),

# 6. vela-cli outside the namespaces it is allowed in.
  ( select($after.RestrictDefinitionNamespaces)
    | items($apps)[] as $a | $a.metadata.namespace as $appns
    | $a | steps | select(steptype == "vela-cli") as $s
    | resolve("s"; $s.type; $appns) // {metadata: {namespace: $sysns, name: "vela-cli"}}
    | restrictionsOf("WorkflowStepDefinition"; .) as $r
    | select(allows($r; $appns) | not)
    | f("error"; "vela-cli-namespace"; "Application \($a | nn)";
        "step \($s.name) uses vela-cli in namespace \($appns); 1.12 restricts vela-cli to \(describe($r)) and refuses the next spec change";
        "add \($appns) to definitionRestrictions.overrides.vela-cli.namespaces in your values file, and set the step's serviceAccountName to an account in \($appns) that may do what it runs";
        guide("workflow")) ),
  # Before 1.11.2 the step's Job ran in vela-system as vela-core's own service account by default.
  ( select("vela-cli-account" | since(.) | not)
    | items($apps)[] as $a
    | $a | steps | select((steptype == "vela-cli") and (.properties.serviceAccountName // "") == "") as $s
    | f("warn"; "vela-cli-namespace"; "Application \($a | nn)";
        "step \($s.name) names no serviceAccountName: on \(vlabel) its Job runs as vela-core's service account, from 1.11.2 as default in \($a.metadata.namespace)";
        "set serviceAccountName to an account in \($a.metadata.namespace) with the permissions the command needs (kubevela-vela-core, in vela-system only)";
        guide("workflow")) ),

# 7. Global policy defaults. Global policies run only with both gates on. Nothing is refused: the
# policy stops applying, or the annotation is ignored.
  ( select($after.EnableGlobalPolicies and $after.EnableApplicationScopedPolicies)
    | ( select($after.allowNamespaceGlobalPolicies | not)
        | items($pdefs)[] | select(.spec.global == true and .metadata.namespace != $sysns)
        | f("warn"; "global-policies"; "PolicyDefinition \(nn)";
            "a global policy outside \($sysns): with controllerArgs.allowNamespaceGlobalPolicies defaulting to false in 1.12 it stops applying";
            "set controllerArgs.allowNamespaceGlobalPolicies: true in your values file, or move the policy to \($sysns)";
            guide("3-upgrade-the-chart")) ),
      ( select($after.allowSkipGlobalPolicies | not)
        | items($apps)[] | select(.metadata.annotations["policy.oam.dev/skip-global"] == "true")
        | f("warn"; "global-policies"; "Application \(nn)";
            "has policy.oam.dev/skip-global: with controllerArgs.allowSkipGlobalPolicies defaulting to false in 1.12 the annotation is ignored and global policies apply";
            "set controllerArgs.allowSkipGlobalPolicies: true in your values file, or remove the annotation";
            guide("3-upgrade-the-chart")) ) ),

# 8. The resource trait sets only what it is given.
  ( items($apps)[] as $a
    | ($a.spec.components // [])[] as $c
    | (($c.traits // [])[] | select(.type | split("@")[0] == "resource")) as $t
    | ($t.properties // {} | with_entries(select(.value != ""))) as $p
    | select((($p.cpu != null) != ($p.memory != null)) and $p.requests == null and $p.limits == null)
    | (if $p.cpu != null then ["cpu", "memory"] else ["memory", "cpu"] end) as [$set, $other]
    | f("warn"; "resource-trait"; "Application \($a | nn)";
        "component \($c.name): the resource trait sets only \($set); 1.11 ignored a lone \($set) and set no requests or limits, 1.12 sets \($set) requests and limits, so the Pods restart with them";
        "check that \($set) \($p[$set]) is what the workload should get, and add \($other) if it needs one; remove the trait to keep the 1.11 result";
        guide("changes-to-built-in-definitions")) ),

# 9. Configs as resources.
  ( [items($secrets)[] | select(.metadata.labels["config.oam.dev/type"] != null)] as $configs
    | select(($configs | length) > 0)
    | ([$configs[].metadata.namespace] | unique) as $nss
    | f("warn"; "configs"; "Configs (\($configs | length) in \($nss | length) namespace\(if ($nss | length) == 1 then "" else "s" end))";
        "configs become Config resources; users who manage them need RBAC on configs and configtemplates, which edit and admin do not grant";
        "grant get, list, watch, create, update, patch, delete on configs.config.oam.dev and configtemplates.config.oam.dev to the users and service accounts that manage configs in \($nss | join(", "))";
        guide("config-templates-and-configs")) ),
  ( $tmpls[] | select(.metadata.namespace != "vela-system" and .metadata.labels["config.oam.dev/scope"] == "system")
    | (.metadata.name | ltrimstr("config-template-")) as $tn
    | f("warn"; "configs"; "ConfigMap \(nn)";
        "template \($tn) is labelled scope system outside vela-system; 1.12 ignores the label and treats it as namespace-scoped, so a new config in another namespace may use it only if its author can get the template (configs bound to it when it migrates keep working)";
        "apply the template in vela-system if every namespace should use it, or grant get on configtemplates.config.oam.dev \($tn) in namespace \(.metadata.namespace) to the users who create configs from it elsewhere";
        guide("config-templates-and-configs")) ),
  ( items($secrets)[] as $s
    | ($s.data["objects-reference"] // "" | if . == "" then [] else (@base64d | try fromjson catch []) end) as $refs
    # migrate.go outputInPlace: in the config's namespace, or recorded without one when the config is
    # in vela-system and the kind is not namespaced.
    | [$refs[]? | select((.namespace // "") != $s.metadata.namespace)
        | (.apiVersion // "" | if contains("/") then split("/")[0] else "" end) as $g
        | (if $apiRead then $scopeOf["\($g)/\(.kind)"] else null end) as $namespaced
        | if (.namespace // "") != "" then "\(.kind) \(.namespace)/\(.name)"
          elif $namespaced == true then "\(.kind) \(.name) (recorded without a namespace)"
          elif $s.metadata.namespace == "vela-system" then empty
          elif $namespaced == false then "\(.kind) \(.name) (cluster-scoped)"
          else "\(.kind) \(.name) (recorded without a namespace)" end] as $out
    | select(($out | length) > 0)
    | f("warn"; "configs"; "Secret \($s | nn)";
        "config outputs \($out | join(", ")) are not where 1.12 renders them: in the config's namespace, and a cluster-scoped one only for a config in vela-system; migration reports it as a conflict and leaves it a legacy config";
        "keep it as a legacy config, or recreate it in the namespace its outputs belong in (vela-system, from a template there, for a cluster-scoped one); recreating one whose output was recorded without a namespace writes that output into the config's namespace";
        guide("config-templates-and-configs")) ),
  # Nacos templates some config was made from; the stock nacos-config template alone changes nothing.
  ( $tmpls[] as $t | ($t.data.template // "") as $cue
    | select($cue | test("\\bnacos\\s*:"))
    | select(($usedTmpls | index($t | nn)) != null)
    | (($cue | capture("endpoint\\s*:\\s*\\{[^}]*\\bname\\s*:\\s*\"(?<n>[^\"]+)\"") // ($cue | capture("endpoint\\s*:\\s*name\\s*:\\s*\"(?<n>[^\"]+)\"")) // {n: null}).n) as $ep
    | (($cue | capture("endpoint\\s*:\\s*\\{[^}]*\\bnamespace\\s*:\\s*\"(?<n>[^\"]+)\"") // {n: "vela-system"}).n) as $epns
    | ( f("warn"; "configs"; "ConfigMap \($t | nn)";
          "template \($t.metadata.name | ltrimstr("config-template-")) publishes to Nacos; in 1.12 the controller publishes, not the CLI";
          "make sure vela-core's pods can reach the Nacos server named in endpoint config \($epns)/\($ep // "?")";
          guide("config-templates-and-configs")),
        ( select($ep != null) | $sidxs[$epns + "/" + $ep] // empty
          | select(.metadata.annotations["config.oam.dev/sensitive"] == "true" and .metadata.annotations["config.oam.dev/nacos-endpoint"] != "true")
          | f("warn"; "configs"; "Secret \(nn)";
              "a sensitive Nacos endpoint config without config.oam.dev/nacos-endpoint; 1.12 will not publish through it";
              "kubectl annotate secret -n \(.metadata.namespace) \(.metadata.name) config.oam.dev/nacos-endpoint=true";
              guide("config-templates-and-configs")) ),
        ( select($epns != "vela-system" and $epns != $t.metadata.namespace)
          | f("warn"; "configs"; "ConfigMap \($t | nn)";
              "the Nacos endpoint \($epns)/\($ep // "?") is outside vela-system and the template's namespace; 1.12 refuses it for a legacy template";
              "move the endpoint config to vela-system or \($t.metadata.namespace), or re-apply the template as a ConfigTemplate";
              guide("config-templates-and-configs")) ) ) ),
  ( $refusedTmpls | to_entries[]
    | f("warn"; "configs"; "ConfigMap \(.key)";
        "template \(.key | split("/")[1] | ltrimstr("config-template-")) outputs \(.value | map("\(.kind) (\(.av)), \(.why)") | join("; ")): 1.12 refuses such an output, so a Config, a migration or a create-config step from this template goes to Error, while configs made from it on 1.11 keep working until they migrate. This check reads the literal apiVersion and kind in its outputs: a kind it computes is not seen, and one under an if may never be written";
        "emit a namespaced kind the cluster serves (for a cluster-scoped kind, a namespaced object that stands for it); a template that emits RBAC or KubeVela kinds belongs in vela-system";
        guide("config-outputs")) ),
  ( items($secrets)[] as $s
    | ($s.data["objects-reference"] // "" | if . == "" then [] else (@base64d | try fromjson catch []) end) as $refs
    | (($s.metadata.annotations // {})["config.oam.dev/template-namespace"] // "vela-system") as $tns
    | [$refs[]? | select(.kind != null and .apiVersion != null)
        | ( outputrefusal(.apiVersion; .kind; $tns == "vela-system")
            // (if .kind == "ConfigMap" and (.apiVersion == "v1") and ((.name // "") | startswith("config-template-"))
                then "named config-template-*, which would be read as a config template, so no template may emit one" else null end) ) as $why
        | select($why != null)
        | "\(.kind) \(.namespace // "")/\(.name), \($why)"] as $bad
    | select(($bad | length) > 0)
    | f("warn"; "configs"; "Secret \($s | nn)";
        "config outputs \($bad | join("; ")): 1.12 refuses such an output, so migrating this config puts its Config in Error; it keeps working as a legacy config until then";
        "keep it as a legacy config, or recreate it from a template that emits a namespaced kind the cluster serves (RBAC and KubeVela kinds only from a template in vela-system)";
        guide("config-outputs")) ),
  ( items($apps)[] as $a
    | $a | steps | select(steptype == "create-config") as $s
    | ($s.properties.template // "") | select(. != "")
    | (if contains("/") then split("/") | "\(.[0])/config-template-\(.[1:] | join("/"))" else "vela-system/config-template-\(.)" end) as $key
    | $refusedTmpls[$key] // empty
    | f("error"; "configs"; "Application \($a | nn)";
        "step \($s.name) (create-config) uses template \($s.properties.template), whose outputs 1.12 refuses (\(map("\(.kind), \(.why)") | join("; "))): the step fails on its next run";
        "change the template's outputs (see the finding on ConfigMap \($key)), or remove the step";
        guide("config-outputs")) ),
  ( items($apps)[] as $a
    | $a | steps | select(steptype == "create-config") as $s
    | ($s.properties.template // "") | select(. != "" and (contains("/") | not))
    | $clusterTmpls["vela-system/config-template-\(.)"] // empty
    | ($s.properties.namespace // $a.metadata.namespace) as $cns
    | select($cns != "vela-system")
    | f("error"; "configs"; "Application \($a | nn)";
        "step \($s.name) (create-config) writes a Config in \($cns) from system template \($s.properties.template), which emits cluster-scoped \(unique | join(", ")): 1.12 renders a cluster-scoped output only for a Config in vela-system, so the Config goes to Error and the step fails on its next run";
        "set the step's namespace to vela-system, or use a template whose outputs are namespaced";
        guide("config-outputs")) ),
  # A binding to a template in another namespace is kept at migration only on evidence an Application
  # wrote it (a ResourceTracker records the Secret, Migrator.dispatchedSecrets), or on the
  # operator's word.
  ( select(($vals.configMigration.grandfatherUnverified == true and $vals.featureGates.autoMigrateLegacyConfigs == true) | not)
    | items($secrets)[] as $s | ($s.metadata.labels["config.oam.dev/type"] // "") as $type | select($type != "")
    | (($s.metadata.annotations // {})["config.oam.dev/template-namespace"] // "vela-system") as $tns
    | select($tns != "vela-system" and $tns != $s.metadata.namespace)
    | f("warn"; "configs"; "Secret \($s | nn)";
        "made from template \($type) in namespace \($tns): migration keeps that binding only when an Application's ResourceTracker records this Secret (a create-config step wrote it); one vela config create wrote is skipped, and from then on its author needs get on the ConfigTemplate";
        "check the binding, then migrate with vela config-template migrate --grandfather-unverified, or set configMigration.grandfatherUnverified: true with featureGates.autoMigrateLegacyConfigs; or grant get on configtemplates.config.oam.dev \($type) in namespace \($tns) to whoever writes this config";
        guide("config-migration-evidence")) ),
  ( items($secrets)[] as $s | ($s.metadata.labels["config.oam.dev/type"] // "") as $type | select($type != "")
    | ($s.metadata.annotations["config.oam.dev/template-namespace"] // "vela-system") as $tns
    | $tmpls[$tns + "/config-template-" + $type] // empty
    | select(.metadata.annotations["config.oam.dev/sensitive"] == "true" and $s.metadata.annotations["config.oam.dev/sensitive"] != "true")
    | f("warn"; "configs"; "Secret \($s | nn)";
        "made before template \($type) became sensitive; migrated, it is sensitive, and read-config and list-config can no longer read it";
        "read it some other way (mount its Secret) before migrating, or keep it as a legacy config";
        guide("config-templates-and-configs")) ),

# 10. Definition restrictions, from the definition's annotation and what the chart stamps on its
# builtins; one finding per Application.
  ( select($after.RestrictDefinitionNamespaces)
    | items($apps)[] as $a | $a.metadata.namespace as $appns
    | [ ( ($a.spec.components // [])[] | {kind: "ComponentDefinition", k: "c", type: .type},
          ((.traits // [])[] | {kind: "TraitDefinition", k: "t", type: .type}) ),
        ( ($a.spec.policies // [])[] | {kind: "PolicyDefinition", k: "p", type: .type},
          (select(.type == "override") | (.properties.components // [])[]
            | (select(.type != null) | {kind: "ComponentDefinition", k: "c", type: .type}),
              ((.traits // [])[] | {kind: "TraitDefinition", k: "t", type: .type})) ),
        ( $a | steps | select(steptype != "vela-cli") | {kind: "WorkflowStepDefinition", k: "s", type: .type} )
      | select(.type != null) | . as $u
      | resolve($u.k; $u.type; $appns) // empty
      | . as $d | restrictionsOf($u.kind; $d) as $r
      | select(allows($r; $appns) | not)
      | "\($u.kind) \($d.metadata.name) (\(describe($r)))" ] | unique as $uses
    | select(($uses | length) > 0)
    | f("warn"; "definition-restrictions"; "Application \($a | nn)";
        "uses \($uses | join(", ")), none allowing namespace \($appns); with RestrictDefinitionNamespaces on 1.12 refuses its next spec change";
        "allow \($appns) in each definition's definition.oam.dev/restrict-namespaces annotation or the chart's definitionRestrictions, or move the Application";
        guide("definitions-crates-and-addons")) ),

  ( [items($cdefs)[], items($tdefs)[], items($pdefs)[], items($sdefs)[]] | .[] | . as $d
    | [($d.metadata.annotations["definition.oam.dev/restrict-namespaces"] // "") | split(",")[] | trim
       | select(. != "" and (globvalid | not))] as $bad
    | select(($bad | length) > 0)
    | f("warn"; "definition-restrictions"; "\($d.kind) \($d | nn)";
        "definition.oam.dev/restrict-namespaces has \($bad | map(@json) | join(", ")), not a valid pattern: in 1.12 it allows no namespace, and the definition's next spec change is refused";
        "correct the pattern (path.Match syntax: *, ?, [a-z]) or remove it";
        guide("definitions-crates-and-addons")) ),

# 11. Webhooks with cert-manager or a supplied Secret.
  ( select($vals.admissionWebhooks.certManager.enabled == true or $vals.admissionWebhooks.patch.enabled == false)
    | f("info"; "cert-manager"; "Release \($ns)/\($rel)";
        "the webhooks render with failurePolicy Fail from the first install, so writes are refused until the caBundle is in place";
        "make sure cert-manager's CA injector (or your own caBundle) is ready; raise builtinDefinitions.job.rolloutTimeoutSeconds (300) if injection takes longer";
        guide("runtime-certificates")) ),

# 12. GitOps rendering.
  ( ( [items($argo)[] | select(
        ([.spec.source, (.spec.sources // [])[]] | map(select(. != null)) | any(.chart == "vela-core" or ((.path // "") | test("vela-core")))))] )
      + [items($deploy)[] | select(.metadata.labels["argocd.argoproj.io/instance"] != null or .metadata.annotations["argocd.argoproj.io/tracking-id"] != null)]
    | select(length > 0)
    | f("info"; "gitops"; "\(.[0].kind) \(.[0] | nn)";
        "Argo CD manages vela-core; rendered without cluster access, the webhook failurePolicy renders as Ignore and vela-core sets it at runtime, so Argo CD reports drift";
        "add ignoreDifferences on MutatingWebhookConfiguration and ValidatingWebhookConfiguration for jqPathExpressions .webhooks[].failurePolicy";
        guide("runtime-certificates")) ),

# 13. Images to mirror.
  ( ($vals.image.repository // "oamdev/vela-core") as $repo
    | f("info"; "images"; "Images";
        "1.12 pulls alpine/k8s:1.34.13 (definitions Job), oamdev/cluster-gateway:v1.10.0 and ghcr.io/osscontainertools/kaniko:v1.29.1 (build-push-image), beside \($repo) and oamdev/vela-cli at the 1.12 tag; oamdev/kube-webhook-certgen is no longer used";
        "on an air-gapped cluster, mirror these before upgrading and point builtinDefinitions.job.image.* and multicluster.clusterGateway.image.* at the mirror";
        guide("built-in-definitions")) ),

# 14. Custom step definitions: 1.12 compiles a step's template at admission and fails a step whose
# template does not compile, where 1.11 marked it Succeeded without running it.
  ( [items($sdefs)[] | . as $d | select(($d.metadata.namespace == $sysns and (($builtins.WorkflowStepDefinition | index($d.metadata.name)) != null)) | not) | nn] | sort
    | select(length > 0)
    | f("info"; "step-definitions"; "WorkflowStepDefinitions";
        "custom step definitions (\(join(", "))): 1.12 refuses one whose template does not compile at its next spec change, and fails its steps, which 1.11 marked Succeeded without running";
        "run vela def vet with the 1.12 CLI on each, fix any that do not compile, and re-run the workflows using them on a staging cluster";
        guide("2-check-applications-and-step-definitions-against-the-new-admission-rules")) ),

# 15. task components with probes: 1.11's task accepted livenessProbe and readinessProbe and left
# them out of the Job; 1.12 renders them into the Job's pod template, which a Job never lets change.
# A task resolving to a definition of the Application's namespace or to a pinned revision is not
# the builtin, so it keeps its template. Only a Job the component already has is refused; one the
# workflow has not created yet is created with the probes, so that is a warning, as is a component
# whose Job cannot be seen (the Jobs not read, or the Job on a managed cluster).
  ( items($apps)[] as $a | $a.metadata.namespace as $appns
    | ($a.spec.components // [])[] as $c
    | select(($c.type // "") | split("@")[0] == "task")
    | (resolve("c"; $c.type; $appns) // {metadata: {namespace: $sysns}}) as $d
    | select($d._revision == null and $d.metadata.namespace == $sysns)
    | [("livenessProbe", "readinessProbe") as $k | select(($c.properties // {})[$k] != null) | $k] as $probes
    | select(($probes | length) > 0)
    | (if ($probes | length) == 1 then "it" else "them" end) as $it
    | hasjob($a; $c) as $hasJob
    | "component \($c.name) (task) sets \($probes | join(" and ")), which 1.11 left out of the Job" as $what
    | if $hasJob then
        f("error"; "task-probes"; "Application \($a | nn)";
          "\($what); 1.12 adds \($it) to the existing Job's pod template, the API server refuses that (field is immutable) and the workflow fails";
          "remove \($probes | join(" and ")) from component \($c.name) before upgrading, as 1.11 never applied \($it); to keep \($it), delete the component's Job after the upgrade so 1.12 creates it again, which runs the task again";
          guide("changes-to-built-in-definitions"))
      else
        ($probes | join(" and ")) as $names
        | f("warn"; "task-probes"; "Application \($a | nn)";
          "\($what); \(if $jobsRead then "no Job of component \($c.name) exists on this cluster yet, so 1.12 creates one with \($names)" else "the Jobs were not read, so whether component \($c.name) has one is unknown" end); a Job that already exists, here or on a managed cluster, refuses the change (field is immutable) and the workflow fails";
          "check that the task runs with \($names); if component \($c.name) has a Job \(if $jobsRead then "on a managed cluster" else "already" end), remove \($names) before upgrading, or delete that Job after the upgrade so 1.12 creates it again, which runs the task again";
          guide("changes-to-built-in-definitions"))
      end ),

# 16. The affinity trait: 1.11's accepted nodeSelector, affinity, schedulerName, priorityClassName and
# topologySpreadConstraints and set none of them; 1.12 sets each on the Pods, which restart with them.
# A task's Job never lets its pod template change, so, as for task probes, a Job the component
# already has is an error, and a Job not created yet or not seen is a warning.
# Where the cluster lets it be seen, a new Pod that cannot start is an error: no node fits the
# nodeSelector and the required node terms, or the PriorityClass does not exist. The required node
# terms are the raw affinity's, or without it the wrapped nodeAffinity's, which 1.11 applied
# already. A scheduler cannot be seen, so a schedulerName other than default-scheduler stays a
# warning. An empty schedulerName or priorityClassName is the same as none.
  ( items($apps)[] as $a | $a.metadata.namespace as $appns
    | ($a.spec.components // [])[] as $c
    | ($c.traits // [])[] as $t
    | select(($t.type // "") | split("@")[0] == "affinity")
    | (resolve("t"; $t.type; $appns) // {metadata: {namespace: $sysns}}) as $d
    | select($d._revision == null and $d.metadata.namespace == $sysns)
    | ($t.properties // {} | with_entries(select(.value != ""))) as $p
    | [("nodeSelector", "affinity", "schedulerName", "priorityClassName", "topologySpreadConstraints") as $k
        | select($p[$k] != null) | $k] as $new
    | select(($new | length) > 0)
    | ($p.nodeSelector // {} | to_entries | map("\(.key)=\(.value)") | join(",")) as $sel
    | ($p.affinity.nodeAffinity.requiredDuringSchedulingIgnoredDuringExecution.nodeSelectorTerms? // null) as $rawTerms
    | (if $p.affinity != null then $rawTerms else ($p.nodeAffinity.required.nodeSelectorTerms? // null) end) as $terms
    | [items($nodes)[] | select(nodefits($p.nodeSelector // {}; $terms))] as $fit
    | ($sel != "" or $rawTerms != null) as $placed
    | ([(select($nodesRead and $placed and ($fit | length) == 0)
          | if $terms == null then "no node has the labels \($sel)"
            elif $sel == "" then "no node matches the required nodeAffinity terms"
            else "no node has the labels \($sel) and matches the required nodeAffinity terms" end
          | . + ", so the new Pods stay Pending"),
        (select($p.priorityClassName != null and $pcsRead
            and ([items($pcs)[] | select(.metadata.name == $p.priorityClassName)] | length) == 0)
          | "no PriorityClass \($p.priorityClassName) exists, so the new Pods are refused")]) as $stuck
    | ([(select($placed) | if $nodesRead then (select(($fit | length) > 0) | "\($fit | length) of \(items($nodes) | length) nodes fit its placement")
                           else "the nodes were not read, so whether any fits its placement is unknown" end),
        (select($p.priorityClassName != null and ($pcsRead | not)) | "the PriorityClasses were not read, so whether \($p.priorityClassName) exists is unknown"),
        (select(($p.schedulerName // "default-scheduler") != "default-scheduler") | "the new Pods stay Pending unless scheduler \($p.schedulerName) runs")]) as $notes
    | (if ($new | length) == 1 then "it" else "them" end) as $it
    | ($new | join(", ")) as $names
    | rendersjob($c; $appns) as $job
    | ($job and hasjob($a; $c)) as $hasJob
    | (if $job | not then
        "component \($c.name): the affinity trait sets \($names), which 1.11 ignored; 1.12 applies \($it) and the Pods restart"
      elif $hasJob then
        "component \($c.name) (task): the affinity trait sets \($names), which 1.11 ignored; 1.12 adds \($it) to the existing Job's pod template, the API server refuses that (field is immutable) and the workflow fails"
      else
        "component \($c.name) (task): the affinity trait sets \($names), which 1.11 ignored; \(if $jobsRead then "no Job of component \($c.name) exists on this cluster yet, so 1.12 creates one with \($names)" else "the Jobs were not read, so whether component \($c.name) has one is unknown" end); a Job that already exists, here or on a managed cluster, refuses the change (field is immutable) and the workflow fails"
      end) as $what
    | ([(select($placed) | "that the nodes the workload should run on fit \([(select($sel != "") | "nodeSelector \($sel)"), (select($terms != null) | "the required nodeAffinity terms")] | join(" and "))"),
        (select(($p.schedulerName // "default-scheduler") != "default-scheduler") | "that scheduler \($p.schedulerName) runs"),
        (select($p.priorityClassName != null and ($pcsRead | not)) | "that PriorityClass \($p.priorityClassName) exists"),
        (select($p.topologySpreadConstraints != null) | "that the spread constraints fit the nodes")] | join(", ")) as $checks
    | ([(select($p.priorityClassName != null and $pcsRead
             and ([items($pcs)[] | select(.metadata.name == $p.priorityClassName)] | length) == 0)
           | "create PriorityClass \($p.priorityClassName)"),
          (select($checks != "") | "check \($checks)")] | join(" and ")) as $todo
    | (if $todo == "" then "check that the new placement is what the workload should get" else $todo end) as $todo
    | f(if $hasJob or ($stuck | length) > 0 then "error" else "warn" end; "affinity-trait"; "Application \($a | nn)";
        ([$what] + $stuck + $notes | join("; "));
        (if $job | not then "\($todo), or remove \($names) to keep the 1.11 placement"
         elif $hasJob then "remove \($names) from the affinity trait before upgrading to keep the 1.11 placement; to keep \($it), \($todo), then delete the component's Job after the upgrade so 1.12 creates it again, which runs the task again"
         else "\($todo); if component \($c.name) has a Job \(if $jobsRead then "on a managed cluster" else "already" end), remove \($names) before upgrading, or delete that Job after the upgrade so 1.12 creates it again, which runs the task again" end);
        guide("changes-to-built-in-definitions")) ),

# 17. Builtin definitions edited in place. The 1.12 chart's hook Job applies every builtin with
# --force-conflicts, which overwrites spec.schematic whoever changed it. The chart's own managers are
# helm (charts before 1.11.2) and the hook's vela-core-builtin-definitions; an edit is another manager
# holding spec.schematic with a time from the chart's last write on (the edit takes the field from the
# chart's entry, which keeps its time). A definition with no chart entry was installed by another
# manager (vela install, Argo CD), so it is not counted as edited.
  ( (items($cdefs)[] | {kind: "ComponentDefinition", d: .}), (items($tdefs)[] | {kind: "TraitDefinition", d: .}),
    (items($pdefs)[] | {kind: "PolicyDefinition", d: .}), (items($sdefs)[] | {kind: "WorkflowStepDefinition", d: .})
    | .kind as $kind | .d as $d
    | select($d.metadata.namespace == $sysns and (($builtins[$kind] // []) | index($d.metadata.name)) != null)
    | [($d.metadata.managedFields // [])[] | select(.subresource == null)] as $mf
    | ([$mf[] | select(.manager | IN("helm", "vela-core-builtin-definitions")) | .time // ""] | max) as $chartAt
    | select($chartAt != null)
    | [$mf[] | select((.manager | IN("helm", "vela-core-builtin-definitions") | not)
        and .fieldsV1["f:spec"]["f:schematic"] != null and (.time // "") >= $chartAt) | .manager] | unique
    | select(length > 0)
    | f("warn"; "builtin-edits"; "\($kind) \($d | nn)";
        "builtin \($d.metadata.name) was changed in place by \(join(", ")) after the chart applied it; the 1.12 chart applies its builtins again on upgrade and the edit is lost without a warning";
        "copy the edited definition to a new name and point the Applications that need the edit at it, or carry it with extends, before upgrading";
        guide("5-do-not-edit-built-in-definitions-in-place")) ),

# 18. helmchart with release but no release.name: 1.11's definition leaves the name unset and the
# provider installs a release named release (the step still fails, on the output ConfigMap's name);
# 1.12 names it after the component, so a second copy installs beside the first.
  ( items($apps)[] as $a | $a.metadata.namespace as $appns
    | ($a.spec.components // [])[] as $c
    | select(($c.type // "") | split("@")[0] == "helmchart")
    | (resolve("c"; $c.type; $appns) // {metadata: {namespace: $sysns}}) as $d
    | select($d._revision == null and $d.metadata.namespace == $sysns)
    | ($c.properties.release? // null) as $r
    | select($r != null and (($r.name // "") == ""))
    | ($r.namespace // "" | if . == "" then $appns else . end) as $relns
    | f("error"; "helmchart-release"; "Application \($a | nn)";
        "component \($c.name) (helmchart) sets release without release.name: 1.11 installs a Helm release named release in namespace \($relns), 1.12 one named \($c.name), so two copies of the chart run";
        "set release.name: release on component \($c.name) to keep the 1.11 release, or after the upgrade remove the old one with helm uninstall release -n \($relns)";
        guide("helm-components")) ),

# 19. Chart objects changed outside Helm. Helm 4 upgrades server side, so a field the chart sets that
# another manager now holds is a conflict: the upgrade is refused, and --force-conflicts (or Helm 3's
# merge) puts the chart's value back. Fields vela-core sets at runtime (the webhooks' and the
# APIService's caBundle, the webhooks' failurePolicy) and the Deployment revision annotation are a
# stock install's, and status and scale writes are subresources, so none of those count.
  ( if $hobjs[0].error != null then
      f("info"; "chart-edits"; "Release \($ns)/\($rel)";
        "the release's objects were not read (\(if $helmRead then $hobjs[0].error else "no helm" end)), so fields changed on them outside Helm were not checked";
        "if you changed any of the chart's objects with kubectl, expect helm upgrade (Helm 4) to refuse it until you pass --force-conflicts, which puts the chart's values back";
        guide("3-upgrade-the-chart"))
    else
      (reduce items($hman)[] as $m ({}; .["\($m.kind)/\($m.metadata.namespace // "")/\($m.metadata.name)"] = $m)) as $midx
      | items($hobjs)[] as $o
      | ($midx["\($o.kind)/\($o.metadata.namespace // "")/\($o.metadata.name)"] // $midx["\($o.kind)//\($o.metadata.name)"]) as $m
      | select($m != null)
      | [ ($o.metadata.managedFields // [])[] | select(.subresource == null and .manager != "helm") as $e
          | $e.fieldsV1 | paths(type == "object" and length == 0) as $pth
          | select($pth[-1] != "." and (runtimefield($pth) | not) and ($m | chartsets($pth)))
          | "\($pth | fieldpath) (\($e.manager))" ] | unique
      | select(length > 0)
      | f("warn"; "chart-edits"; "\($o.kind) \(if ($o.metadata.namespace // "") != "" then "\($o.metadata.namespace)/" else "" end)\($o.metadata.name)";
          "fields the chart sets were changed outside Helm: \(join(", ")); helm upgrade with Helm 4 applies server side and refuses the upgrade over them, and with --force-conflicts (or with Helm 3) puts the chart's values back";
          "carry the change in your values file where the chart has a value for it, then upgrade with --force-conflicts on Helm 4; otherwise expect the change to be undone";
          guide("3-upgrade-the-chart"))
    end ),

# 20. Revision pins on a versioned definition: 1.12 reads <type>@vN, on a definition that sets
# spec.version, as its releases N.y.z, where 1.11 loaded the revision <type>-vN if one existed.
# An Application that auto-updates moves at the upgrade, and stops rendering there if no release
# matches; any other runs on its current revision until its next spec change.
  # Both settings are new in 1.12, so a 1.11 controller has neither: only the release values can set them.
  # Sources are not read: SourceDefinitions are new in 1.12, so a 1.11 Application cannot pin one.
  ( select(($vals.controllerArgs.legacyDefinitionRevisionPins // false) != true)
    | items($apps)[] as $a | $a.metadata.namespace as $appns
    | ($a.metadata.annotations // {}) as $ann
    | (if $ann["app.oam.dev/autoUpdate"] != null then $ann["app.oam.dev/autoUpdate"] == "true"
       else ($vals.controllerArgs.defaultAutoUpdate // false) == true
         and $ann["app.oam.dev/publishVersion"] == null end) as $auto
    | [ ( ($a.spec.components // [])[] | {k: "c", type: .type}, ((.traits // [])[] | {k: "t", type: .type}) ),
        ( ($a.spec.policies // [])[] | {k: "p", type: .type} ),
        ( $a | steps | {k: "s", type: .type} )
      | select((.type // "") | test("^[^@/]+@v[0-9]+$"))
      | . as $u | ($u.type | split("@")) as [$name, $pin]
      | ({"c": $cidx, "t": $tidx, "p": $pidx, "s": $sidx}[$u.k]) as $idx
      | ($idx[$appns + "/" + $name] // $idx[$sysns + "/" + $name]) as $live
      | select($live != null and ($live.spec.version // "") != "")
      | $live.metadata.namespace as $defns
      | ({"c": "Component", "t": "Trait", "p": "Policy", "s": "WorkflowStep"}[$u.k]) as $dtype
      | select(($revidx[$defns + "/" + $name + "-" + $pin].spec.definitionType // "") == $dtype)
      | ($pin | ltrimstr("v")) as $major
      | ([items($revs)[] | select(.metadata.namespace == $defns and .spec.definitionType == $dtype) | .metadata.name
          | select(startswith($name + "-v")) | ltrimstr($name + "-v")
          | select(test("^[0-9]+\\.[0-9]+\\.[0-9]+$") and (split(".")[0] == $major))]
         | sort_by(split(".") | map(tonumber)) | last) as $to
      | "\($u.type) (revision \($major) of \($name), which now sets spec.version; 1.12 \(if $to == null then "finds no \($major).y.z release and refuses it" else "loads release \($to)" end))" ] | unique as $uses
    | select(($uses | length) > 0)
    | any($uses[]; endswith("refuses it)")) as $refused
    | f(if $auto and $refused then "error" else "warn" end; "definition-revision-pins"; "Application \($a | nn)";
        "pins numbered revisions: \($uses | join(", ")); \(if $auto then (if $refused then "it auto-updates, so it stops rendering at the upgrade"
          else "it auto-updates, so it changes at the upgrade" end)
          elif $refused then "it runs on its current revision, and 1.12 refuses its next spec change"
          else "it changes at its next spec change" end)";
        "pin a release, \($uses | map(split(" ")[0] | split("@")[0] + "@v<version>") | unique | join(", ")), after releasing that revision's template as a version if no release has it; or set controllerArgs.legacyDefinitionRevisionPins: true while you migrate";
        guide("definition-version-pins")) ),
# 21-25. Definitions confined (pkg/oam/renderscope, pkg/cue/cuex WorkloadPackages). A definition's
# tier is where it is installed: the system definition namespace is the platform's, any other a
# tenant's. Templates are matched as text, with // line comments removed and calls looked for
# under every name the template imports the package as (import k "vela/kube" calls k.#Apply).
# The definitions scanned are the live ones and the DefinitionRevisions Applications pin with
# type@vN, when a pinned revision's template differs from the live one.
  ( def tmpl: .spec.schematic.cue.template // "" | gsub("(?<a>^|\\s)//[^\\n]*"; "\(.a)");
    def defs($l; $kind): [items($l)[] | {kind: $kind, d: .}];
    # The names a template imports $path as: its last element unless an alias is given.
    def aliases($path): ($path | split("/") | last) as $default
      | [$default, (scan("(?:([A-Za-z_$][A-Za-z0-9_$]*)\\s+)?\"" + $path + "\"") | .[0]
          | select(. != null and . != "import"))] | unique;
    # The calls of functions $fns (a regex alternation) of package $path in a template.
    def calls($path; $fns): . as $t
      | (aliases($path) | map(gsub("\\$"; "\\$")) | join("|")) as $names
      | [$t | scan("(?<![A-Za-z0-9_$])(?:" + $names + ")\\.#(?:" + $fns + ")\\b")];
    # Application-scoped policies are documented to read the cluster: in the system namespace they
    # keep unconfined reads and guarded http, elsewhere confined reads with no flag.
    def appscoped: .kind == "PolicyDefinition" and (.d.spec.scope // "") == "Application";
    def platformpolicy: appscoped and .d.metadata.namespace == $sysns;
    def defname: "\(.kind) \(.d | nn)\(if .d._revision then " revision \(.d._revision)" else "" end)";
    (defs($cdefs; "ComponentDefinition") + defs($tdefs; "TraitDefinition") + defs($pdefs; "PolicyDefinition")) as $live
    | (defs($sdefs; "WorkflowStepDefinition")) as $livesteps
    | [ items($apps)[] as $a | $a.metadata.namespace as $appns
        | ( ( ($a.spec.components // [])[] | {kind: "ComponentDefinition", k: "c", type: .type},
              ((.traits // [])[] | {kind: "TraitDefinition", k: "t", type: .type}) ),
            ( ($a.spec.policies // [])[] | {kind: "PolicyDefinition", k: "p", type: .type},
              (select(.type == "override") | (.properties.components // [])[]
                | (select(.type != null) | {kind: "ComponentDefinition", k: "c", type: .type}),
                  ((.traits // [])[] | {kind: "TraitDefinition", k: "t", type: .type})) ),
            ( $a | steps | {kind: "WorkflowStepDefinition", k: "s", type: .type} ) )
        | select((.type // "") | contains("@")) | . as $u
        | resolve($u.k; $u.type; $appns) // empty | select(._revision != null)
        | (($revidx[$appns + "/" + ._revision] // $revidx[$sysns + "/" + ._revision]).metadata.namespace) as $rns
        | {kind: $u.kind, d: (.metadata.namespace //= $rns)} ]
      | unique_by([.kind, (.d | nn), .d._revision])
      | map(. as $r | select(any(($live + $livesteps)[]; .kind == $r.kind and (.d | nn) == ($r.d | nn)
          and (.d | tmpl) == ($r.d | tmpl)) | not)) as $pinned
    | ($live + ($pinned | map(select(.kind != "WorkflowStepDefinition")))) as $wdefs
    | ($livesteps + ($pinned | map(select(.kind == "WorkflowStepDefinition")))) as $stepdefs

# 21. Component, trait and policy templates that write or reach the network: refused, no flag.
    | ( $wdefs[] | (platformpolicy) as $pp | defname as $o | .d as $d | ($d | tmpl) as $t
        | [ ($t | scan(if $pp then "\"vela/(?:config|registry)\"" else "\"vela/(?:http|config|registry)\"" end)),
            ($t | calls("vela/kube"; "Apply|Patch")[]) ] | unique
        | select(length > 0)
        | f("error"; "workload-writes"; $o;
            "the template uses \(join(", ")): 1.12 component, trait and policy templates may not write to the cluster or reach the network, so every render of it fails and the definition is refused at its next change";
            "move writes into a WorkflowStepDefinition and fetch remote data with a SourceDefinition; no flag keeps this";
            guide("definition-providers")) ),

# 22. Templates that read the cluster or a Config: refused unless legacy.workloadReadProviders.
    ( $wdefs[] | select(appscoped | not) | defname as $o | .d as $d | ($d | tmpl) as $t
      | [ ($t | calls("vela/kube"; "Get|List")[]), ($t | calls("vela/velaconfig"; "Read")[]) ] | unique
      | select(length > 0)
      | if legacyset("workloadReadProviders") then
          f("info"; "workload-reads"; $o;
            "the template calls \(join(", ")); legacy.workloadReadProviders keeps that working for now, and reports each use";
            "move the read into a SourceDefinition before the flag is removed in a later release";
            guide("definition-providers"))
        else
          f("error"; "workload-reads"; $o;
            "the template calls \(join(", ")): 1.12 refuses those calls in component, trait and default-scope policy templates, so every render of it fails";
            "set legacy.workloadReadProviders: audit in your values file to keep it while you move the read into a SourceDefinition";
            guide("definition-providers"))
        end ),

# 23. Definitions installed outside the system namespace: what they render, and what their steps
# write, stays in the Application's namespace unless the target namespace grants write access.
    ( ($wdefs + $stepdefs) | map(select(.d.metadata.namespace != $sysns)) | select(length > 0)
      | (map(defname) | unique) as $names
      | (if legacyset("clusterScopedWrites") then
           "legacy.clusterScopedWrites keeps their cluster-scoped writes working for now, and reports each use"
         else
           "a cluster-scoped object they render or write is refused unless the Application's Namespace lists its kind in app.oam.dev/allowed-cluster-scoped-types, or legacy.clusterScopedWrites is set"
         end) as $cs
      | if legacyset("crossNamespaceWrites") then
          f("info"; "tenant-definitions"; "Definitions outside \($sysns)";
            "\($names | join(", ")): legacy.crossNamespaceWrites keeps their writes to other namespaces and other clusters working for now, and reports each use; \($cs)";
            "grant what they need with definition.oam.dev/writable-from on the target namespaces before the flags are removed";
            guide("definition-confinement"))
        else
          f("warn"; "tenant-definitions"; "Definitions outside \($sysns)";
            "\($names | join(", ")): in 1.12 an object they render, or a step of theirs writes, must be in the Application's namespace (or the namespace the topology places it in), never another cluster or another namespace without a grant; \($cs)";
            "if one writes elsewhere, annotate the target Namespace with definition.oam.dev/writable-from: <application namespace>, or set legacy.crossNamespaceWrites: audit (and legacy.clusterScopedWrites: audit for cluster-scoped objects) while you move it";
            guide("definition-confinement"))
        end ),

# 24. Reads from definitions of any tier: the Application's namespace, or a namespace that grants it.
# The chart's own definitions are left out: the 1.12 chart replaces them (an edit in place is
# check 17's), and the steps among them that read elsewhere are judged per Application below.
    ( ($wdefs + $stepdefs)[] | select(platformpolicy | not)
      | select(. as $e | ($e.d.metadata.namespace == $sysns and $e.d._revision == null
          and (($builtins[$e.kind] // []) | index($e.d.metadata.name)) != null) | not)
      | defname as $o | .d as $d | ($d | tmpl) as $t
      | [ ($t | calls("vela/kube"; "Get|List|Read")[]), ($t | calls("vela/op"; "Get|List|Read")[]) ] | unique
      | select(length > 0)
      | (if legacyset("clusterScopedReads") then
           "legacy.clusterScopedReads keeps its reads of cluster-scoped objects working for now, and reports each use"
         else
           "a read of a cluster-scoped object is refused unless legacy.clusterScopedReads is set"
         end) as $cs
      | if legacyset("crossNamespaceReads") then
          f("info"; "cross-namespace-reads"; $o;
            "the template calls \(join(", ")); legacy.crossNamespaceReads keeps its reads in other namespaces working for now, and reports each use; \($cs)";
            "grant what it needs with definition.oam.dev/readable-from on the namespaces it reads before the flags are removed";
            guide("definition-confinement"))
        else
          f("warn"; "cross-namespace-reads"; $o;
            "the template calls \(join(", ")): in 1.12 a read must be in the Application's namespace, or in a namespace whose definition.oam.dev/readable-from annotation lists it; Secrets are never readable across namespaces, and lists across every namespace are refused; \($cs)";
            "for a read in another namespace, annotate that Namespace with definition.oam.dev/readable-from: <application namespace>, or set legacy.crossNamespaceReads: audit (and legacy.clusterScopedReads: audit for cluster-scoped objects) while you move it";
            guide("definition-confinement"))
        end ),
# A read-object or depends-on-app step on the hub is allowed in the Application's namespace and in one whose
# Namespace grants it read access (definition.oam.dev/readable-from listing it or *, the kind not
# in definition.oam.dev/readable-except); a Secret needs a grant on the Secret itself, which is not
# read here, so a Secret in another namespace is always reported. On another cluster it is allowed
# in the namespaces the Application's topology policies place it into there.
    ( select(legacyset("crossNamespaceReads") | not)
      | byname(items($nss) | map(.metadata.namespace = "")) as $nsidx
      | def nsreads($ns; $appns; $gk):
          ($nsidx["/" + $ns].metadata.annotations // {}) as $ann
          | ([($ann["definition.oam.dev/readable-from"] // "") | split(",")[] | trim] | (index($appns) != null or index("*") != null))
            and ([($ann["definition.oam.dev/readable-except"] // "") | split(",")[] | trim | select(. != "") | split(".")
                  | {kind: (.[0] | ascii_downcase), group: (if length > 2 then (.[2:] | join(".")) else "" end | ascii_downcase)}
                  | if .group == "core" then .group = "" else . end] | index($gk) == null);
        items($apps)[] as $a | $a.metadata.namespace as $appns
      | [($a.spec.policies // [])[] | select(.type == "topology") | .properties // {}
          | (.namespace // $appns) as $tns | (.clusters // [])[] | {cluster: ., namespace: $tns}] as $placed
      | ($a | appsteps(byname(items($wfs)); $sysns)) as $st
      | ($st | steptype) as $stype
      | select($stype == "read-object" or $stype == "depends-on-app")
      | ($st.properties // {}
         | if $stype == "depends-on-app" then {kind: "Application", apiVersion: "core.oam.dev/v1beta1", name, namespace} else . end) as $p
      | ($p.namespace // $appns) as $rns
      | (($p.cluster // "") | . != "" and . != "local") as $remote
      | ({kind: ($p.kind // "Application" | ascii_downcase),
          group: ($p.apiVersion // "core.oam.dev/v1beta1" | if test("/") then split("/")[0] else "" end | ascii_downcase)}) as $gk
      | select(if $remote then ($placed | index({cluster: $p.cluster, namespace: $rns})) == null
               else $rns != $appns and ($gk == {kind: "secret", group: ""} or (nsreads($rns; $appns; $gk) | not)) end)
      | f("warn"; "cross-namespace-reads"; "Application \($a | nn)";
          if $remote then
            "step \($st.name) (\($stype)) reads namespace \($rns) on cluster \($p.cluster): 1.12 refuses a read on another cluster outside the namespaces the Application's topology places it into there"
          elif $gk == {kind: "secret", group: ""} then
            "step \($st.name) (\($stype)) reads Secret \($rns)/\($p.name // ""): 1.12 reads a Secret in another namespace only when the Secret itself lists \($appns) in definition.oam.dev/readable-from, which this check cannot see"
          else
            "step \($st.name) (\($stype)) reads namespace \($rns): 1.12 refuses a read outside the Application's namespace without a grant"
          end;
          if $remote then
            "read in a namespace the Application's topology policy places it into on cluster \($p.cluster), or set legacy.crossNamespaceReads: audit while you move it"
          elif $gk == {kind: "secret", group: ""} then
            "annotate the Secret with definition.oam.dev/readable-from: \($appns) if it is not already, or set legacy.crossNamespaceReads: audit while you move it"
          else
            "annotate Namespace \($rns) with definition.oam.dev/readable-from: \($appns), or set legacy.crossNamespaceReads: audit while you move it"
          end;
          guide("definition-confinement")) ),

# 25. --allow-cross-namespace-resource=false now applies to helm releases and their objects.
    ( select(arg("allow-cross-namespace-resource") == "false")
      | items($apps)[] as $a | $a.metadata.namespace as $appns
      | ($a.spec.components // [])[] as $c
      | select(($c.type // "") | split("@")[0] == "helmchart")
      | ($c.properties.release.namespace? // "") as $relns
      | select($relns != "" and $relns != $appns)
      | f("error"; "helm-cross-namespace"; "Application \($a | nn)";
          "component \($c.name) installs its Helm release in namespace \($relns); with --allow-cross-namespace-resource=false, a release, or a chart object, outside the Application's namespace is refused (releases before the Helm provider fixes were not checked)";
          "install the release in \($appns), or run vela-core with --allow-cross-namespace-resource=true";
          guide("helm-components")) )
  ),

# 26. CueX Packages go into CUE compilers every tenant shares. 1.12 loads them only from the system
# definition namespace (legacy.namespacedPackages, --legacy-namespaced-packages, set to audit or on
# keeps loading the others for now), and, whatever the setting, none whose name is a built-in
# provider's or whose import path is under vela/: either would change what other templates resolve
# to. The release's value wins; a 1.11 controller has no such flag, so its args only matter when
# vela-core is started by hand.
  ( (if (($vals.legacy // {}) | has("namespacedPackages")) then $vals.legacy.namespacedPackages
      else (arg("legacy-namespaced-packages") // "off") end
     | tostring | ascii_downcase | if . == "true" then "on" elif . == "false" then "off" else . end) as $legacyPkgs
    | ["addon", "base64", "builtin", "config", "crate", "cue", "email", "helm", "http", "kube", "metrics",
       "multicluster", "oam", "op", "ql", "query", "registry", "terraform", "time", "util", "velaconfig"] as $builtins
    # The order the controller registers Packages in: the system namespace's first, then by
    # namespace/name. A later Package with an earlier one's name or path is not loaded.
    | (items($pkgs) | sort_by([(.metadata.namespace != $sysns), "\(.metadata.namespace)/\(.metadata.name)"])) as $ordered
    | items($pkgs)[] as $p
    | ( ( select($p.metadata.namespace != $sysns)
          | if $legacyPkgs == "off" then
              f("error"; "packages"; "Package \($p | nn)";
                "1.12 loads CueX Packages only from \($sysns); this one is ignored, so definitions importing \($p.spec.path // "its path") fail to render";
                "move the Package to \($sysns) after reviewing it (it runs inside the controller for every tenant), or set legacy.namespacedPackages: audit in your values file (--legacy-namespaced-packages) to keep loading it while you do";
                guide("packages"))
            else
              f("warn"; "packages"; "Package \($p | nn)";
                "loaded only because legacy.namespacedPackages is \($legacyPkgs); the setting is temporary";
                "move the Package to \($sysns), then set it back to off";
                guide("packages"))
            end ),
        ( select(($p.spec.path // "") | startswith("vela/"))
          | f("error"; "packages"; "Package \($p | nn)";
              "import path \($p.spec.path) is under vela/, which is reserved for built-in packages; 1.12 does not load it";
              "give the Package a path outside vela/ and update the definitions that import it";
              guide("packages")) ),
        ( select($p.metadata.name as $n | $builtins | index($n))
          | f("error"; "packages"; "Package \($p | nn)";
              "its name is a built-in provider's (\($p.metadata.name)), so it would replace that provider; 1.12 does not load it";
              "rename the Package and update the definitions that call its provider";
              guide("packages")) ),
        ( ($ordered | map(nn) | index($p | nn)) as $i
          | [ $ordered[:$i][] | select(.metadata.name == $p.metadata.name
                or ((.spec.path // "") != "" and .spec.path == $p.spec.path)) ] as $before
          | select($before | length > 0)
          | f("error"; "packages"; "Package \($p | nn)";
              "its name or import path is also Package \($before[0] | nn)'s, which the controller loads first, so 1.12 does not load this one";
              "give the Package a name and import path of its own, and update the definitions that use it";
              guide("packages")) ) ) ),

# 27. Applications outside the system namespace: never into it, and cluster-scoped objects only for
# kinds their Namespace allows. Judged from what each Application's ResourceTrackers record.
    ( def gkof: (.apiVersion // "" | if test("/") then split("/")[0] else "" end) as $g
          | {group: ($g | ascii_downcase), kind: ((.kind // "") | ascii_downcase)};
      def describe: (.apiVersion // "" | if test("/") then "." + split("/")[0] else "" end) as $g
          | "\(.kind)\($g)";
      def where: if (.cluster // "local") == "local" or (.cluster // "") == "" then "" else " on cluster \(.cluster)" end;
      def allowed($ns): (byname(items($nss) | map(.metadata.namespace = "")) as $n
          | ($n["/" + $ns].metadata.annotations["app.oam.dev/allowed-cluster-scoped-types"] // "")
          | split(",") | map(trim | select(. != "") | split(".")
              | {kind: (.[0] | ascii_downcase), group: (if length > 2 then (.[2:] | join(".")) else "" end | ascii_downcase)}
              | if .group == "core" then .group = "" else . end));
      items($rts)
      | map(select((.metadata.labels["app.oam.dev/namespace"] // "") as $o | $o != "" and $o != $sysns))
      | group_by([.metadata.labels["app.oam.dev/namespace"], .metadata.labels["app.oam.dev/name"]])[]
      | (.[0].metadata.labels | "\(.["app.oam.dev/namespace"])/\(.["app.oam.dev/name"])") as $app
      | (.[0].metadata.labels["app.oam.dev/namespace"]) as $appns
      | [.[].spec.managedResources[]? | select(.deleted != true)] as $objs
      | ( [.[] | select(.undecoded != null)] as $un
          | select($un | length > 0)
          | (any($un[]; .undecoded | test("zstd is not installed"))) as $nozstd
          | f("warn"; "resourcetrackers-unread"; "Application \($app)";
              "\($un | map("ResourceTracker \(.metadata.name): \(.undecoded)") | join("; ")); system-namespace-writes and cluster-scoped-writes did not see the objects \(if ($un | length) > 1 then "these trackers record" else "it records" end), so their result for this Application is incomplete, not clean";
              if $nozstd then "install zstd (the chart compresses trackers with it by default, featureGates.zstdResourceTracker) and run the check again"
              else "look at the tracker with kubectl get resourcetracker <name> -o yaml, and run the check again once it reads" end;
              guide("system-namespace")) ),
        ( ($objs | map(select((.namespace // "") == $sysns)) | unique_by([.cluster, .kind, .name])) as $insys
          | select($insys | length > 0)
          | ($insys | map("\(describe) \(.namespace)/\(.name)\(where)") | .[:5] | join(", ")
              + (if ($insys | length) > 5 then " and \(($insys | length) - 5) more" else "" end)) as $list
          | if legacyset("crossNamespaceWrites") then
              f("info"; "system-namespace-writes"; "Application \($app)";
                "it wrote \($list); legacy.crossNamespaceWrites keeps that working for now, and reports each write";
                "move these objects out of \($sysns), or the Application into \($sysns), before the setting is removed";
                guide("system-namespace"))
            else
              f("error"; "system-namespace-writes"; "Application \($app)";
                "it wrote \($list); in 1.12 an Application outside \($sysns) never writes into it, whatever definition renders the object or policy places it";
                "move these objects out of \($sysns), or the Application into \($sysns), or set legacy.crossNamespaceWrites: audit while you move them";
                guide("system-namespace"))
            end ),
        ( allowed($appns) as $ok
          | ($objs | map(select((.namespace // "") == "" and (gkof as $k | $ok | index($k) | not)))
              | unique_by([.cluster, .kind, .name])) as $cs
          | select($cs | length > 0)
          | ($cs | map("\(describe) \(.name)\(where)") | .[:5] | join(", ")
              + (if ($cs | length) > 5 then " and \(($cs | length) - 5) more" else "" end)) as $list
          | ($cs | map(describe) | unique | join(", ")) as $kinds
          | if legacyset("clusterScopedWrites") then
              f("info"; "cluster-scoped-writes"; "Application \($app)";
                "it wrote cluster-scoped \($list); legacy.clusterScopedWrites keeps that working for now, and reports each write";
                "allow the kinds it needs with the app.oam.dev/allowed-cluster-scoped-types annotation on Namespace \($appns), before the setting is removed";
                guide("cluster-scoped-writes"))
            else
              f("error"; "cluster-scoped-writes"; "Application \($app)";
                "it wrote cluster-scoped \($list); in 1.12 an Application outside \($sysns) writes a cluster-scoped kind only when its Namespace allows it";
                "annotate Namespace \($appns) with app.oam.dev/allowed-cluster-scoped-types listing the kinds it needs (\($kinds), as Kind.version.group), or set legacy.clusterScopedWrites: audit while you decide";
                guide("cluster-scoped-writes"))
            end ) ),

# 28. Helm releases of helmchart components outside the system namespace. The Helm provider checks
# every object a release creates (manifest and hooks) against the Application's Namespace grant
# when it installs or upgrades the release (pkg/cue/cuex/providers/helm/release_admission.go,
# pkg/scopeconfine): a release that holds a cluster-scoped kind the Namespace does not allow keeps
# running after the upgrade, and its next values or chart change fails the workflow. A failed
# workflow does not retry by itself once the kind is allowed. Cluster-scoped kinds are those the
# cluster serves cluster-scoped, or the built-in ones when that list could not be read.
    ( def allowed($ns): (byname(items($nss) | map(.metadata.namespace = "")) as $n
          | ($n["/" + $ns].metadata.annotations["app.oam.dev/allowed-cluster-scoped-types"] // "")
          | split(",") | map(trim | select(. != "") | split(".")
              | {kind: (.[0] | ascii_downcase), group: (if length > 2 then (.[2:] | join(".")) else "" end | ascii_downcase)}
              | if .group == "core" then .group = "" else . end));
      def grp: (.apiVersion // "") | if test("/") then split("/")[0] else "" end;
      (items($cskinds) | if length > 0 then . else
        [["", "Namespace"], ["", "Node"], ["", "PersistentVolume"], ["", "ComponentStatus"],
         ["rbac.authorization.k8s.io", "ClusterRole"], ["rbac.authorization.k8s.io", "ClusterRoleBinding"],
         ["apiextensions.k8s.io", "CustomResourceDefinition"], ["apiregistration.k8s.io", "APIService"],
         ["admissionregistration.k8s.io", "MutatingWebhookConfiguration"], ["admissionregistration.k8s.io", "ValidatingWebhookConfiguration"],
         ["admissionregistration.k8s.io", "ValidatingAdmissionPolicy"], ["admissionregistration.k8s.io", "ValidatingAdmissionPolicyBinding"],
         ["admissionregistration.k8s.io", "MutatingAdmissionPolicy"], ["admissionregistration.k8s.io", "MutatingAdmissionPolicyBinding"],
         ["storage.k8s.io", "StorageClass"], ["storage.k8s.io", "CSIDriver"], ["storage.k8s.io", "CSINode"],
         ["storage.k8s.io", "VolumeAttachment"], ["storage.k8s.io", "VolumeAttributesClass"], ["scheduling.k8s.io", "PriorityClass"],
         ["node.k8s.io", "RuntimeClass"], ["networking.k8s.io", "IngressClass"], ["networking.k8s.io", "IPAddress"],
         ["networking.k8s.io", "ServiceCIDR"], ["certificates.k8s.io", "CertificateSigningRequest"],
         ["flowcontrol.apiserver.k8s.io", "FlowSchema"], ["flowcontrol.apiserver.k8s.io", "PriorityLevelConfiguration"],
         ["resource.k8s.io", "DeviceClass"]] | map({group: .[0], kind: .[1]}) end
       | map({group: (.group | ascii_downcase), kind: (.kind | ascii_downcase)})) as $clusterkinds
      | byname(items($hrels) | map({metadata: {namespace, name}} + .)) as $relidx
      | items($apps)[] as $a | $a.metadata.namespace as $appns
      | select($appns != $sysns)
      | ($a.spec.components // [])[] as $c
      | select(($c.type // "") | split("@")[0] == "helmchart")
      | ($c.properties.release.namespace? // $appns) as $relns
      | ($c.properties.release.name? // $c.name) as $relname
      | $relidx[$relns + "/" + $relname] as $rel
      | select($rel != null)
      | if $rel.error then
          f("warn"; "helm-cluster-scoped"; "Application \($a | nn)";
            "the record of Helm release \($relns)/\($relname) (component \($c.name)) could not be read: \($rel.error); whether its chart holds cluster-scoped objects was not checked, so this check is incomplete for it";
            "run the check with permission to read Secrets in \($relns), or look at helm get manifest \($relname) -n \($relns) and helm get hooks \($relname) -n \($relns) for cluster-scoped kinds";
            guide("helm-components"))
        else
          allowed($appns) as $ok
          | ($rel.objects // [] | map(select({group: (grp | ascii_downcase), kind: (.kind | ascii_downcase)} as $k
              | ($clusterkinds | index([$k])) != null and ($ok | index([$k])) == null))
            | unique_by([.apiVersion, .kind, .name])) as $cs
          | select($cs | length > 0)
          | ($cs | map("\(.kind)\(grp | if . == "" then "" else "." + . end) \(.name)") | .[:5] | join(", ")
              + (if ($cs | length) > 5 then " and \(($cs | length) - 5) more" else "" end)) as $list
          | ($cs | map("\(.kind).\(.apiVersion | split("/") | last)\(grp | if . == "" then "" else "." + . end)") | unique | join(", ")) as $kinds
          | "a workflow that already failed on this does not retry by itself after the grant: run vela workflow restart \($a.metadata.name) -n \($appns)" as $restart
          | if legacyset("clusterScopedWrites") then
              f("info"; "helm-cluster-scoped"; "Application \($a | nn)";
                "component \($c.name): Helm release \($relns)/\($relname) holds cluster-scoped \($list); legacy.clusterScopedWrites keeps installing and upgrading it for now, and reports each use";
                "annotate Namespace \($appns) with app.oam.dev/allowed-cluster-scoped-types listing \($kinds) before the setting is removed; \($restart)";
                guide("helm-components"))
            else
              f("error"; "helm-cluster-scoped"; "Application \($a | nn)";
                "component \($c.name): Helm release \($relns)/\($relname) holds cluster-scoped \($list), which Namespace \($appns) does not allow; the release keeps running after the upgrade, but 1.12 refuses its next install or upgrade (a values or chart change), and the workflow fails";
                "annotate Namespace \($appns) with app.oam.dev/allowed-cluster-scoped-types listing \($kinds) before the upgrade, or set legacy.clusterScopedWrites: audit while you decide; \($restart)";
                guide("helm-components"))
            end
        end ),

# 29. The shipped vela-addon source lists the Applications of an addon in its namespace property,
# vela-system by default. 1.12 refuses a read outside the Application's own namespace unless that
# namespace grants it (definition.oam.dev/readable-from listing the Application's namespace or *,
# Application not in definition.oam.dev/readable-except), so a tenant Application using it keeps
# its last value and fails at its next render.
    ( byname(items($nss) | map(.metadata.namespace = "")) as $nsidx
      | def grants($ns; $appns):
          ($nsidx["/" + $ns].metadata.annotations // {}) as $ann
          | ([($ann["definition.oam.dev/readable-from"] // "") | split(",")[] | trim] | (index($appns) != null or index("*") != null))
            and ([($ann["definition.oam.dev/readable-except"] // "") | split(",")[] | trim | select(. != "") | split(".")
                  | {kind: (.[0] | ascii_downcase), group: (if length > 2 then (.[2:] | join(".")) else "" end | ascii_downcase)}]
                 | index([{kind: "application", group: "core.oam.dev"}]) == null);
        items($apps)[] as $a | $a.metadata.namespace as $appns
      | select($appns != $sysns)
      | [ ($a.spec.sources // [])[] | select((.type // "") | split("@")[0] == "vela-addon")
          | {name, ns: ((.properties // {}).namespace // "vela-system")}
          | select(.ns != $appns and (grants(.ns; $appns) | not)) ] as $uses
      | select($uses | length > 0)
      | ($uses | map("source \(.name) (vela-addon) lists Applications in \(.ns)") | join(", ")) as $list
      | if legacyset("crossNamespaceReads") then
          f("info"; "vela-addon-source"; "Application \($a | nn)";
            "\($list); legacy.crossNamespaceReads keeps that read working for now, and reports each use";
            "set the source's namespace property to \($appns) if the addon is installed there, or have the namespace it reads grant it with definition.oam.dev/readable-from: \($appns), before the setting is removed";
            guide("definition-confinement"))
        else
          f("error"; "vela-addon-source"; "Application \($a | nn)";
            "\($list); 1.12 refuses a read outside the Application's namespace without a grant, so the source keeps its last value and the Application fails at its next render";
            "set the source's namespace property to \($appns) if the addon is installed there, or annotate that namespace with definition.oam.dev/readable-from: \($appns) (it then reads every kind there except Secrets), or move the Application into \($sysns), or set legacy.crossNamespaceReads: audit while you decide";
            guide("definition-confinement"))
        end ),

# 30. Applications pinned with app.oam.dev/publishVersion render from the revision their
# status.latestRevision names when it carries the same publishVersion. 1.12 renders from it only
# when the controller created it for this Application: its controller owner reference names the
# Application (its UID, as a core.oam.dev Application) and its app.oam.dev/name label is the
# Application's name (pkg/appfile/parser.go isLatestPublishVersion). Otherwise the Application stops
# rendering, unless legacy.pinnedRevisionOwner is set. A 1.11 CLI's vela up --revision leaves such a
# copy as the latest revision.
    ( byname(items($apprevs)) as $aridx
      | items($apps)[] as $a
      | (($a.metadata.annotations // {})["app.oam.dev/publishVersion"]) as $pv
      | select($pv != null)
      | ($a.status.latestRevision.name // "") as $rn
      | select($rn != "")
      | $aridx[$a.metadata.namespace + "/" + $rn] as $r
      | select($r != null)
      | if $r.error then
          f("warn"; "pinned-revision-owner"; "Application \($a | nn)";
            "its latest revision \($rn) could not be read: \($r.error); whether 1.12 still renders its pinned publishVersion \($pv) from it was not checked";
            "run the check with permission to get applicationrevisions in \($a.metadata.namespace)";
            guide("pinned-revisions"))
        else
          select((($r.metadata.annotations // {})["app.oam.dev/publishVersion"]) == $pv)
          | [ (if $r | controlledby($a) then empty
               else "has no controller reference to the Application (its UID, as a core.oam.dev Application)" end),
              (($r.metadata.labels // {})["app.oam.dev/name"] as $l
               | if $l == $a.metadata.name then empty
                 else "is labelled app.oam.dev/name=\($l // "" | if . == "" then "(none)" else . end), not \($a.metadata.name)" end) ] as $why
          | select($why | length > 0)
          | if legacyset("pinnedRevisionOwner") then
              f("info"; "pinned-revision-owner"; "Application \($a | nn)";
                "it is pinned with app.oam.dev/publishVersion \($pv), and its latest revision \($rn) \($why | join(" and ")); legacy.pinnedRevisionOwner keeps rendering it from that revision for now, and reports each use";
                "set app.oam.dev/publishVersion to a new value, so the controller creates a revision of its own, before the flag is removed";
                guide("pinned-revisions"))
            else
          f("error"; "pinned-revision-owner"; "Application \($a | nn)";
              "it is pinned with app.oam.dev/publishVersion \($pv), and its latest revision \($rn) (status.latestRevision) \($why | join(" and ")): the controller did not create it for this Application (an older vela CLI rollback copy, or one written by hand), so 1.12 refuses to render the pinned version from it and the Application stops rendering at the upgrade";
              "set app.oam.dev/publishVersion to a new value, so the controller renders the current spec and creates a revision of its own; upgrade the vela CLI with the server, since a 1.11 CLI vela up --revision makes such copies";
              guide("pinned-revisions"))
            end
        end ),

# 31. Application-scoped PolicyDefinitions (spec.scope set): 1.12 refuses one in any namespace that
# imports vela/helm, and one outside the system definition namespace, which compiles with the tenant
# policy packages and no CueX Package, that imports the path of a Package the controller loads, at
# admission and at every render (CheckPolicyImports, CheckTenantPolicyTemplate, pkg/cue/cuex/policy_compiler.go). A loaded Package is one check 26
# does not report as ignored: in the system namespace (any namespace under
# legacy.namespacedPackages), its path not under vela/, its name no built-in provider's, and the
# first with its name and path. Imports are read from the template's import declarations, with
# their :qualifier dropped. legacy.platformPolicyHelm keeps vela/helm for policies in the system
# namespace only.
    ( (if (($vals.legacy // {}) | has("namespacedPackages")) then $vals.legacy.namespacedPackages
        else (arg("legacy-namespaced-packages") // "off") end
       | tostring | ascii_downcase | . == "audit" or . == "on" or . == "true") as $nsPkgs
      | ["addon", "base64", "builtin", "config", "crate", "cue", "email", "helm", "http", "kube", "metrics",
         "multicluster", "oam", "op", "ql", "query", "registry", "terraform", "time", "util", "velaconfig"] as $builtins
      | (items($pkgs) | sort_by([(.metadata.namespace != $sysns), "\(.metadata.namespace)/\(.metadata.name)"])
         | map(select(($nsPkgs or .metadata.namespace == $sysns) and ((.spec.path // "") | . != "" and (startswith("vela/") | not))
             and (.metadata.name as $n | $builtins | index($n) | not)))
         | reduce .[] as $p ([]; if any(.[]; .metadata.name == $p.metadata.name or .spec.path == $p.spec.path) then . else . + [$p] end)
         | map({key: .spec.path, value: (. | nn)}) | from_entries) as $loaded
      | items($pdefs)[] as $d
      | select(($d.spec.scope // "") != "")
      | ($d.metadata.namespace == $sysns) as $platform
      | ($platform and legacyset("platformPolicyHelm")) as $helmKept
      | ($d.spec.schematic.cue.template // "" | gsub("(?<a>^|\\s)//[^\\n]*"; "\(.a)")) as $t
      | [ $t | scan("(?m)^\\s*import\\s*(\\([^)]*\\)|[A-Za-z_$]*\\s*\"[^\"]*\")") | .[0]
          | scan("\"([^\"]*)\"") | .[0] | split(":")[0] ] as $paths
      | ( select($helmKept and ($paths | index("vela/helm")) != null)
          | f("info"; "tenant-policy-packages"; "PolicyDefinition \($d | nn)";
              "it is Application-scoped and imports vela/helm; legacy.platformPolicyHelm keeps that working for now, and reports each use";
              "deploy the chart with a helmchart component before the flag is removed";
              guide("packages")) ),
        ( [ $paths[] | select(($loaded[.] != null and ($platform | not)) or (. == "vela/helm" and ($helmKept | not)))
          | if . == "vela/helm" then "import \"vela/helm\" installs a Helm release on every render, which nothing tracks or removes"
            else "import \"\(.)\" is Package \($loaded[.])" end ] | unique as $imports
      | select($imports | length > 0)
      | [ items($apps)[] as $a | select(any(($a.spec.policies // [])[]; (.type // "") | split("@")[0] == $d.metadata.name)
            and (if $platform
                 then $a.metadata.namespace == $sysns
                   or (any(items($pdefs)[]; .metadata.namespace == $a.metadata.namespace and .metadata.name == $d.metadata.name) | not)
                 else $a.metadata.namespace == $d.metadata.namespace end)) | "Application \($a | nn)" ] as $users
      | f("error"; "tenant-policy-packages"; "PolicyDefinition \($d | nn)";
          "it is Application-scoped\(if $platform then "" else ", outside \($sysns)," end) and \($imports | join("; ")): 1.12 offers vela/helm to no Application-scoped policy, and Packages only to policies installed in \($sysns), so it is refused at its next change and every Application using it fails to render\(if ($users | length) > 0 then " (used by \($users | join(", ")))" else "" end)";
          ([ if any($imports[]; startswith("import \"vela/helm\"")) then "deploy the chart with a helmchart component" else empty end,
             if any($imports[]; test(" is Package ")) then "install the PolicyDefinition in \($sysns), or move what it needs out of the Package" else empty end ] | join("; "));
          guide("packages")) )
    ),

# 32. Authentication. With it on, 1.12 needs the Application mutating webhook, failing closed (the
# chart refuses to render and vela-core to start otherwise, cmd/core/app/server.go
# checkAuthentication), refuses to start on a group pattern Go cannot compile, and acts only as the
# stored groups the pattern admits (pkg/auth/userinfo.go GetUserInfoInAnnotation).
  ( select($authn)
    | (if $helmRead then "Release \($ns)/\($rel)" else "Deployment \(items($deploy)[0] | nn)" end) as $where
    | (if $helmRead then orelse($vals.admissionWebhooks.enabled; true) | not
       else ([$args[] | select(. == "--use-webhook" or . == "--use-webhook=true")] | length) == 0 end) as $noHook
    # The chart's kubevela.webhookRuntimeCerts: only then does vela-core set the failure policy.
    | ($helmRead and orelse($vals.admissionWebhooks.enabled; true) and orelse($vals.admissionWebhooks.patch.enabled; true)
       and $vals.admissionWebhooks.certManager.enabled != true) as $runtimeCerts
    | (orelse($vals.authentication.defaultUser; null) // arg("authentication-default-user") // "kubevela:vela-core") as $defaultUser
    | ( select($noHook)
        | fx("authentication"; "error"; "authentication"; $where;
            "authentication is on and the admission webhooks are off (\(if $helmRead then "admissionWebhooks.enabled: false" else "no --use-webhook" end))";
            "the 1.12 chart refuses to render and vela-core refuses to start: without the Application webhook, whoever writes an Application chooses the identity it runs as";
            "set admissionWebhooks.enabled: true, or authentication.enabled: false, in your values file before upgrading";
            guide("authentication")) ),
      ( select($noHook | not)
        | select(if $helmRead then $runtimeCerts and $vals.admissionWebhooks.failurePolicy == "Ignore" else arg("webhook-failure-policy") == "Ignore" end)
        | fx("authentication"; "error"; "authentication"; $where;
            "authentication is on and the webhooks fail open (\(if $helmRead then "admissionWebhooks.failurePolicy: Ignore" else "--webhook-failure-policy=Ignore" end))";
            "the 1.12 chart refuses to render and vela-core refuses to start: an Application written while the webhook cannot be reached keeps whatever identity its author wrote";
            "set admissionWebhooks.failurePolicy: Fail in your values file, and run two or more vela-core replicas, since Applications cannot be written while none is ready";
            guide("authentication")) ),
      ( select($helmRead and ($noHook | not) and ($runtimeCerts | not) and $vals.admissionWebhooks.failurePolicy == "Ignore")
        | f("warn"; "authentication"; $where;
            "authentication is on with admissionWebhooks.failurePolicy Ignore and \(if $vals.admissionWebhooks.certManager.enabled == true then "cert-manager" else "a supplied webhook certificate" end): 1.12 renders the Application mutating webhook with failurePolicy Fail whatever the value says, so Applications cannot be written while no vela-core pod is ready";
            "run two or more vela-core replicas, and expect Application writes to be refused while vela-core is down";
            guide("authentication")) ),
      ( select($gbad)
        | fx("authentication"; "error"; "authentication"; $where;
            "the group pattern \($gpat | @json) is not a Go regular expression once each * reads as .*";
            "vela-core 1.12 refuses to start (--authentication-group-pattern is not a pattern groups can be matched against)";
            "set authentication.groupPattern in your values file to literal text and *, such as kubevela:*";
            guide("authentication")) ),
      ( select(($gbad | not) and (try ("" | test($gre) | false) catch true))
        | f("info"; "authentication"; $where;
            "the group pattern \($gpat | @json) is one Go accepts and this check's jq cannot compile, so the groups stored on Applications were not checked against it";
            "check that each Application's app.oam.dev/group lists only groups the pattern admits; 1.12 drops the others";
            guide("authentication")) ),
      ( items($apps)[] as $a
        | [($a.metadata.annotations["app.oam.dev/group"] // "") | split(",")[] | select(trim != "")] as $groups
        | ( [$groups[] | select(. != trim)] as $padded
            | select(($padded | length) > 0)
            | f("info"; "authentication"; "Application \($a | nn)";
                "stored groups \($padded | map(@json) | join(", ")) carry spaces: 1.11 acts as each group spaces and all, which no binding names, and 1.12 trims them, so the Application gains what is bound to \($padded | map(trim) | join(", "))";
                "check that the RoleBindings and ClusterRoleBindings of \($padded | map(trim) | join(", ")) are meant for this Application, or write it again as its owner";
                guide("authentication")) ),
          ( select($gbad | not)
            | [$groups[] | trim | select((try test($gre) catch true) | not)] as $out
            | select(($out | length) > 0)
            | f("warn"; "authentication"; "Application \($a | nn)";
                "stored groups \($out | join(", ")) are outside the group pattern \($gpat): 1.12 drops them when it reconciles, and the Application runs without their rights";
                "widen authentication.groupPattern to admit them, or write the Application again as a member of an admitted group (any spec, label or annotation change stamps the groups again)";
                guide("authentication")) ) ),
      ( [items($apps)[] | (.metadata.annotations // {}) as $an
          | select(any("app.oam.dev/username", "app.oam.dev/group", "app.oam.dev/service-account-name"; ($an[.] // "") != ""))] as $ids
        | select(($ids | length) > 0)
        | ($vals.authentication.verifyIdentity == true) as $verify
        | f(if $verify then "warn" else "info" end; "authentication"; "Applications (\($ids | length) with an identity)";
            (if $verify then "authentication.verifyIdentity is true in your values, so 1.12 acts only as an identity the webhook signed; these Applications carry no signature until they are written again, and run as \($defaultUser) until then"
             else "1.12 signs the identity the webhook stamps; these Applications carry no signature until they are written again, so with authentication.verifyIdentity on they would run as \($defaultUser)" end);
            "write each again as its owner (any spec, label or annotation change), and wait for the metric kubevela_application_identity_unverified to reach 0 before setting authentication.verifyIdentity: true\(if $verify then "; set it to false for the upgrade" else "" end)";
            guide("authentication")) ),
      # While authentication is on, an Application the entry does not stamp keeps the identity its
      # author wrote, and 1.12 acts as it.
      ( select(($mwhRead | not) and ($now.AuthenticateApplication // false))
        | f("info"; "authentication"; "MutatingWebhookConfigurations (not read)";
            "authentication is on and the mutating webhook configurations could not be listed, so whether vela-core's Application entry is there, and its failurePolicy and selectors, were not checked";
            "run the check as someone who can list mutatingwebhookconfigurations.admissionregistration.k8s.io, or check that the entry mutating.core.oam.dev.v1beta1.applications exists with failurePolicy Fail and no selectors";
            guide("authentication")) ),
      ( select($mwhRead and ($now.AuthenticateApplication // false))
        | [items($mwhs)[] as $c | ($c.webhooks // [])[]
            | select(.name == "mutating.core.oam.dev.v1beta1.applications" and (.clientConfig.service.namespace // $ns) == $ns)
            | {c: $c.metadata.name, w: .}] as $entries
        | if ($entries | length) == 0 then
            f("warn"; "authentication"; "MutatingWebhookConfigurations";
              "authentication is on and no MutatingWebhookConfiguration holds vela-core's Application entry (mutating.core.oam.dev.v1beta1.applications), so Applications keep the identity their authors wrote, which 1.12 acts as";
              "upgrade with the chart's webhooks on; then write each Application again as its owner, or turn on authentication.verifyIdentity once they are, so only identities the webhook signed are acted as";
              guide("authentication"))
          else
            $entries[] as $e
            | [ (select($e.w.failurePolicy == "Ignore") | "its failurePolicy is Ignore, so an Application written while vela-core could not be reached kept the identity its author wrote"),
                ("namespaceSelector", "objectSelector") as $k | $e.w[$k] // {}
                | select(((.matchLabels // {}) | length) > 0 or ((.matchExpressions // []) | length) > 0)
                | "its \($k) leaves some Applications unstamped, so they keep the identity their authors wrote" ] as $why
            | select(($why | length) > 0)
            | f("warn"; "authentication"; "MutatingWebhookConfiguration \($e.c)";
                "authentication is on and the Application entry lets Applications through unstamped: \($why | join("; ")); 1.12 acts as those identities";
                "upgrade with the 1.12 chart, which renders the entry with failurePolicy Fail and no selector; then write each Application admitted that way again as its owner, or turn on authentication.verifyIdentity once they are";
                guide("authentication"))
          end ) ),

# 33. Policy output on the identity annotations: with authentication on, 1.12 drops a policy's
# output keys that name the identity an Application runs as, with a PolicyOutputIgnored event
# (application_policies.go extractOutput, dropIdentityAnnotations). Only Application-scoped
# policies change an Application's annotations, and a global one runs only with its gate on.
  ( select($authn and $after.EnableApplicationScopedPolicies)
    | items($pdefs)[] | select(.spec.scope == "Application" and (.spec.global != true or $after.EnableGlobalPolicies)) as $d
    | [($d.spec.schematic.cue.template // "") | scan("app\\.oam\\.dev/(?:username|group|service-account-name|identity-signature)")] | unique as $keys
    | select(($keys | length) > 0)
    | f("warn"; "policy-identity"; "PolicyDefinition \($d | nn)";
        "its template writes \($keys | join(", ")): with authentication on, 1.12 drops those keys from the policy's output, with a PolicyOutputIgnored event, so the Applications it applies to keep the identity the webhook stamped";
        "remove the identity annotations from the policy's output; an Application the policy gave another identity keeps it until it is written again, so write those again as their owners";
        guide("policy-identity-annotations")) ),

# 34. Addon registry credentials: 1.12 reads a registry's credential only from its own Secret,
# addon-registry-<key> in vela-system (pkg/registry/component/registry.go loadTokenFromSecret),
# and moves a Helm password there on the registry's next save.
  ( items($regs)[] as $r
    | ( $r.refs | to_entries[] | select(.value != "addon-registry-" + $r.key)
        | fx("addon-registries"; "warn"; "addon-registries"; "Addon registry \($r.key)";
            "its \(.key) credential names Secret \(.value), not the registry's own addon-registry-\($r.key)\(if $r.name != $r.key then " (1.11 named the Secret after the registry's name, \($r.name), not its key)" else "" end)";
            "1.12 ignores the reference and reads the registry without a credential, and deleting the registry leaves that Secret";
            "copy the token into Secret addon-registry-\($r.key) in vela-system (key token) and point tokenSecretRef at it, or after the upgrade save the registry again with its token (vela addon registry update \($r.key))";
            guide("addon-registries")) ),
      ( select($r.helmPassword and (($r.refs.helm // "") == ""))
        | f("info"; "addon-registries"; "Addon registry \($r.key)";
            "the Helm registry keeps its password in the vela-addon-registry ConfigMap; 1.12 moves it into Secret addon-registry-\($r.key) the next time the registry is saved, after which a 1.11 CLI or VelaUX reads the registry without a password";
            "upgrade the vela CLI and VelaUX with the controller, then save the registry with the 1.12 CLI (vela addon registry update \($r.key)) so the password leaves the ConfigMap";
            guide("addon-registries")) ) ),

# 35. Helm repositories: 1.12 verifies a repository's TLS certificate unless the Config sets
# insecureSkipTLSVerify, where 1.11 skipped it by default, and fetches an index only over http or
# https from a host the outbound HTTP guard allows (pkg/utils/helm ValidateRepo, repoIndexURL,
# loadData). A Config is validated again when it migrates; an addon registry, when addons are
# listed or upgraded.
  ( items($secrets)[] | select(.helmRepo != null) as $s | $s.helmRepo as $h
    | ( select($h.scheme == "https" and ($h.hasCA | not) and ($h.skipVerify | not))
        | ($h.host | isip or . == "localhost" or test("\\.(local|svc|internal)$")) as $private
        | f(if $private then "warn" else "info" end; "helm-repositories"; "Secret \($s | nn)";
            "Helm repository https://\($h.host) has no caFile: 1.11 skipped TLS verification, 1.12 verifies the certificate, so unless a CA vela-core trusts signed it, the Config goes to Error\(if $private then " (a private address, likely a private CA)" else "" end)";
            "add caFile (the CA bundle, base64) to the config, or set insecureSkipTLSVerify: true where its template offers it (the catalog's helm-repository template does not) to keep skipping verification";
            guide("helm-repositories")) ),
      ( (if ($h.scheme | IN("http", "https") | not) then "its URL uses \($h.scheme | if . == "" then "no scheme" else . + "://" end), and a repository URL must use http or https"
         else ([hostdenied($h.host)[] | select(.after)] | first | if . == null then null else "its host \($h.host) is \(.why), which the outbound HTTP guard refuses" end) end) as $why
        | select($why != null)
        | fx("helm-repositories"; "error"; "helm-repositories"; "Secret \($s | nn)";
            "Helm repository config: \($why)";
            "1.12 refuses to fetch its index, so the Config goes to Error when it migrates or is validated";
            "point the config at an http(s) address vela-core may reach, or remove the host from the HTTP deny lists";
            guide("helm-repositories")) ) ),
  ( items($regs)[] | select(.helm != null and .helm.scheme != "oci") as $r | $r.helm as $h
    | (if ($h.scheme | IN("http", "https") | not) then "its URL uses \($h.scheme | if . == "" then "no scheme" else . + "://" end), and a Helm repository URL must use http or https"
       else ([hostdenied($h.host)[] | select(.after)] | first | if . == null then null else "its host \($h.host) is \(.why), which the outbound HTTP guard refuses" end) end) as $why
    | select($why != null)
    | fx("helm-repositories"; "warn"; "helm-repositories"; "Addon registry \($r.key)";
        "Helm addon registry: \($why)";
        "1.12 refuses to fetch its index, so its addons cannot be listed, enabled or upgraded";
        "point the registry at an http(s) address vela-core and the CLI may reach (vela addon registry update \($r.key)), or remove the host from the HTTP deny lists";
        guide("helm-repositories")) ),

# 36. Recurring workflow restarts: 1.12 acts on an app.oam.dev/restart-workflow interval below 10s
# as 10s, with one Warning event, and refuses a change to another such interval
# (pkg/oam/workflow_restart.go MinWorkflowRestartInterval).
  ( items($apps)[] as $a
    | ($a.metadata.annotations["app.oam.dev/restart-workflow"] // "") as $v
    | select($v != "true")
    | ($v | duration) as $d
    | select($d != null and $d < 10)
    | f("info"; "restart-interval"; "Application \($a | nn)";
        "app.oam.dev/restart-workflow is \($v | @json): 1.12 restarts the workflow at most every 10s, records a Warning event, and refuses a change of the annotation to another interval under 10s";
        "set the interval to at least 10s";
        guide("restart-workflow-interval")) ),

# 37. --allow-resource-types: 1.12 parses it at start and stops on a value that does not start with
# whitelist: or blacklist:, or a blacklist entry that is not Kind.version[.group] (a DNS-1035 kind,
# a v<digit> version, a DNS-1123 group, core for the core group); and a blacklist entry refuses its
# kind in its group in every version and letter case, where 1.11 matched the entry as written
# (pkg/resourcekeeper/admission.go parseAllowResourceTypes, blacklistKey).
  ( (arg("allow-resource-types") // "") as $raw | ($raw | trim) as $v
    | select($v != "")
    | "Deployment \(items($deploy)[0] | nn)" as $where
    | ($v | if startswith("blacklist:") then [ltrimstr("blacklist:") | split(",")[] | trim | select(. != "")] else [] end) as $entries
    | [ $entries[] | . as $e | [splits("\\."; null)] | (if length > 2 then .[0:2] + [.[2:] | join(".")] else . end) as $p
        | select(($p | length) < 2
            or ($p[0] | ascii_downcase | test("^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$") | not)
            or ($p[1] | test("^v[0-9][a-z0-9]*$") | not)
            or (($p | length) == 3 and ($p[2] | ascii_downcase) != "core"
                and (($p[2] | ascii_downcase) as $g | ($g | length) > 253 or ($g | test("^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$") | not))))
        | $e ] as $badEntries
    | if ($v | startswith("whitelist:") or startswith("blacklist:")) | not then
        fx("resource-types"; "error"; "resource-types"; $where;
          "--allow-resource-types is \($v | @json), which does not start with whitelist: or blacklist:, so it restricts nothing today";
          "vela-core 1.12 refuses to start";
          "set --allow-resource-types to whitelist:<types> or blacklist:<types> (lower case), or remove it";
          guide("allow-resource-types"))
      elif ($badEntries | length) > 0 then
        fx("resource-types"; "error"; "resource-types"; $where;
          "--allow-resource-types lists \($badEntries | map(@json) | join(", ")), not Kind.version[.group], so 1.11 blacklists nothing by them";
          "vela-core 1.12 refuses to start";
          "write each blacklist entry as Kind.version[.group], such as Deployment.v1.apps, or Secret.v1 (Secret.v1.core) for the core group";
          guide("allow-resource-types"))
      elif ($v | startswith("blacklist:")) then
        # 1.11 compared the untrimmed entries with Kind.version[.group] as the object spells it.
        ($raw | if startswith("blacklist:") then [ltrimstr("blacklist:") | split(",")[]] else [] end) as $literal
        | ([$entries[] | split(".") | {g: (if length > 2 then .[2:] | join(".") | ascii_downcase else "" end | if . == "core" then "" else . end),
             k: (.[0] | ascii_downcase)}] | map("\(.g)/\(.k)")) as $keys
        | ( ( ( items($rts)[] | select(.undecoded == null)
            | (.metadata.labels["app.oam.dev/namespace"] // "") as $ans | (.metadata.labels["app.oam.dev/name"] // "") as $an
            | select($an != "")
            | [ (.spec.managedResources // [])[] | select(.deleted != true and .kind != null and .apiVersion != null)
                | (.apiVersion | if contains("/") then split("/") else ["", .] end) as [$g, $ver]
                | "\($g | ascii_downcase)/\(.kind | ascii_downcase)" as $key
                | select(($keys | index($key)) != null)
                | "\(.kind).\($ver)\(if $g != "" then "." + $g else "" end)" as $type
                | select(($literal | index($type)) == null)
                | "\(.kind) \(if (.namespace // "") != "" then .namespace + "/" else "" end)\(.name) (\($type))" ] | unique
            | select(length > 0)
            | {app: "\($ans)/\($an)", objects: .} )
          | fx("resource-types"; "error"; "resource-types"; "Application \(.app)";
              "it manages \(.objects | join(", ")), which the blacklist names, though not as 1.11 matched an entry (letter for letter, so another version, letter case, spacing or the core group spelled out let it through)";
              "1.12 refuses the kind in every version, so the object's next apply or delete fails";
              "remove the object from the Application, or drop its kind from the blacklist";
              guide("allow-resource-types")) ),
        ( [items($rts)[] | select(.undecoded != null)] | length
          | select(. > 0)
          | f("info"; "resource-types"; "ResourceTrackers (\(.) not read)";
              "the blacklist refuses its kinds in every version from 1.12, and these trackers are compressed (featureGates.zstdResourceTracker or gzipResourceTracker) and were not read here, so the objects they record were not checked for a version or letter case the blacklist does not spell";
              "check that no Application manages a blacklisted kind in another version or case, such as autoscaling/v1 for HorizontalPodAutoscaler.v2.autoscaling";
              guide("allow-resource-types")) ) )
      else empty end ),

# 38. A listed policy named like a global one: with both policy gates on, 1.12 stops reconciling an
# Application whose spec.policies names a PolicyDefinition, not itself global, that shares its name
# with a global policy applying to the Application (application_policies.go validateNotGlobalPolicy,
# GetGlobalApplicationPoliciesDeduped). A global one listed directly is refused on 1.11 already.
  ( select($after.EnableGlobalPolicies and $after.EnableApplicationScopedPolicies)
    | items($apps)[] as $a | $a.metadata.namespace as $appns
    | select((($a.metadata.annotations["policy.oam.dev/skip-global"] == "true") and $after.allowSkipGlobalPolicies) | not)
    | [items($pdefs)[] | select(.spec.global == true and .spec.scope == "Application"
        and (.metadata.namespace == $sysns or ($after.allowNamespaceGlobalPolicies and $appns != $sysns and .metadata.namespace == $appns)))
        | .metadata.name] as $globals
    | [ ($a.spec.policies // [])[] | (.type // "") as $t | select($t != "")
        | resolve("p"; $t; $appns) as $d
        | select(if $d == null then ($globals | index($t | split("@")[0])) != null
                 else $d.spec.global != true and ($globals | index($d.metadata.name)) != null end)
        | "\(.name // $t) (type \($t)\(if $d != null then ", PolicyDefinition \($d.metadata.namespace)/\($d.metadata.name)" else "" end))" ] as $clash
    | select(($clash | length) > 0)
    | fx("global-policy-names"; "error"; "global-policy-names"; "Application \($a | nn)";
        "it lists \($clash | join(", ")), which has the same name as a global policy that applies to it";
        "1.12 stops reconciling it until the name changes";
        "rename the PolicyDefinition (and the policy type the Application lists) so it does not share a global policy's name";
        guide("global-policy-names")) ),

# 39. ApplicationRevisions the controller did not write. 1.12 refuses writes to an Application's
# revisions from anyone but the controller, and takes a revision that exists at the upgrade as it
# finds it. The controller names a revision <app>-v<N>, labels it app.oam.dev/name, owns it through
# the Application's UID, records the latest in status.latestRevision, and reuses any revision of the
# Application whose app.oam.dev/app-revision-hash matches its spec
# (application/revision.go currentAppRevIsNew, FinalizeAndApplyAppRevision,
# UpdateAppLatestRevisionStatus). The hash is not recomputed: anyone can compute it, and 1.12
# hashes a 1.11 revision differently.
  ( (reduce items($apps)[] as $a ({}; .["\($a.metadata.namespace)/\($a.metadata.name)"] = $a)) as $byApp
    | [ items($allrevs)[] | . as $r
        | ($r.metadata.labels["app.oam.dev/name"] // "") as $appLabel
        | ($r.metadata.name | capture("^(?<app>.+)-v(?<n>[0-9]+)$") // null) as $named
        | {r: $r, label: $appLabel, named: $named,
           app: (if $appLabel != "" then $appLabel
                 elif $named != null and $byApp["\($r.metadata.namespace)/\($named.app)"] != null then $named.app
                 else "" end),
           hash: ($r.metadata.labels["app.oam.dev/app-revision-hash"] // "")}
        | select(.app != "") ] as $revs
    | $revs[] as $x | $x.r as $r | $byApp["\($r.metadata.namespace)/\($x.app)"] as $a
    | ($a.status.latestRevision // null) as $latest
    | [ if $a == null then "no Application \($x.app) exists in \($r.metadata.namespace), so one created with that name takes it as its own"
        else
          (if ($r | controlledby($a) | not)
           then "it is not owned by Application \($x.app) (uid \($a.metadata.uid)), as each revision the controller writes is" else empty end),
          (if $x.label == "" then "it is named for Application \($x.app) but has no app.oam.dev/name label" else empty end),
          (if $x.named == null or $x.named.app != $x.app then "its name is not \($x.app)-v<N>"
           elif $latest != null and ($x.named.n | tonumber) > ($latest.revision // 0)
           then "it is numbered past the Application's latest revision, \($latest.name) (as the controller leaves one whose apply has not yet succeeded)" else empty end),
          (if $latest != null and $r.metadata.name == $latest.name and $x.hash != ($latest.revisionHash // "")
           then "its app.oam.dev/app-revision-hash \($x.hash | @json) is not the \($latest.revisionHash // "" | @json) the Application records for it" else empty end),
          # The latest revision, controlled by its Application, is the controller's own: a copy of it is
          # the one to review. Two the Application both controls are its own too: a 1.11 CLI rollback
          # writes the new revision with the old one's hash, and the controller takes it over.
          ([$revs[] | select(($latest != null and $r.metadata.name == $latest.name and ($r | controlledby($a))) | not)
              | select((($r | controlledby($a)) and (.r | controlledby($a))) | not)
              | select(.app == $x.app and .r.metadata.namespace == $r.metadata.namespace
              and .r.metadata.name != $r.metadata.name and .hash != "" and .hash == $x.hash) | .r.metadata.name] as $same
           | if ($same | length) > 0 then "it carries the same app.oam.dev/app-revision-hash as \($same | join(", "))" else empty end)
        end ] as $why
    | select(($why | length) > 0)
    | f("warn"; "application-revisions"; "ApplicationRevision \($r | nn)";
        "\($why | join("; ")); 1.12 takes the revisions that exist at the upgrade as the controller's";
        "check that KubeVela wrote it; if not, delete it before upgrading, and set a new app.oam.dev/publishVersion on a pinned Application that renders from it";
        guide("application-revisions")) ),

# 40. ref-objects under --ref-objects-available-scope=namespace: 1.12 refuses a reference to a
# cluster-scoped kind before reading it (pkg/component/ref_objects.go), as the read runs as the
# controller and reaches every object of the kind. A reference names its kind by resource (mapped
# through the cluster's resources, as the RESTMapper does) or by apiVersion and kind.
  ( select((arg("ref-objects-available-scope") // "global") == "namespace" and $apiRead)
    | items($apps)[] as $a
    | ($a.spec.components // [])[] | select((.type // "" | split("@")[0]) == "ref-objects") as $c
    | [ ($c.properties.objects // [])[] as $o
        | ( if ($o.resource // "") != "" then
              first(($api.items // [])[] | select(.group == ($o.group // "")
                and (.resource == $o.resource or (.kind | ascii_downcase) == ($o.resource | ascii_downcase)))) // empty
            elif ($o.kind // "") != "" then
              {group: ($o.apiVersion // "" | if contains("/") then split("/")[0] else "" end), kind: $o.kind}
            else empty end )
        | select($scopeOf["\(.group)/\(.kind)"] == false) | .kind ] | unique as $kinds
    | select($kinds | length > 0)
    | if legacyset("refObjectsClusterScoped") then
        f("info"; "ref-objects-cluster-scoped"; "Application \($a | nn)";
          "component \($c.name) (ref-objects) refers to cluster-scoped \($kinds | join(", ")); legacy.refObjectsClusterScoped keeps that working under --ref-objects-available-scope=namespace for now, and reports each use";
          "refer to namespaced objects only before the flag is removed";
          guide("tenant-isolation-other"))
      else
        f("error"; "ref-objects-cluster-scoped"; "Application \($a | nn)";
          "component \($c.name) (ref-objects) refers to cluster-scoped \($kinds | join(", ")): with --ref-objects-available-scope=namespace, 1.12 refuses a reference to a cluster-scoped kind, so the component fails to render";
          "refer to namespaced objects only, or set legacy.refObjectsClusterScoped: audit while you move it";
          guide("tenant-isolation-other"))
      end ),

# 41. The shipped service-account trait, for an Application outside vela-system, refuses a
# namespace-scoped privilege with the escalate, bind or impersonate verb, or * on roles or
# identities (vela-templates/definitions/internal/trait/service-account.cue legacyErrs). Only a
# trait that resolves to the chart's own, which the 1.12 chart replaces: a TraitDefinition of that
# name in the Application's namespace, or a pinned revision, keeps its own template.
  ( items($apps)[] as $a | select($a.metadata.namespace != "vela-system")
    | ($a.spec.components // [])[] as $c
    | ($c.traits // [])[] | select((.type // "" | split("@")[0]) == "service-account") as $t
    | resolve("t"; $t.type; $a.metadata.namespace) as $saDef
    | select($saDef == null or ($saDef.metadata.namespace == $sysns and $saDef._revision == null))
    | [ ($t.properties.privileges // [])[] | select((.scope // "namespace") == "namespace")
        | (.verbs // []) as $v | (.resources // []) as $r
        | ( ($v[] | select(. == "escalate" or . == "bind" or . == "impersonate")),
            (select($v | index("*")) | $r[]
              | select(test("^([*]|roles|clusterroles|users|groups|serviceaccounts|uids|userextras/.*)$")) | "* on \(.)") ) ]
      | unique as $bad
    | select($bad | length > 0)
    | if legacyset("serviceAccountRoleVerbs") then
        f("info"; "service-account-role-verbs"; "Application \($a | nn)";
          "component \($c.name): the service-account trait grants \($bad | join(", ")); legacy.serviceAccountRoleVerbs keeps that working for now, and reports each use";
          "grant those through a role an administrator binds, before the flag is removed";
          guide("tenant-isolation-other"))
      else
        f("error"; "service-account-role-verbs"; "Application \($a | nn)";
          "component \($c.name): the service-account trait grants \($bad | join(", ")) in namespace \($a.metadata.namespace): 1.12 refuses those for an Application outside vela-system, so the component fails to render";
          "drop them from the trait's privileges and have an administrator bind a role that grants them, or set legacy.serviceAccountRoleVerbs: audit while you do";
          guide("tenant-isolation-other"))
      end ),

# 42. CueX Package providers: 1.12 verifies the TLS certificate of an HTTPS provider, which 1.11
# did not (pkg/cue/externalpackages GuardProviderClient). Whether a certificate verifies is not
# known from here.
  ( items($pkgs)[] | select((.spec.provider.endpoint // "") | ascii_downcase | startswith("https://"))
    | (.spec.provider.endpoint | urlhost) as $h
    | if legacyset("packageProviderInsecureTLS") then
        f("info"; "package-provider-tls"; "Package \(nn)";
          "its provider \($h) is called over HTTPS; legacy.packageProviderInsecureTLS keeps calling it without verifying the certificate for now, and reports each call";
          "make sure the certificate is valid for \($h) and signed by a CA vela-core trusts before the flag is removed";
          guide("packages"))
      else
        f("warn"; "package-provider-tls"; "Package \(nn)";
          "its provider \($h) is called over HTTPS: 1.11 did not verify the certificate, 1.12 does, so a self-signed certificate, one from a private CA vela-core does not trust, or one for another name fails every call and the definitions that import it fail to render";
          "check the certificate is valid for \($h) and signed by a CA in vela-core's image, or set legacy.packageProviderInsecureTLS: audit while you fix it";
          guide("packages"))
      end ),

# 43. Remote Terraform modules: 1.11 kept one clone per definition name, so same-named definitions
# of one repository shared it; 1.12 clones for each definition with its own credentials
# (pkg/controller/utils/capability.go). A same-named definition without credentials, beside one
# with them, may have read a private repository through the other's clone.
  ( [ items($cdefs)[] | select(.spec.schematic.terraform.type? == "remote")
      | (.spec.schematic.terraform.configuration // "") as $u
      | {d: ., url: ($u | sub("://[^/@]*@"; "://")),
         creds: (($u | test("://[^/@]*@")) or .spec.schematic.terraform.gitCredentialsSecretReference != null)} ]
    | group_by([.d.metadata.name, .url])[] | select(length > 1 and any(.[]; .creds) and any(.[]; .creds | not))
    | ([.[] | select(.creds) | .d | nn]) as $with
    | .[] | select(.creds | not) | .d as $d
    | if legacyset("terraformSharedCache") then
        f("info"; "terraform-shared-cache"; "ComponentDefinition \($d | nn)";
          "its remote Terraform module \(.url) has no credentials of its own, and \($with | join(", ")) of the same name has them; legacy.terraformSharedCache lets it read that definition's clone when its own fails, and reports each use";
          "give it gitCredentialsSecretReference before the flag is removed, if the repository needs credentials";
          guide("tenant-isolation-other"))
      else
        f("warn"; "terraform-shared-cache"; "ComponentDefinition \($d | nn)";
          "its remote Terraform module \(.url) has no credentials of its own, and \($with | join(", ")) of the same name has them: 1.11 kept one clone per name, so it may have read the repository through that clone; 1.12 clones for it alone, so if the repository needs credentials its components fail to render";
          "give it gitCredentialsSecretReference (or credentials of its own in the URL), or set legacy.terraformSharedCache: audit while you do";
          guide("tenant-isolation-other"))
      end ),

# 44. Workflow context: 1.12 copies into an Application's revision only the context ConfigMap the
# workflow engine made for it, in its namespace, named workflow-<app>-context (or that with a
# five-character suffix) and controlled by its UID (application/revision.go ownWorkflowContext).
# status.workflow.contextBackend, which names it, is written by whoever can write the status.
  ( byname(items($wfctx)) as $cmidx
    | items($apps)[] as $a | ($a.status.workflow.contextBackend // null) as $ref
    | select($ref != null and ($ref.name // "") != "")
    | "workflow-\($a.metadata.name)-context" as $want
    | ( if ($ref.namespace // "") != "" and $ref.namespace != $a.metadata.namespace then "is in namespace \($ref.namespace), not the Application's"
        elif ($ref.name | startswith($want) | not) or (($ref.name | ltrimstr($want)) | . != "" and (test("^-.{5}$") | not))
        then "is not named \($want)"
        else $cmidx["\($a.metadata.namespace)/\($ref.name)"] as $cm
          | if $cm == null then empty
            elif $cm.error then "could not be read (\($cm.error)), so whether the Application controls it is unknown"
            elif any(($cm.metadata.ownerReferences // [])[]; .controller == true and .uid == $a.metadata.uid) then empty
            else "is not controlled by the Application" end
        end ) as $why
    | if legacyset("workflowContextReference") then
        f("info"; "workflow-context-reference"; "Application \($a | nn)";
          "its status.workflow.contextBackend names ConfigMap \($ref.name), which \($why); legacy.workflowContextReference keeps copying it into the Application's revisions for now, and reports each use";
          "find out who set status.workflow.contextBackend, and restart the workflow (vela workflow restart) so the engine points it at its own ConfigMap";
          guide("tenant-isolation-other"))
      else
        f("warn"; "workflow-context-reference"; "Application \($a | nn)";
          "its status.workflow.contextBackend names ConfigMap \($ref.name), which \($why): the workflow engine never points it there, and 1.12 no longer copies such a ConfigMap into the Application's revisions";
          "find out who set status.workflow.contextBackend, and restart the workflow (vela workflow restart) so the engine points it at its own ConfigMap; or set legacy.workflowContextReference: audit while you look";
          guide("tenant-isolation-other"))
      end ),

# 45. Revision writers: 1.12 lets only vela-core and the chart's revisionWriters write what an
# ApplicationRevision renders from (pkg/webhook/core.oam.dev/v1beta1/applicationrevision). Read from
# each revision's managedFields: a field manager other than vela-core's (kubevela) wrote its spec,
# owner references or app.oam.dev/* labels. A manager names a tool, not the account it ran as.
  ( [ items($allrevs)[] | . as $r | ($r.writers // [])[] | select(. != "kubevela") | {m: ., r: ($r | nn)} ]
    | group_by(.m)[] | (.[0].m) as $m | (map(.r) | unique) as $revs
    | f(if legacyset("revisionWrites") then "info" else "warn" end; "revision-writes"; "Field manager \($m)";
        "it wrote the spec, owner references or app.oam.dev/* labels of \($revs | length) ApplicationRevision\(if ($revs | length) == 1 then "" else "s" end) (\($revs[:5] | join(", "))\(if ($revs | length) > 5 then ", ..." else "" end)): 1.12 refuses those writes from anyone but vela-core and revisionWriters\(if legacyset("revisionWrites") then "; legacy.revisionWrites keeps them for revisions without a controller owner reference, and reports each use" else "" end), and from anyone but vela-core for a revision with a controller owner reference";
        "a field manager is a name the client chose, not the account that wrote: confirm the account in the API server's audit log, and if it is a tool you run (a backup restore, say) add that account to revisionWriters; a vela CLI older than the server is upgraded with it";
        guide("pinned-revisions")) ),

# 46. Flux children in the resource tree: 1.12 counts an object carrying a HelmRelease's or
# Kustomization's labels as its child only when it manages it: listed in a Kustomization's
# inventory, or else in the release's own namespace, spec.targetNamespace or (HelmRelease) a
# namespace its status.history records (pkg/workflow/providers/query/tree.go fluxManaged).
  ( items($flux) as $fl
    | [$fl[] | select(.kind == "child")] as $children
    | $fl[] | select(.kind == "HelmRelease" or .kind == "Kustomization") as $p
    | ($p.kind | if . == "HelmRelease" then "helm" else "kustomize" end) as $pre
    | [ $children[]
        | select(.metadata.labels["\($pre).toolkit.fluxcd.io/name"] == $p.metadata.name
            and .metadata.labels["\($pre).toolkit.fluxcd.io/namespace"] == $p.metadata.namespace)
        | . as $o | (.apiVersion | if contains("/") then split("/")[0] else "" end) as $g
        | select(if $p.inventory != null
            then ($p.inventory | index("\($o.metadata.namespace)_\($o.metadata.name | if $g == "rbac.authorization.k8s.io" then gsub(":"; "__") else . end)_\($g)_\($o.objkind)")) == null
            else ($p.namespaces | index($o.metadata.namespace)) == null end)
        | "\(.objkind) \(.metadata.namespace)/\(.metadata.name)" ] | unique as $extra
    | select($extra | length > 0)
    | f("info"; "flux-tree-labels"; "\($p.kind) \($p | nn)";
        "\($extra[:5] | join(", "))\(if ($extra | length) > 5 then " and \(($extra | length) - 5) more" else "" end) carry its labels but it does not manage them; \(if legacyset("fluxTreeLabels") then "legacy.fluxTreeLabels keeps counting them as its children in the resource tree for now, and reports each use" else "1.12 leaves them out of the Application's resource tree, status and endpoints" end)";
        "nothing to do unless you relied on them in the resource tree; anyone who can create an object can give it these labels, so check that whoever labelled them meant to";
        guide("tenant-isolation-other")) )
] end)
| map(select(. != null))
| unique_by([.level, .check, .object, .problem])
| sort_by([(.level as $l | ["error", "warn", "info"] | index($l)), .check, .object])
JQ

# The program goes in a file: Linux refuses a single argument over 128 KiB, and it is larger.
printf '%s\n%s\n' "$lib" "$analysis" >"$tmp/analysis.jq"
findings="$(jq -n -f "$tmp/analysis.jq" \
	--arg ns "$namespace" --arg rel "$release" --argjson helmRead "$helm_read" --argjson nodesRead "$nodes_read" --argjson pcsRead "$pcs_read" \
	--argjson jobsRead "$jobs_read" --slurpfile jobs "$tmp/jobs.json" \
	--argjson mwhRead "$mwh_read" --slurpfile mwhs "$tmp/mutatingwebhookconfigurations.json" \
	--slurpfile apires "$tmp/api-resources.json" --slurpfile regs "$tmp/addon-registries.json" \
	--slurpfile rts "$tmp/resourcetrackers.json" \
	--slurpfile apprevs "$tmp/applicationrevisions.json" \
	--slurpfile apps "$tmp/applications.json" --slurpfile wfs "$tmp/workflows.json" \
	--slurpfile cdefs "$tmp/componentdefinitions.json" --slurpfile tdefs "$tmp/traitdefinitions.json" \
	--slurpfile pdefs "$tmp/policydefinitions.json" --slurpfile sdefs "$tmp/workflowstepdefinitions.json" \
	--slurpfile cms "$tmp/configmaps.json" --slurpfile secrets "$tmp/secrets.json" \
	--slurpfile crd "$tmp/crd-applications.json" --slurpfile deploy "$tmp/deployment.json" \
	--slurpfile argo "$tmp/argocd-applications.json" --slurpfile revs "$tmp/definitionrevisions.json" \
	--slurpfile nss "$tmp/namespaces.json" --slurpfile deny "$tmp/deny-configmaps.json" --slurpfile nodes "$tmp/nodes.json" \
	--slurpfile pcs "$tmp/priorityclasses.json" --slurpfile hobjs "$tmp/helm-objects.json" \
	--slurpfile hman "$tmp/helm-manifest.json" --slurpfile pkgs "$tmp/packages.json" \
	--slurpfile hrels "$tmp/helm-releases.json" --slurpfile cskinds "$tmp/cluster-scoped-kinds.json" \
	--slurpfile allrevs "$tmp/applicationrevisions-all.json" \
	--slurpfile wfctx "$tmp/workflow-contexts.json" --slurpfile flux "$tmp/flux.json" \
	--slurpfile shosts "$tmp/secret-hosts.json" --slurpfile resolved "$tmp/resolved.json" \
	--slurpfile values "$tmp/helm-values.json" --slurpfile release "$tmp/helm-release.json")" || { echo "error: the analysis failed (see jq's message above)" >&2; exit 2; }

# The write checks judge only Applications outside the system namespace.
unread_trackers="$(jq --arg sysns "$namespace" '[.items[] | select(.undecoded != null
	and ((.metadata.labels // {})["app.oam.dev/namespace"] // "") as $o | $o != "" and $o != $sysns)] | length' "$tmp/resourcetrackers.json")"
errors="$(echo "$findings" | jq '[.[] | select(.level == "error")] | length')"
warnings="$(echo "$findings" | jq '[.[] | select(.level == "warn")] | length')"
infos="$(echo "$findings" | jq '[.[] | select(.level == "info")] | length')"
# count N WORD prints "N WORD", with an s unless N is 1.
count() {
	if [ "$1" = 1 ]; then echo "$1 $2"; else echo "$1 ${2}s"; fi
}
summary="$(count "$errors" error), $(count "$warnings" warning), $infos info"

if [ "$format" = json ]; then
	echo "$findings" | jq --argjson e "$errors" --argjson w "$warnings" --argjson i "$infos" \
		'{findings: ., summary: {errors: $e, warnings: $w, info: $i}}'
else
	if [ "$(echo "$findings" | jq -r 'map(.check) | join(",")')" = version ]; then
		echo "$findings" | jq -r '.[0].problem'
		exit 0
	fi
	if [ "$verbosity" = verbose ]; then
		for check in trait-conflicts helm-values crds cross-namespace-credentials http-guard vela-cli-namespace \
			global-policies resource-trait configs definition-restrictions cert-manager gitops images step-definitions \
			task-probes affinity-trait builtin-edits helmchart-release chart-edits definition-revision-pins workload-writes workload-reads \
			tenant-definitions cross-namespace-reads helm-cross-namespace packages system-namespace-writes cluster-scoped-writes \
			resourcetrackers-unread helm-cluster-scoped vela-addon-source pinned-revision-owner tenant-policy-packages authentication \
			policy-identity addon-registries helm-repositories restart-interval resource-types global-policy-names application-revisions \
			ref-objects-cluster-scoped service-account-role-verbs package-provider-tls terraform-shared-cache \
			workflow-context-reference revision-writes flux-tree-labels; do
			incomplete=""
			case "$check" in system-namespace-writes | cluster-scoped-writes)
				[ "$unread_trackers" = 0 ] || incomplete=" (incomplete: $(count "$unread_trackers" ResourceTracker) not read)" ;;
			esac
			echo "check $check: $(count "$(echo "$findings" | jq --arg c "$check" '[.[] | select(.check == $c)] | length')" finding)$incomplete"
		done
	fi
	if [ "$verbosity" != quiet ]; then
		echo "$findings" | jq -r '.[] | "\(.level | ascii_upcase) [\(.check)] \(.object)\n  problem: \(.problem)\n  fix: \(.fix)\n  see: \(.link)"'
	fi
	echo "$summary"
fi

[ "$errors" -eq 0 ] || exit 1

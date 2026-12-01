 Name | Description | Type | Required | Default | Immutable 
 ---- | ----------- | ---- | -------- | ------- | --------- 
 crate | Crate name. Must match `crate` in the `_crate.cue` of the package. | string | false | the component name |  
 registry | Name from `vela crate registry add`. Admission rejects a name that is not configured: `is not a configured crate registry; configured: [...]`. If admission cannot read the registry ConfigMap, it does not check the name. The workflow step then fails with `crate registry "<name>" not found` for a name that is not configured, or with the read error when the ConfigMap still cannot be read. Empty is resolved when KubeVela fetches the package: the only configured registry, or the registry named `catalog` when several exist. | string | false |  |  
 version | Package version, or a semver range such as `~1.2.0` that selects the highest matching published version, listed again at most every 10 minutes. Empty selects the highest published version when the workflow of the Application runs. A version published later does not upgrade the installed package by itself, so set `version` on each install and each upgrade. This is not the API line. | string | false |  |  
 parameters | Values for the parameters the crate declares in `_crate.cue`. The crate's `enabled` conditions read them, and a parameter the crate does not declare is refused. | map | false |  |  
 onlyLines | The only API lines to install, such as `["v2"]`. A line named here still installs only if the crate enables it. Do not set it together with `skipLines`. | []string | false |  |  
 skipLines | API lines to leave out. Every other line is left to the crate. Do not set it together with `onlyLines`. | []string | false |  |  
 auxiliary | If false, only the crate's definitions install, not its auxiliary objects. Unset installs them. | bool | false |  |  
 runtimeClusters | Clusters that receive the crate's runtime objects: those it marks `runtime`, and those with no mark unless it defaults them to `hub`. Hub objects and definitions stay on the hub. Without `runtimeClusters`, runtime objects go to every cluster, the hub included. See [runtimeClusters](#runtimeclusters-crate). | [runtimeClusters](#runtimeclusters-crate) | false |  |  

`namespace` is not a property. If you set it, admission rejects the Application. The definitions install into the namespace of this Application. That namespace must exist. On a managed cluster, a runtime object with no namespace also goes into this namespace, and the namespace must exist there too. KubeVela does not create it.

`placement` is the 1.12.0-alpha.3 spelling of `runtimeClusters`. It is still read until v1.13; do not set both. `lines` is refused, naming `onlyLines` and `skipLines`. An addon upgrade also sets `deprecatedLines`, which nobody writes by hand.

#### runtimeClusters (crate)

Set `clusters` or `clusterLabelSelector`. Do not set both. See [Crate Multi-Cluster Placement](../../platform-engineers/crate/crate-multicluster.md).

 Name | Description | Type | Required | Default | Immutable 
 ---- | ----------- | ---- | -------- | ------- | --------- 
 clusters | Names of the clusters, as `vela cluster list` shows them. The list must contain one or more names. `local` is the hub. | []string | false |  |  
 clusterLabelSelector | Cluster labels to match. All labels must match. An empty map `{}` matches every cluster, including `local`. | map[string]string | false |  |  
 allowEmpty | If true, the install succeeds when `clusterLabelSelector` matches no cluster. If false, the runtime step fails. A name in `clusters` that is not a cluster always fails. | bool | false | false |  

# helmchart postRender examples

The native `helmchart` component supports Kustomize post-rendering via
`options.postRender.kustomize`. Patches execute **after** Helm renders
manifests and **before** KubeVela stamps its ownership labels, so they
see the raw chart output and cannot accidentally remove KubeVela tracking
labels.

## Quick reference

```yaml
components:
  - type: helmchart
    properties:
      chart:
        source: podinfo
        repoURL: https://stefanprodan.github.io/podinfo
        version: "6.5.0"
      options:
        postRender:
          kustomize:
            patches:           # JSON 6902 or strategic-merge (recommended)
              - target:
                  kind: Deployment
                  name: podinfo
                patch: |
                  - op: add
                    path: /spec/template/spec/tolerations
                    value:
                      - key: node-role.kubernetes.io/control-plane
                        operator: Exists
                        effect: NoSchedule
            patchesStrategicMerge: [...]  # strategic-merge patches (see below)
            patchesJson6902: [...]        # RFC 6902 patches (deprecated; prefer patches)
            images: [...]                 # image tag/digest replacements
            replicas: [...]               # replica count overrides
```

## Patch types

### `patches` (recommended)

Handles both JSON 6902 operations and strategic-merge patches in one field.
Each entry needs an inline `patch` string. `target` is optional, since a
strategic-merge patch names its resource itself. File references via `path`
are not supported, because the patches run on an in-memory filesystem.

```yaml
patches:
  - target:
      kind: Deployment
      name: my-app
    patch: |
      - op: replace
        path: /spec/replicas
        value: 3
```

### `patchesStrategicMerge`

Each item is a map object shaped like the resource being patched. Kustomize
upstream has deprecated this field in favour of `patches`; a deprecation
advisory is emitted to the controller log but correctness is not affected.

If the chart sets `metadata.namespace` on its resources (many charts do), the
patch must set the same namespace, or Kustomize reports `no matches for Id`.
A `patches` entry with a `target` that leaves out `namespace` matches any
namespace.

```yaml
patchesStrategicMerge:
  - apiVersion: apps/v1
    kind: Deployment
    metadata:
      name: my-app
    spec:
      template:
        spec:
          containers:
            - name: my-app
              resources:
                requests:
                  cpu: 50m
```

### `images`

Replace container image names, tags, or digests without patching the
Deployment manifest by hand.

```yaml
images:
  - name: ghcr.io/my-org/my-app
    newTag: "v2.1.0"
  - name: ghcr.io/my-org/sidecar
    digest: sha256:abc123...
```

### `replicas`

Override replica counts by workload name.

```yaml
replicas:
  - name: my-app
    count: 3
```

## Ordering contract

```
Helm render → kustomize patches → KubeVela ownership labels
```

KubeVela's `app.oam.dev/*` labels are always stamped last. Patches that
set or remove labels on resources will not affect KubeVela's tracking labels
because those are applied in a separate pass after kustomize exits.

## Kustomize and CUE together

`postRender` also takes a `cue` template (see [cue/](./cue/README.md)). You can
set both. They run in this order:

1. KubeVela sets the release namespace on resources that have none.
2. `kustomize` patches.
3. The `cue` template, which sees the result of the Kustomize patches.
4. KubeVela's `app.oam.dev/*` and `owner.oam.dev/*` labels.

## Files in this folder

| File | Shows |
|---|---|
| [`patches-tolerations-resources.yaml`](./patches-tolerations-resources.yaml) | A toleration (JSON 6902) and resource requests (strategic merge) on a Deployment |
| [`image-replacement.yaml`](./image-replacement.yaml) | An image tag and replica count override |
| [`image-digest-pin.yaml`](./image-digest-pin.yaml) | Pinning the image to an immutable digest |
| [`sidecar-injection.yaml`](./sidecar-injection.yaml) | A sidecar container added by a strategic-merge patch with no `target` |
| [`labels-and-annotations.yaml`](./labels-and-annotations.yaml) | A label on every Deployment and Service, and a pod template annotation |

Apply any example with `kubectl apply -f <file>`. Examples in the same
namespace share the release name `podinfo`, and a release belongs to one
Application. Delete the previous example's Application before you apply the
next one, for example `kubectl delete -f sidecar-injection.yaml`.

# Helm registries for the `helmchart` component

A Helm registry holds the credentials for a private chart registry (JFrog
Artifactory, Harbor, Nexus, ChartMuseum, any OCI registry) once, for the whole
cluster. A `helmchart` component that pulls from the registry and sets no
`chart.auth` uses them automatically, so Applications don't need a
`chart.auth.secretRef` or a copy of the Secret in their namespace.

## Add a registry

```bash
# An OCI registry for two namespaces, password read from stdin
printf '%s' "$TOKEN" | vela helm registry add jfrog oci://acme.jfrog.io/helm \
  --username ci --password-stdin --namespaces team-a,team-b

# A Helm repository for every namespace, with a Secret you already created
# in vela-system (any format chart.auth accepts: basic-auth, dockerconfigjson,
# Opaque with username/password or token, TLS)
vela helm registry add charts https://charts.example.com --secret charts-creds --all-namespaces

vela helm registry list
vela helm registry delete jfrog
```

`--plain-http` (for an `oci://` registry without TLS) and
`--insecure-skip-tls-verify` are written into the Secret the command creates.

## Use it

Nothing to set in the Application:

```yaml
apiVersion: core.oam.dev/v1beta1
kind: Application
metadata:
  name: my-app
  namespace: team-a
spec:
  components:
    - name: my-app
      type: helmchart
      properties:
        chart:
          source: oci://acme.jfrog.io/helm/my-app
          version: "1.0.0"
```

## How a registry is picked

- The chart URL is its `oci://` source, its direct download URL, or the
  `repoURL` of a repository source.
- A registry matches when it has the same scheme and host (the default port
  counts as the same host) and its path is a whole-segment prefix of the chart
  URL. `oci://acme.jfrog.io/helm` matches `oci://acme.jfrog.io/helm/my-app`, not
  `oci://acme.jfrog.io/helm-private/my-app`.
- Only registries that allow the Application's namespace are considered. The
  longest match wins.
- `chart.auth.secretRef` on the component always wins over a registry.

## Notes

- Credentials never go to another host or scheme, so a chart on another
  registry is pulled without them.
- Registries live in the `vela-helm-registry` ConfigMap in `vela-system`, and
  their Secrets in `vela-system`. Only operators who can write there can add
  one.
- Changing a registry's Secret takes effect on the next pull. The chart cache is
  keyed by the credentials, so a cached chart is never served with old ones.
- `vela helm registry delete` removes a Secret only when the command created it.

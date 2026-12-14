<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/resources/readme/banner-dark.png">
    <img src="docs/resources/readme/banner-light.png" alt="KubeVela: Platform Engineering. Simplified." width="560">
  </picture>
</p>

<p align="center">
  The open-source toolkit for building your internal platform.<br>
  Define the building blocks once; teams compose applications and infrastructure from them.<br>
  KubeVela delivers and runs them on every cluster and cloud.
</p>

<p align="center">
  <a href="https://kubevela.io/docs/install">Install</a> ·
  <a href="https://kubevela.io/docs/quick-start">Quick start</a> ·
  <a href="https://kubevela.io/docs">Docs</a> ·
  <a href="https://kubevela.io/addons/catalog/">Addons</a> ·
  <a href="https://kubevela.io/blog">Blog</a> ·
  <a href="./COMMUNITY.md">Community</a>
</p>

<p align="center">
  <a href="https://github.com/kubevela/kubevela/releases"><img src="https://img.shields.io/github/v/release/kubevela/kubevela?style=flat-square" alt="Release"></a>
  <a href="https://github.com/kubevela/kubevela/actions/workflows/go.yml"><img src="https://github.com/kubevela/kubevela/actions/workflows/go.yml/badge.svg" alt="Go"></a>
  <a href="https://github.com/kubevela/kubevela/actions/workflows/e2e-test.yml"><img src="https://github.com/kubevela/kubevela/actions/workflows/e2e-test.yml/badge.svg" alt="E2E Test"></a>
  <a href="https://codecov.io/gh/kubevela/kubevela"><img src="https://codecov.io/gh/kubevela/kubevela/branch/master/graph/badge.svg" alt="codecov"></a>
  <br>
  <a href="https://scorecard.dev/viewer/?uri=github.com/kubevela/kubevela"><img src="https://api.securityscorecards.dev/projects/github.com/kubevela/kubevela/badge" alt="OpenSSF Scorecard"></a>
  <a href="https://bestpractices.coreinfrastructure.org/projects/4602"><img src="https://bestpractices.coreinfrastructure.org/projects/4602/badge" alt="OpenSSF Best Practices"></a>
  <a href="https://artifacthub.io/packages/search?repo=kubevela"><img src="https://img.shields.io/endpoint?url=https://artifacthub.io/badge/repository/kubevela" alt="Artifact Hub"></a>
  <a href="https://hub.docker.com/r/oamdev/vela-core"><img src="https://img.shields.io/docker/pulls/oamdev/vela-core" alt="Docker pulls"></a>
  <a href="./LICENSE"><img src="https://img.shields.io/github/license/kubevela/kubevela.svg?style=flat-square" alt="License"></a>
</p>

## What is KubeVela?

KubeVela is an application delivery control plane for Kubernetes. Changes come in from your CI, and KubeVela
renders, orchestrates, deploys and manages them across clusters, clouds and edge devices. You drive it through
its API, the `vela` CLI, VelaUX or GitOps, and extend it from the addon catalog.

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/resources/readme/what-is-kubevela-dark.png">
    <img src="docs/resources/readme/what-is-kubevela-light.png" alt="KubeVela takes changes from CI pipelines, renders, orchestrates, deploys and manages applications, and delivers them to Kubernetes clusters, clouds and edge devices." width="760">
  </picture>
</p>

## How it works

Platform teams write the building blocks once, as [definitions](https://kubevela.io/docs/platform-engineers/oam/x-definition)
in [CUE](https://cuelang.org/). Application teams compose them into an `Application`: what to run, how it
behaves, where it runs and how it rolls out, all in one manifest that follows the
[Open Application Model](https://oam.dev/).

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/resources/readme/application-model-dark.png">
    <img src="docs/resources/readme/application-model-light.png" alt="An Application manifest with its sources, components, traits, policies and workflow called out." width="700">
  </picture>
</p>


## Highlights

<table>
<tr>
<td width="50%" valign="top">

### 🧱 Your building blocks

Define sources, components, traits, policies and workflow steps once, in CUE or in Go with defkit.
[Test them](https://kubevela.io/docs/next/platform-engineers/cue/definition-testing/) with `vela def test`,
version them, and build new ones on top of old ones with inheritance.

&nbsp;

</td>
<td width="50%" valign="top">

### 🙋 Self-service for every team

Every block's parameters become an [OpenAPI schema](https://kubevela.io/docs/platform-engineers/openapi-v3-json-schema).
Teams fill in only those: in YAML, from the CLI, or in the form
[VelaUX](https://kubevela.io/velaux/getting-started/introduction/) draws for them.

&nbsp;

</td>
</tr>
<tr>
<td valign="top">

### 🚀 Delivery as code

[Workflows](https://kubevela.io/docs/end-user/workflow/overview) roll out step by step or as a DAG, with
approvals, conditions, notifications and `forEach` loops, driven from any CI or GitOps tool. No glue scripts.

&nbsp;

</td>
<td valign="top">

### 🌍 Deliver anywhere

One Application, [any number of clusters](https://kubevela.io/docs/case-studies/multi-cluster) and clouds,
with per-environment overrides and progressive rollout from test to production.

&nbsp;

</td>
</tr>
<tr>
<td valign="top">

### 🗄️ Infrastructure included

Databases, buckets and queues are components too, provisioned by
[Terraform](https://kubevela.io/terraform/getting-started/introduction/), Crossplane or cloud operators, and
wired to the services that use them with [sources](https://kubevela.io/docs/next/getting-started/sources/)
and [CEL expressions](https://kubevela.io/docs/next/end-user/cel-expressions/).

&nbsp;

</td>
<td valign="top">

### 💚 Health at a glance

Know whether every application is healthy, component by component and resource by resource, across every
cluster it runs on.

&nbsp;

</td>
</tr>
<tr>
<td valign="top">

### 🧩 Extend with addons

The [addon catalog](https://kubevela.io/addons/catalog/) and
[crates](https://kubevela.io/docs/next/platform-engineers/crate/intro/) bring new definitions into your
platform: GitOps, cloud resources, observability, AI, or capabilities of your own.

&nbsp;

</td>
<td valign="top">

### 🔐 Built for many tenants

[Definition restrictions](https://kubevela.io/docs/next/platform-engineers/auth/definition-restrictions/) and
quotas, signed Application identities and [configs as resources](https://kubevela.io/docs/next/reference/config-template/)
hold every team to what it's allowed to do.

&nbsp;

</td>
</tr>
</table>

## Getting started

<table>
<tr>
<td width="30%" valign="top" align="center">

### 1️⃣ Install

Get the `vela` CLI, then KubeVela on your cluster.

[Installation guide](https://kubevela.io/docs/install)

</td>
<td width="5%" align="center"><h3>➜</h3></td>
<td width="30%" valign="top" align="center">

### 2️⃣ Deploy

Ship your first Application and watch it roll out.

[Quick start](https://kubevela.io/docs/quick-start)

</td>
<td width="5%" align="center"><h3>➜</h3></td>
<td width="30%" valign="top" align="center">

### 3️⃣ Build

Write your own definitions and give your teams a platform.

[Core concepts](https://kubevela.io/docs/getting-started/core-concept)

</td>
</tr>
</table>

Or straight from a terminal:

```bash
# Install the vela CLI, then KubeVela into your current cluster
curl -fsSl https://kubevela.io/script/install.sh | bash
vela install

# Deploy your first Application: it rolls out to default, waits for your approval, then goes to prod
vela env init prod --namespace prod
vela up -f https://kubevela.io/example/applications/first-app.yaml
vela workflow resume first-vela-app
vela status first-vela-app
```

The full documentation lives on [kubevela.io](https://kubevela.io/docs).

## Community

KubeVela is a [Cloud Native Computing Foundation](https://www.cncf.io/) incubating project, built in the open by
people from many companies. Come and say hello: [COMMUNITY.md](./COMMUNITY.md) and the
[community repo](https://github.com/kubevela/community) have the rest.

<table>
<tr>
<td width="33%" valign="top">

### 💬 Chat on Slack

Join the [CNCF Slack](https://slack.cncf.io/) and say hello in [#kubevela](https://cloud-native.slack.com/archives/C01BLQ3HTJA).

&nbsp;

</td>
<td width="33%" valign="top">

### 🗣️ Discussions

Ask questions and share ideas in [GitHub Discussions](https://github.com/kubevela/kubevela/discussions).

&nbsp;

</td>
<td width="33%" valign="top">

### 📅 Community call

Third Thursday of every month, 08:00 Pacific. [Schedule and links](https://github.com/kubevela/community#community-meetings).

&nbsp;

</td>
</tr>
<tr>
<td width="33%" valign="top">

### 🌱 First contribution

Start with a [good first issue](https://github.com/kubevela/kubevela/labels/good%20first%20issue) or one marked [help wanted](https://github.com/kubevela/kubevela/labels/help%20wanted).

&nbsp;

</td>
<td width="33%" valign="top">

### 🎥 Watch

Talks, demos and call recordings on [YouTube](https://www.youtube.com/@KubeVela).

&nbsp;

</td>
<td width="33%" valign="top">

### 📣 Follow along

News and releases on [X](https://x.com/kubevela) and [LinkedIn](https://www.linkedin.com/company/kubevela).

&nbsp;

</td>
</tr>
</table>

## Contributing

We'd love your help, and every contribution counts. Code, docs, definitions, addons, bug reports, reviews,
answering someone's question in Slack, or just telling us what's missing: it all makes KubeVela better. You
don't need to be a Kubernetes expert to start, and nobody minds a first pull request that takes a few rounds.

**Where to start**

1. **Find something to work on.** Pick a [good first issue](https://github.com/kubevela/kubevela/labels/good%20first%20issue)
   or one marked [help wanted](https://github.com/kubevela/kubevela/labels/help%20wanted), or
   [open an issue](https://github.com/kubevela/kubevela/issues/new/choose) for something you've hit yourself.
   Comment to have it assigned to you before you start.
2. **Not sure where to start? Just ask.** Say hello in [#kubevela](https://cloud-native.slack.com/archives/C01BLQ3HTJA)
   on the [CNCF Slack](https://slack.cncf.io/) or in [GitHub Discussions](https://github.com/kubevela/kubevela/discussions),
   tell us what you're interested in, and we'll point you at something that fits.
3. **Set up and send it.** [CONTRIBUTING.md](./CONTRIBUTING.md) walks through the workflow (signed-off commits,
   tests, pull requests), and [`docs/development/`](./docs/development/README.md) covers running `vela-core` locally.

It doesn't have to be this repo, either. KubeVela is a family of projects, and they all welcome contributions:

| Repository | What it is |
| --- | --- |
| [kubevela/velaux](https://github.com/kubevela/velaux) | VelaUX, the web console (Go and React) |
| [kubevela/catalog](https://github.com/kubevela/catalog) | The addon catalog: Helm, Terraform, Crossplane, observability and more |
| [kubevela/workflow](https://github.com/kubevela/workflow) | The workflow engine, usable on its own as `WorkflowRun` |
| [kubevela/kubevela.github.io](https://github.com/kubevela/kubevela.github.io) | The docs and website at [kubevela.io](https://kubevela.io) |
| [kubevela/terraform-controller](https://github.com/kubevela/terraform-controller) | Terraform as Kubernetes resources, behind KubeVela's cloud components |
| [oam-dev/cluster-gateway](https://github.com/oam-dev/cluster-gateway) | The multi-cluster gateway KubeVela delivers through |
| [oam-dev/spec](https://github.com/oam-dev/spec) | The Open Application Model specification |
| [kubevela/community](https://github.com/kubevela/community) | Governance, membership, meetings and issue triage |

Helping to triage issues or joining a community call counts too.

## Security and conduct

<table>
<tr>
<td width="50%" valign="top">

### 🔒 Security

Found a vulnerability? Report it privately: see [SECURITY.md](./SECURITY.md) or email [cncf-kubevela-security@lists.cncf.io](mailto:cncf-kubevela-security@lists.cncf.io). Please don't open a public issue.

&nbsp;

</td>
<td width="50%" valign="top">

### 🤝 Code of Conduct

We follow the [CNCF Code of Conduct](https://github.com/cncf/foundation/blob/main/code-of-conduct.md) ([CODE_OF_CONDUCT.md](./CODE_OF_CONDUCT.md)). How decisions get made is in [GOVERNANCE.md](./GOVERNANCE.md).

&nbsp;

</td>
</tr>
</table>

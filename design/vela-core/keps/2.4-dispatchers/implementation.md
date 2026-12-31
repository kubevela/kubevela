# KEP-2.4: what is built

This is the build reference beside the [design](README.md). Component dispatch is a concept with a working prototype; nothing here is planned for a release.

## Status

| Part | Status |
| --- | --- |
| `Dispatcher` CR with `targetsTemplate`, `dispatchTemplate`, `statusMappingTemplate`, `healthOverrideTemplate` | Proposed. Not on upstream master and not on this branch |
| `--default-dispatcher` and step-level dispatcher overrides | Proposed |
| `DispatcherDefinition` CRD and topology schema registration | Proposed |
| OCM delivery (`ManifestWork` wrapping a Component) | Proposed |
| Delivering a signed Component and its payload Secret through cluster-gateway | Built, in Go, as the hub's own delivery ([KEP-2.3 implementation](../2.3-hub-controller/implementation.md)) |
| Delivering to the hub's own cluster | Built: the same path, with the hub's local cluster as the target. vela-agent runs inside vela-core there ([KEP-2.2 implementation](../2.2-spoke-controller/implementation.md)) |

## What stands in for a Dispatcher today

There is no Dispatcher object. The Application controller chooses between two Go implementations of one interface, `componentDelivery`, in `pkg/controller/core.oam.dev/v1beta1/application/component_delivery.go`:

```go
func (h *AppHandler) delivery() componentDelivery {
	if h.dispatchesComponents() {
		return dispatchedDelivery{h}
	}
	return inProcessDelivery{h}
}
```

| Implementation | Chosen when | Delivers |
| --- | --- | --- |
| `inProcessDelivery` | The Application has no `app.oam.dev/dispatch: component` annotation, or the `EnableComponentDispatch` gate is off | Rendered resources, applied by the hub through cluster-gateway, as upstream master does |
| `dispatchedDelivery` | The annotation is set and the gate is on | One signed `Component` and its payload Secret per component per placement, written through cluster-gateway to the target cluster |

The interface's methods are the points where the two differ: which traits render with the workload, whether a render sees the live workload, apply, health, PostDispatch, pruning on refresh, policy metadata, reading a placement's objects for component reads, re-signing, and handover. The render, the workflow and the Application's status are the same either way.

## How this meets the design

- The two-layer split in [Dispatchers Deliver Components](README.md#dispatchers-deliver-components) holds: packaging and signing are Go in the Application controller, and nothing a template could change is signed after the fact. Today the delivery layer is Go too, with cluster-gateway as the only transport.
- A CUE `dispatchTemplate` that wraps the Component and payload, as the design describes, would sit where `dispatchedDelivery` writes them. Its rule stands: it may wrap the pair, never change it, since vela-agent verifies what arrives.
- Status mapping needs no template for the built path: the hub reads `Component.status` straight back through cluster-gateway.

## Differences from the design

None: the README matches the code as built.

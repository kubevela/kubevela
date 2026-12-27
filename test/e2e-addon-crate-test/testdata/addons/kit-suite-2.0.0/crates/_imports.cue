// kit-suite 2.0.0 drops gadget-kit. Upgrading an install from 1.0.0 keeps
// crate-gadget-kit while an Application uses it, its lines deprecated, and
// garbage-collects it with everything it installed (definitions,
// WidgetClass-like line objects, the Gadget CRD and therefore every Gadget in
// the cluster) on the first render after none does.
imports: [{
	crate:    "widget-kit"
	registry: "e2e-crates"
	version:  "1.0.0"
}]

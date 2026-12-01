// The first entry keeps the 1.12.0-alpha.3 shape, a one-entry sources list,
// which is still read until v1.13.
imports: [{
	// No `registry`: the crate component gets no registry property, and the
	// fetch picks the sole configured crate registry (or the one named
	// "catalog" when several exist).
	crate: "widget-kit"
	sources: [{
		version: "1.0.0"
		// Ignored with a warning, as alpha.3 did: every enabled line installs
		// (v1 AND v2). Lines are narrowed in metadata.cue.
		versions: ["v1"]
	}]
}, {
	// Skipped entirely: no component is generated.
	crate:   "gadget-kit"
	enabled: false
	sources: [{registry: "e2e-crates", version: "1.0.0"}]
}]

// CUE that references parameter (not allowed in _imports.cue)

// _imports.cue is compiled as plain CUE with nothing else in scope, so a
// reference to parameter.* does not resolve.
imports: [{
	crate:    "widget-kit"
	registry: "e2e-crates"
	version:  parameter.crateVersion
}]

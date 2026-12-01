// A range: the crate fetch lists the published tags and installs the highest
// that matches, here 1.1.0 of 1.0.0, 1.1.0 and 1.2.0.
imports: [{
	crate: "widget-kit"
	sources: [{registry: "e2e-crates", version: ">=1.0.0 <1.2.0"}]
}]

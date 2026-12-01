// A crate from a Helm chart repository the addons are published to: the
// fetch lists the versions in its index and installs the highest that
// matches, here 1.1.0 of 1.0.0, 1.1.0 and 1.2.0.
imports: [{
	crate: "widget-kit"
	sources: [{registry: "e2e-addons", version: ">=1.0.0 <1.2.0"}]
}]

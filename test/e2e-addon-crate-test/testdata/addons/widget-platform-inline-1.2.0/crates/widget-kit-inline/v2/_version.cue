// widget-kit-inline 1.2.0 switches the v2 line off. Installing 1.2.0 over 1.0.0/1.1.0
// keeps the v2 tiers, their definitions marked deprecated, while an
// Application uses a v2 definition, and drops them from the owned Application
// on the first render after none does. The files stay in the artifact.
apiVersion: "v2"
enabled:    false

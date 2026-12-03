"ingress-1-20": {
	type: "trait"
	annotations: {}
	labels: {
		"definition.oam.dev/deprecated":              "true"
		"definition.oam.dev/permit-deprecated-usage": "true"
	}
	description: "Enable public web traffic for the component, the ingress API matches K8s v1.20+."
	attributes: {
		podDisruptive: false
		status: {
			customStatus: #"""
				let igs = context.outputs.ingress.status.loadBalancer.ingress
				if igs == _|_ {
				  message: "No loadBalancer found, visiting by using 'vela port-forward " + context.appName + "'\n"
				}
				if len(igs) > 0 {
				  let rules = context.outputs.ingress.spec.rules
				  host: *"" | string
				  if rules != _|_ if len(rules) > 0 if rules[0].host != _|_ {
					  host: rules[0].host
				  }
				  if igs[0].ip != _|_ {
					  message: "Visiting URL: " + host + ", IP: " + igs[0].ip
				  }
				  if igs[0].ip == _|_ {
					  message: "Visiting URL: " + host
				  }
				}
				"""#
			healthPolicy: #"""
				isHealth: len(context.outputs.service.spec.clusterIP) > 0
				"""#
		}
	}
}
template: {
	// trait template can have multiple outputs in one trait
	outputs: service: {
		apiVersion: "v1"
		kind:       "Service"
		metadata: name: context.name
		spec: {
			selector: "app.oam.dev/component": context.name
			ports: [
				for k, v in parameter.http {
					port:       v
					targetPort: v
				},
			]
		}
	}

	outputs: ingress: {
		apiVersion: "networking.k8s.io/v1"
		kind:       "Ingress"
		metadata: {
			name: context.name
			annotations: {
				"kubernetes.io/ingress.class": parameter.class
			}
		}
		spec: rules: [{
			host: parameter.domain
			http: paths: [
				for k, v in parameter.http {
					path:     k
					pathType: "ImplementationSpecific"
					backend: service: {
						name: context.name
						port: number: v
					}
				},
			]
		}]
	}

	parameter: {
		// +usage=Specify the domain you want to expose
		domain: string

		// +usage=Specify the mapping relationship between the http path and the workload port
		http: [string]: int

		// +usage=Specify the class of ingress to use
		class: *"nginx" | string
	}
}

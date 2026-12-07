import "strconv"

gateway: {
	type: "trait"
	annotations: {}
	labels: {}
	description: "Enable public web traffic for the component, the ingress API matches K8s v1.20+."
	attributes: {
		podDisruptive: false
		appliesToWorkloads: ["deployments.apps", "statefulsets.apps", "daemonsets.apps"]

		status: {
			customStatus: #"""
				_ingressMetaName: context.name + [if parameter.name != _|_ {"-" + parameter.name}, ""][0]
				_igList: [for i in context.outputs if (i.kind == "Ingress") && (i.metadata.name == _ingressMetaName) {i}]
				_igsList: [for ig in _igList if ig.status != _|_ if ig.status.loadBalancer != _|_ if ig.status.loadBalancer.ingress != _|_ for lb in ig.status.loadBalancer.ingress {lb}]
				_hosts: [for ig in _igList if ig.spec != _|_ if ig.spec.rules != _|_ for r in ig.spec.rules if r.host != _|_ {r.host}]
				if len(_igsList) == 0 {
				  message: "No loadBalancer found, visiting by using 'vela port-forward " + context.appName + "'\n"
				}
				if len(_igsList) > 0 {
				  _igs: _igsList[0]
				  if _igs.ip != _|_ {
				    if len(_hosts) > 0 {
				      message: "Visiting URL: " + _hosts[0] + ", IP: " + _igs.ip + "\n"
				    }
				    if len(_hosts) == 0 {
				      message: "Host not specified, visit the cluster or load balancer in front of the cluster, IP: " + _igs.ip + "\n"
				    }
				  }
				  if _igs.ip == _|_ {
				    if len(_hosts) > 0 {
				      message: "Visiting URL: " + _hosts[0] + "\n"
				    }
				    if len(_hosts) == 0 {
				      message: "Host not specified, visit the cluster or load balancer in front of the cluster\n"
				    }
				  }
				}
				"""#
			healthPolicy: #"""
				let nameSuffix = {
				  if parameter.name != _|_ { "-" + parameter.name }
				  if parameter.name == _|_ { "" }
				}
				let ingressMetaName = context.name + nameSuffix
				let igstat  = len([for i in context.outputs if (i.kind == "Ingress") && (i.metadata.name == ingressMetaName) {i}]) > 0
				isHealth: igstat
				"""#
		}
	}
}
template: {
	let nameSuffix = {
		if parameter.name != _|_ {"-" + parameter.name}
		if parameter.name == _|_ {""}
	}

	let serviceMetaName = {
		if (parameter.existingServiceName != _|_) {parameter.existingServiceName}
		if (parameter.existingServiceName == _|_) {context.name + nameSuffix}
	}

	if (parameter.existingServiceName == _|_) {
		let serviceOutputName = "service" + nameSuffix
		outputs: (serviceOutputName): {
			apiVersion: "v1"
			kind:       "Service"
			metadata: name: "\(serviceMetaName)"
			spec: {
				selector: "app.oam.dev/component": context.name
				ports: [
					for k, v in parameter.http {
						name:       "port-" + strconv.FormatInt(v, 10)
						port:       v
						targetPort: v
					},
				]
			}
		}
	}

	let ingressOutputName = "ingress" + nameSuffix
	let ingressMetaName = context.name + nameSuffix
	legacyAPI: context.clusterVersion.minor < 19

	outputs: (ingressOutputName): {
		if legacyAPI {
			apiVersion: "networking.k8s.io/v1beta1"
		}
		if !legacyAPI {
			apiVersion: "networking.k8s.io/v1"
		}
		kind: "Ingress"
		metadata: {
			name: "\(ingressMetaName)"
			annotations: {
				if !parameter.classInSpec {
					"kubernetes.io/ingress.class": parameter.class
				}
				if parameter.gatewayHost != _|_ {
					"ingress.controller/host": parameter.gatewayHost
				}
				if parameter.annotations != _|_ {
					for key, value in parameter.annotations {
						"\(key)": "\(value)"
					}
				}
			}
			labels: {
				if parameter.labels != _|_ {
					for key, value in parameter.labels {
						"\(key)": "\(value)"
					}
				}
			}
		}
		spec: {
			if parameter.classInSpec {
				ingressClassName: parameter.class
			}
			if parameter.secretName != _|_ {
				tls: [{
					hosts: [
						parameter.domain,
					]
					secretName: parameter.secretName
				}]
			}
			rules: [{
				if parameter.domain != _|_ {
					host: parameter.domain
				}
				http: paths: [
					for k, v in parameter.http {
						path:     k
						pathType: parameter.pathType
						backend: {
							if legacyAPI {
								serviceName: serviceMetaName
								servicePort: v
							}
							if !legacyAPI {
								service: {
									name: serviceMetaName
									port: number: v
								}
							}
						}
					},
				]
			}]
		}
	}

	parameter: {
		// +usage=Specify the domain you want to expose
		domain?: string

		// +usage=Specify the mapping relationship between the http path and the workload port
		http: [string]: int

		// +usage=Specify the class of ingress to use
		class: *"nginx" | string

		// +usage=Set ingress class in '.spec.ingressClassName' instead of 'kubernetes.io/ingress.class' annotation.
		// +ui:advanced
		classInSpec: *false | bool

		// +usage=Specify the secret name you want to quote to use tls.
		secretName?: string

		// +usage=Specify the host of the ingress gateway, which is used to generate the endpoints when the host is empty.
		// +ui:advanced
		gatewayHost?: string

		// +usage=Specify a unique name for this gateway, required to support multiple gateway traits on a component
		// +ui:advanced
		name?: string

		// +usage=Specify a pathType for the ingress rules, defaults to "ImplementationSpecific"
		// +ui:advanced
		pathType: *"ImplementationSpecific" | "Prefix" | "Exact"

		// +usage=Specify the annotations to be added to the ingress
		// +ui:advanced
		annotations?: [string]: string

		// +usage=Specify the labels to be added to the ingress
		// +ui:advanced
		labels?: [string]: string

		// +usage=If specified, use an existing Service rather than creating one
		// +ui:advanced
		existingServiceName?: string
	}
}

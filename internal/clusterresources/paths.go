// Package clusterresources describes the bundle layout shared by spec decoding and analysis.
package clusterresources

import (
	"strings"

	"github.com/replicatedhq/troubleshoot/pkg/constants"
)

// Paths gives the bundle location of each built-in kind, relative to cluster-resources.
var Paths = map[string]string{
	// Namespaced kinds have a directory containing one file per namespace.
	"configmap":             constants.CLUSTER_RESOURCES_CONFIGMAPS,
	"cronjob":               constants.CLUSTER_RESOURCES_CRONJOBS,
	"daemonset":             constants.CLUSTER_RESOURCES_DAEMONSETS,
	"deployment":            constants.CLUSTER_RESOURCES_DEPLOYMENTS,
	"endpoints":             constants.CLUSTER_RESOURCES_ENDPOINTS,
	"endpointslice":         constants.CLUSTER_RESOURCES_ENDPOINTSLICES,
	"event":                 constants.CLUSTER_RESOURCES_EVENTS,
	"ingress":               constants.CLUSTER_RESOURCES_INGRESS,
	"job":                   constants.CLUSTER_RESOURCES_JOBS,
	"lease":                 constants.CLUSTER_RESOURCES_LEASES,
	"limitrange":            constants.CLUSTER_RESOURCES_LIMITRANGES,
	"networkpolicy":         constants.CLUSTER_RESOURCES_NETWORK_POLICY,
	"persistentvolumeclaim": constants.CLUSTER_RESOURCES_PVCS,
	"pod":                   constants.CLUSTER_RESOURCES_PODS,
	"poddisruptionbudget":   constants.CLUSTER_RESOURCES_POD_DISRUPTION_BUDGETS,
	"pvc":                   constants.CLUSTER_RESOURCES_PVCS,
	"replicaset":            constants.CLUSTER_RESOURCES_REPLICASETS,
	"resourcequota":         constants.CLUSTER_RESOURCES_RESOURCE_QUOTA,
	"role":                  constants.CLUSTER_RESOURCES_ROLES,
	"rolebinding":           constants.CLUSTER_RESOURCES_ROLE_BINDINGS,
	"service":               constants.CLUSTER_RESOURCES_SERVICES,
	"serviceaccount":        constants.CLUSTER_RESOURCES_SERVICE_ACCOUNTS,
	"statefulset":           constants.CLUSTER_RESOURCES_STATEFULSETS,

	// Cluster-scoped kinds have a single file.
	"certificatesigningrequest":      constants.CLUSTER_RESOURCES_CERTIFICATE_SIGNING_REQUESTS + ".json",
	"clusterrole":                    constants.CLUSTER_RESOURCES_CLUSTER_ROLES + ".json",
	"clusterrolebinding":             constants.CLUSTER_RESOURCES_CLUSTER_ROLE_BINDINGS + ".json",
	"customresourcedefinition":       constants.CLUSTER_RESOURCES_CUSTOM_RESOURCE_DEFINITIONS + ".json",
	"ingressclass":                   constants.CLUSTER_RESOURCES_INGRESS_CLASS + ".json",
	"mutatingwebhookconfiguration":   constants.CLUSTER_RESOURCES_MUTATING_WEBHOOK_CONFIGURATIONS + ".json",
	"namespace":                      constants.CLUSTER_RESOURCES_NAMESPACES + ".json",
	"node":                           constants.CLUSTER_RESOURCES_NODES + ".json",
	"persistentvolume":               constants.CLUSTER_RESOURCES_PVS + ".json",
	"priorityclass":                  constants.CLUSTER_RESOURCES_PRIORITY_CLASS + ".json",
	"pv":                             constants.CLUSTER_RESOURCES_PVS + ".json",
	"storageclass":                   constants.CLUSTER_RESOURCES_STORAGE_CLASS + ".json",
	"validatingwebhookconfiguration": constants.CLUSTER_RESOURCES_VALIDATING_WEBHOOK_CONFIGURATIONS + ".json",
	"volumeattachment":               constants.CLUSTER_RESOURCES_VOLUME_ATTACHMENTS + ".json",
}

func IsClusterScoped(kind string) bool {
	return strings.HasSuffix(Paths[strings.ToLower(kind)], ".json")
}

package v1beta3

import (
	v1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/multitype"
)

// CollectorMeta contains metadata for collectors
type CollectorMeta struct {
	CollectorName string `json:"collectorName,omitempty" yaml:"collectorName,omitempty"`
	// +optional
	Exclude *multitype.BoolOrString `json:"exclude,omitempty" yaml:"exclude,omitempty"`
}

// Database represents database collectors (PostgreSQL, MySQL, Redis, MSSQL)
// In v1beta3, URI and TLS fields support valueFrom references
type Database struct {
	CollectorMeta `json:",inline" yaml:",inline"`
	// URI can be a literal value or reference to a Secret/ConfigMap
	URI StringOrValueFrom `json:"uri" yaml:"uri"`
	// Parameters for the database connection
	Parameters []string `json:"parameters,omitempty"`
	// TLS configuration with support for valueFrom references
	TLS *TLSParams `json:"tls,omitempty" yaml:"tls,omitempty"`
}

// RequiresClient reports whether converting this database collector needs a
// Kubernetes client to resolve a Secret or ConfigMap reference.
func (db *Database) RequiresClient() bool {
	if db == nil {
		return false
	}
	if requiresClient(db.URI) {
		return true
	}
	return db.TLS != nil && (requiresClient(db.TLS.CACert) || requiresClient(db.TLS.ClientCert) || requiresClient(db.TLS.ClientKey))
}

func requiresClient(value StringOrValueFrom) bool {
	return value.Value == nil && value.ValueFrom != nil && (value.ValueFrom.SecretKeyRef != nil || value.ValueFrom.ConfigMapKeyRef != nil)
}

// TLSParams contains TLS configuration
// In v1beta3, certificate fields support valueFrom references
type TLSParams struct {
	// SkipVerify disables TLS verification
	SkipVerify bool `json:"skipVerify,omitempty" yaml:"skipVerify,omitempty"`
	// Secret references a Kubernetes Secret containing TLS materials (v1beta2 compatibility)
	Secret *TLSSecret `json:"secret,omitempty" yaml:"secret,omitempty"`
	// CACert can be a literal value or reference to a Secret/ConfigMap
	CACert StringOrValueFrom `json:"cacert,omitempty" yaml:"cacert,omitempty"`
	// ClientCert can be a literal value or reference to a Secret/ConfigMap
	ClientCert StringOrValueFrom `json:"clientCert,omitempty" yaml:"clientCert,omitempty"`
	// ClientKey can be a literal value or reference to a Secret/ConfigMap
	ClientKey StringOrValueFrom `json:"clientKey,omitempty" yaml:"clientKey,omitempty"`
}

// TLSSecret references a Kubernetes Secret containing TLS materials
// Maintained for backward compatibility
type TLSSecret struct {
	Name      string `json:"name" yaml:"name"`
	Namespace string `json:"namespace" yaml:"namespace"`
}

// These sections have the same schema in both API versions.
type AfterCollection = v1beta2.AfterCollection
type Analyze = v1beta2.Analyze
type HostAnalyze = v1beta2.HostAnalyze
type HostCollect = v1beta2.HostCollect
type RemoteCollect = v1beta2.RemoteCollect

// Collect contains all collector definitions
type Collect struct {
	// Reuse existing collectors; the outer database fields take precedence
	// when the Kubernetes JSON serializer encodes or decodes this type.
	v1beta2.Collect `json:",inline"`
	// Database collectors with v1beta3 StringOrValueFrom support
	Postgres   *Database `json:"postgres,omitempty" yaml:"postgres,omitempty"`
	Mssql      *Database `json:"mssql,omitempty" yaml:"mssql,omitempty"`
	Mysql      *Database `json:"mysql,omitempty" yaml:"mysql,omitempty"`
	Redis      *Database `json:"redis,omitempty" yaml:"redis,omitempty"`
	ClickHouse *Database `json:"clickhouse,omitempty" yaml:"clickhouse,omitempty"`
}

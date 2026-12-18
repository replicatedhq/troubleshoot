package clusterresources

// License is the subset of a Replicated license stored in cluster-resources/license.json.
type License struct {
	LicenseID string `json:"licenseID" yaml:"licenseID"`
	AppSlug   string `json:"appSlug" yaml:"appSlug"`
	Endpoint  string `json:"endpoint,omitempty" yaml:"-"` // Untrusted when read back from an archive.
}

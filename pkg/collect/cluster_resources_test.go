package collect

import (
	"context"
	"crypto"
	"crypto/fips140"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	kotsv1beta2 "github.com/replicatedhq/kotskinds/apis/kots/v1beta2"
	kotscrypto "github.com/replicatedhq/kotskinds/pkg/crypto"
	"github.com/replicatedhq/troubleshoot/internal/clusterresources"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/client/troubleshootclientset/scheme"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v2"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	certificatesv1 "k8s.io/api/certificates/v1"
	v1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	policyv1beta1 "k8s.io/api/policy/v1beta1"
	storagev1 "k8s.io/api/storage/v1"
	apiextensionsv1beta1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1beta1"
	apixfake "k8s.io/apiextensions-apiserver/pkg/client/clientset/clientset/fake"
	kuberneteserrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	fakediscovery "k8s.io/client-go/discovery/fake"
	testdynamicclient "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	testclient "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func init() {
	apixfake.AddToScheme(scheme.Scheme)
}

func TestReplicatedLicense(t *testing.T) {
	// kotskinds uses a process-wide test key. Isolate it and exercise strict
	// FIPS enforcement, which Go selects at process startup.
	if os.Getenv("TROUBLESHOOT_LICENSE_TEST") == "" {
		for _, mode := range []string{"on", "only"} {
			t.Run(mode, func(t *testing.T) {
				cmd := exec.Command(os.Args[0], "-test.run=^TestReplicatedLicense$")
				cmd.Env = append(os.Environ(), "TROUBLESHOOT_LICENSE_TEST="+mode, "GODEBUG=fips140="+mode)
				output, err := cmd.CombinedOutput()
				require.NoError(t, err, "%s", output)
			})
		}
		return
	}
	require.Equal(t, os.Getenv("TROUBLESHOOT_LICENSE_TEST") == "only", fips140.Enforced())
	signLicense := testLicenseSigner(t)
	first := clusterresources.License{LicenseID: "license-id", AppSlug: "my-app", Endpoint: "https://updates.example.com"}
	signed := signLicense(first)
	secret := func(t *testing.T, namespace string, license kotsv1beta2.License) *corev1.Secret {
		t.Helper()
		raw, err := json.Marshal(license)
		require.NoError(t, err)
		config, err := yaml.Marshal(map[string]string{"license": string(raw)})
		require.NoError(t, err)
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "replicated", Namespace: namespace},
			Data:       map[string][]byte{"config.yaml": config},
		}
	}
	var outer kotscrypto.OuterSignature
	require.NoError(t, json.Unmarshal(signed.Spec.Signature, &outer))
	outer.LicenseData = []byte(strings.Replace(string(outer.LicenseData), "updates.example.com", "other.example.com", 1))
	tampered, err := json.Marshal(outer)
	require.NoError(t, err)
	const verified = `{"licenseID":"license-id","appSlug":"my-app","endpoint":"https://updates.example.com"}`
	const legacy = `{"licenseID":"license-id","appSlug":"my-app"}`
	for _, tt := range []struct {
		name, endpoint string
		signature      []byte
		want           string
	}{
		{"signed", signed.Spec.Endpoint, signed.Spec.Signature, verified},
		{"modified outer endpoint", "https://other.example.com", signed.Spec.Signature, verified},
		{"modified signed payload", "https://other.example.com", tampered, legacy},
		{"invalid signature", signed.Spec.Endpoint, []byte("invalid"), legacy},
		{"missing endpoint", "", nil, legacy},
	} {
		t.Run(tt.name, func(t *testing.T) {
			license := signed
			license.Spec.Endpoint = tt.endpoint
			license.Spec.Signature = tt.signature
			client := testclient.NewClientset(secret(t, "app", license))
			data, err := json.Marshal(replicatedLicense(t.Context(), client, []string{"other", "app"}, LicenseSelector{}))
			require.NoError(t, err)
			require.JSONEq(t, tt.want, string(data))
		})
	}

	second := clusterresources.License{LicenseID: "other-id", AppSlug: "other-app", Endpoint: "https://other.example.com"}
	third := clusterresources.License{LicenseID: "third-id", AppSlug: second.AppSlug, Endpoint: "https://third.example.com"}
	client := testclient.NewClientset(
		secret(t, "incomplete", kotsv1beta2.License{Spec: kotsv1beta2.LicenseSpec{LicenseID: "incomplete"}}),
		secret(t, "alpha", signed),
		secret(t, "beta", signLicense(second)),
		secret(t, "gamma", signLicense(third)),
	)
	for _, tt := range []struct {
		name     string
		selector LicenseSelector
		want     clusterresources.License
	}{
		{"no flags select first license", LicenseSelector{}, first},
		{"ID selects later namespace", LicenseSelector{LicenseID: second.LicenseID}, second},
		{"slug selects later namespace", LicenseSelector{AppSlug: second.AppSlug}, second},
		{"ID takes precedence over slug", LicenseSelector{LicenseID: second.LicenseID, AppSlug: first.AppSlug}, second},
		{"later ID wins over same slug", LicenseSelector{LicenseID: third.LicenseID, AppSlug: second.AppSlug}, third},
		{"unknown ID falls back to first matching slug", LicenseSelector{LicenseID: "unknown", AppSlug: second.AppSlug}, second},
		{"unknown ID falls back to first license", LicenseSelector{LicenseID: "unknown"}, first},
		{"unknown slug falls back to first license", LicenseSelector{AppSlug: "unknown"}, first},
		{"neither matches", LicenseSelector{LicenseID: "unknown", AppSlug: "unknown"}, first},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := replicatedLicense(t.Context(), client, []string{"missing", "incomplete", "alpha", "beta", "gamma"}, tt.selector)
			require.Equal(t, tt.want, got)
		})
	}

	// A decodable v1 key signature is enough to reach the legacy MD5
	// verifier, which panics before comparing any signature in strict mode.
	signed.APIVersion = "kots.io/v1beta1"
	raw, err := json.Marshal(signed)
	require.NoError(t, err)
	metadata, err := json.Marshal(bundleLicenseMetadata(raw))
	require.NoError(t, err)
	require.JSONEq(t, legacy, string(metadata))
}

// Sign synthetic license data so the test doesn't need a customer license.
func testLicenseSigner(t *testing.T) func(clusterresources.License) kotsv1beta2.License {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	require.NoError(t, err)
	public := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
	require.NoError(t, kotscrypto.SetCustomPublicKeyRSA(string(public)))
	t.Cleanup(kotscrypto.ResetCustomPublicKeyRSA)

	sign := func(data []byte) []byte {
		sum := sha256.Sum256(data)
		sig, err := rsa.SignPSS(rand.Reader, key, crypto.SHA256, sum[:], &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
		require.NoError(t, err)
		return sig
	}
	marshal := func(v any) []byte {
		data, err := json.Marshal(v)
		require.NoError(t, err)
		return data
	}
	return func(metadata clusterresources.License) kotsv1beta2.License {
		license := kotsv1beta2.License{
			TypeMeta: metav1.TypeMeta{APIVersion: "kots.io/v1beta2", Kind: "License"},
			Spec: kotsv1beta2.LicenseSpec{
				LicenseID: metadata.LicenseID, AppSlug: metadata.AppSlug, Endpoint: metadata.Endpoint,
				CustomerName: "excluded from bundle metadata",
			},
		}
		data := marshal(license)
		license.Spec.Signature = marshal(kotscrypto.OuterSignature{
			LicenseData: data,
			InnerSignature: marshal(kotscrypto.InnerSignature{
				PublicKey:          string(public),
				KeySignature:       marshal(kotscrypto.KeySignature{Signature: []byte("legacy")}),
				V2KeySignature:     marshal(kotscrypto.KeySignature{Signature: sign(public)}),
				V2LicenseSignature: sign(data),
			}),
		})
		return license
	}
}

func TestImagePullSecrets(t *testing.T) {
	secret := func(namespace, name, config string) *corev1.Secret {
		return &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
			Type:       corev1.SecretTypeDockerConfigJson,
			Data:       map[string][]byte{corev1.DockerConfigJsonKey: []byte(config)},
		}
	}
	encode := base64.StdEncoding.EncodeToString
	client := testclient.NewClientset(
		secret("app", "pull", fmt.Sprintf(`{"auths":{
			"one.example":{"auth":%q},
			"two.example:5000":{"auth":%q},
			"three.example":{"username":"carol","password":"secret-password"},
			"four.example":{"auth":%q},
			"wrong-type.example":{"username":42},
			"bad.example":{"auth":"invalid-base64!"}
		}}`, encode([]byte("alice:secret:password")), encode([]byte("bob:another-password")), base64.RawStdEncoding.EncodeToString([]byte("frank:password")))),
		secret("other", "pull", fmt.Sprintf(`{"auths":{"one.example":{"auth":%q}}}`, encode([]byte("dave:password")))),
		secret("app", "malformed", fmt.Sprintf(`{"auths":{"host.example":{"auth":%q}}}`, encode([]byte("private-token")))),
		secret("app", "broken", `{"auths":`),
		secret("app", "empty", `{"auths":{}}`),
	)

	files, errs := imagePullSecrets(t.Context(), client, []string{"app", "other"})
	require.Len(t, files, 2)
	assert.JSONEq(t, `{"one.example":"alice","two.example:5000":"bob","three.example":"carol","four.example":"frank"}`, string(files["app/pull.json"]))
	assert.JSONEq(t, `{"one.example":"dave"}`, string(files["other/pull.json"]))
	require.Len(t, errs, 4)
	assert.Contains(t, errs, "app/broken")
	assert.Contains(t, errs, "app/pull/bad.example")
	assert.Contains(t, errs, "app/pull/wrong-type.example")
	assert.Contains(t, errs, "app/malformed/host.example")
	for _, message := range errs {
		assert.NotContains(t, message, "private-token")
		assert.NotContains(t, message, encode([]byte("private-token")))
		assert.NotContains(t, message, "invalid-base64!")
	}
}

func TestImagePullSecretsIgnoreEmptyCredentials(t *testing.T) {
	client := testclient.NewClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "app", Name: "pull"},
		Type:       corev1.SecretTypeDockerConfigJson,
		Data: map[string][]byte{
			corev1.DockerConfigJsonKey: []byte(`{
				"auths": {
					"valid.example": {"auth":"Ym9iOnB3"},
					"empty.example": {},
					"blank.example": {"auth":"Og=="},
					"password.example": {"password":"private-password"},
					"encoded.example": {"auth":"OnB3"}
				},
				"credsStore": "desktop"
			}`),
		},
	})

	files, errs := imagePullSecrets(t.Context(), client, []string{"app"})
	assert.JSONEq(t, `{"valid.example":"bob","password.example":"","encoded.example":""}`, string(files["app/pull.json"]))
	assert.Len(t, errs, 2)
	assert.Contains(t, errs, "app/pull/empty.example")
	assert.Contains(t, errs, "app/pull/blank.example")
}

func Test_ConfigMaps(t *testing.T) {
	tests := []struct {
		name           string
		configMapNames []string
		namespaces     []string
	}{
		{
			name:           "single namespace",
			configMapNames: []string{"default"},
			namespaces:     []string{"default"},
		},
		{
			name:           "multiple namespaces",
			configMapNames: []string{"default"},
			namespaces:     []string{"default", "test"},
		},
		{
			name:           "multiple in different namespaces",
			configMapNames: []string{"default", "test-cm"},
			namespaces:     []string{"default", "test"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := testclient.NewSimpleClientset()
			ctx := context.Background()
			err := createConfigMaps(client, tt.configMapNames, tt.namespaces)
			assert.NoError(t, err)

			configMaps, _ := configMaps(ctx, client, tt.namespaces)
			assert.Equal(t, len(tt.namespaces), len(configMaps))

			for _, ns := range tt.namespaces {
				assert.NotEmpty(t, configMaps[ns+".json"])
				var configmapList corev1.ConfigMapList
				err := json.Unmarshal(configMaps[ns+".json"], &configmapList)
				assert.NoError(t, err)
				// Ensure the ConfigMap names match those in the list
				assert.Equal(t, len(configmapList.Items), len(tt.configMapNames))
				for _, cm := range configmapList.Items {
					assert.Contains(t, tt.configMapNames, cm.ObjectMeta.Name)
				}
			}
		})
	}
}

func createConfigMaps(client kubernetes.Interface, configMapNames []string, namespaces []string) error {
	for _, ns := range namespaces {
		for _, cmName := range configMapNames {
			_, err := client.CoreV1().ConfigMaps(ns).Create(context.Background(), &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name: cmName,
				},
			}, metav1.CreateOptions{})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func Test_VolumeAttachments(t *testing.T) {
	tests := []struct {
		name                  string
		volumeAttachmentNames []string
	}{
		{
			name:                  "single volume attachment",
			volumeAttachmentNames: []string{"default"},
		},

		{
			name:                  "multiple volume attachments",
			volumeAttachmentNames: []string{"default", "test"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := testclient.NewSimpleClientset()
			ctx := context.Background()
			err := createTestVolumeAttachments(client, tt.volumeAttachmentNames)
			assert.NoError(t, err)

			volumeAttachments, _ := volumeAttachments(ctx, client)
			assert.NotEmpty(t, volumeAttachments)
			var volumeAttachmentList storagev1.VolumeAttachmentList
			err = json.Unmarshal(volumeAttachments, &volumeAttachmentList)
			assert.NoError(t, err)
			// Ensure the VolumeAttachment names match those in the list
			assert.Equal(t, len(volumeAttachmentList.Items), len(tt.volumeAttachmentNames))
			for _, va := range volumeAttachmentList.Items {
				assert.Contains(t, tt.volumeAttachmentNames, va.ObjectMeta.Name)
			}
		})
	}
}

func createTestVolumeAttachments(client kubernetes.Interface, volumeAttachmentNames []string) error {
	for _, vaName := range volumeAttachmentNames {
		_, err := client.StorageV1().VolumeAttachments().Create(context.Background(), &storagev1.VolumeAttachment{
			ObjectMeta: metav1.ObjectMeta{
				Name: vaName,
			},
		}, metav1.CreateOptions{})
		if err != nil {
			return err
		}
	}
	return nil
}

func Test_Leases(t *testing.T) {
	tests := []struct {
		name       string
		leaseNames []string
		namespaces []string
	}{
		{
			name:       "single namespace",
			leaseNames: []string{"default"},
			namespaces: []string{"default"},
		},
		{
			name:       "multiple namespaces",
			leaseNames: []string{"default"},
			namespaces: []string{"default", "test"},
		},
		{
			name:       "multiple in different namespaces",
			leaseNames: []string{"default", "test-lease"},
			namespaces: []string{"default", "test"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := testclient.NewSimpleClientset()
			ctx := context.Background()
			err := createTestLeases(client, tt.leaseNames, tt.namespaces)
			assert.NoError(t, err)

			leases, _ := leases(ctx, client, tt.namespaces)
			assert.Equal(t, len(tt.namespaces), len(leases))

			for _, ns := range tt.namespaces {
				assert.NotEmpty(t, leases[ns+".json"])
				var leaseList v1.LeaseList
				err := json.Unmarshal(leases[ns+".json"], &leaseList)
				assert.NoError(t, err)
				// Ensure the Lease names match those in the list
				assert.Equal(t, len(leaseList.Items), len(tt.leaseNames))
				for _, lease := range leaseList.Items {
					assert.Contains(t, tt.leaseNames, lease.ObjectMeta.Name)
				}
			}
		})
	}
}

func createTestLeases(client kubernetes.Interface, leaseNames []string, namespaces []string) error {
	for _, ns := range namespaces {
		for _, leaseName := range leaseNames {
			_, err := client.CoordinationV1().Leases(ns).Create(context.Background(), &v1.Lease{
				ObjectMeta: metav1.ObjectMeta{
					Name: leaseName,
				},
			}, metav1.CreateOptions{})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func Test_ServiceAccounts(t *testing.T) {
	tests := []struct {
		name                string
		serviceAccountNames []string
		namespaces          []string
	}{
		{
			name:                "single namespace",
			serviceAccountNames: []string{"default"},
			namespaces:          []string{"default"},
		},
		{
			name:                "multiple namespaces",
			serviceAccountNames: []string{"default"},
			namespaces:          []string{"default", "test"},
		},
		{
			name:                "multiple in different namespaces",
			serviceAccountNames: []string{"default", "test-sa"},
			namespaces:          []string{"default", "test"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := testclient.NewSimpleClientset()
			ctx := context.Background()
			err := createTestServiceAccounts(client, tt.serviceAccountNames, tt.namespaces)
			assert.NoError(t, err)

			servicesAccounts, _ := serviceAccounts(ctx, client, tt.namespaces)
			assert.Equal(t, len(tt.namespaces), len(servicesAccounts))

			for _, ns := range tt.namespaces {
				assert.NotEmpty(t, servicesAccounts[ns+".json"])
				var serviceAccountList corev1.ServiceAccountList
				err := json.Unmarshal(servicesAccounts[ns+".json"], &serviceAccountList)
				assert.NoError(t, err)
				// Ensure the ServiceAccount names match those in the list
				assert.Equal(t, len(serviceAccountList.Items), len(tt.serviceAccountNames))
				for _, sa := range serviceAccountList.Items {
					assert.Contains(t, tt.serviceAccountNames, sa.ObjectMeta.Name)
				}
			}
		})
	}
}

func createTestServiceAccounts(client kubernetes.Interface, serviceAccountNames []string, namespaces []string) error {
	for _, ns := range namespaces {
		for _, saName := range serviceAccountNames {
			_, err := client.CoreV1().ServiceAccounts(ns).Create(context.Background(), &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name: saName,
				},
			}, metav1.CreateOptions{})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func Test_SelectCRDVersionByPriority(t *testing.T) {
	assert.Equal(t, "v1alpha3", selectCRDVersionByPriority([]string{"v1alpha2", "v1alpha3"}))
	assert.Equal(t, "v1alpha3", selectCRDVersionByPriority([]string{"v1alpha3", "v1alpha2"}))
	assert.Equal(t, "v1", selectCRDVersionByPriority([]string{"v1alpha2", "v1alpha3", "v1"}))
	assert.Equal(t, "v1", selectCRDVersionByPriority([]string{"v1", "v1alpha2", "v1alpha3"}))
}

func TestClusterResources_Merge(t *testing.T) {
	tests := []struct {
		name       string
		Collectors []troubleshootv1beta2.Collect
		want       *CollectClusterResources
	}{
		{
			name: "single cluster resources collector with multiple unique namespaces",
			Collectors: []troubleshootv1beta2.Collect{
				{
					ClusterResources: &troubleshootv1beta2.ClusterResources{
						CollectorMeta: troubleshootv1beta2.CollectorMeta{
							CollectorName: "collectorname",
						},
						Namespaces: []string{"hello", "hello2"},
					},
				},
			},
			want: &CollectClusterResources{
				Collector: &troubleshootv1beta2.ClusterResources{
					CollectorMeta: troubleshootv1beta2.CollectorMeta{
						CollectorName: "collectorname",
					},
					Namespaces: []string{"hello", "hello2"},
				},
			},
		},
		{
			name: "multiple cluster resources collectors with unique namespaces",
			Collectors: []troubleshootv1beta2.Collect{
				{
					ClusterResources: &troubleshootv1beta2.ClusterResources{
						CollectorMeta: troubleshootv1beta2.CollectorMeta{
							CollectorName: "collectorname",
						},
						Namespaces: []string{"hello"},
					},
				},
				{
					ClusterResources: &troubleshootv1beta2.ClusterResources{
						CollectorMeta: troubleshootv1beta2.CollectorMeta{
							CollectorName: "collectorname",
						},
						Namespaces: []string{"hello2"},
					},
				},
			},
			want: &CollectClusterResources{
				Collector: &troubleshootv1beta2.ClusterResources{
					CollectorMeta: troubleshootv1beta2.CollectorMeta{
						CollectorName: "collectorname",
					},
					Namespaces: []string{"hello", "hello2"},
				},
			},
		},
		{
			name: "multiple cluster resources collectors with duplicate namespaces",
			Collectors: []troubleshootv1beta2.Collect{
				{
					ClusterResources: &troubleshootv1beta2.ClusterResources{
						CollectorMeta: troubleshootv1beta2.CollectorMeta{
							CollectorName: "collectorname",
						},
						Namespaces: []string{"hello"},
					},
				},
				{
					ClusterResources: &troubleshootv1beta2.ClusterResources{
						CollectorMeta: troubleshootv1beta2.CollectorMeta{
							CollectorName: "collectorname",
						},
						Namespaces: []string{"hello2"},
					},
				},
				{
					ClusterResources: &troubleshootv1beta2.ClusterResources{
						CollectorMeta: troubleshootv1beta2.CollectorMeta{
							CollectorName: "collectorname",
						},
						Namespaces: []string{"hello"},
					},
				},
			},
			want: &CollectClusterResources{
				Collector: &troubleshootv1beta2.ClusterResources{
					CollectorMeta: troubleshootv1beta2.CollectorMeta{
						CollectorName: "collectorname",
					},
					Namespaces: []string{"hello", "hello2"},
				},
			},
		},
		{
			name: "multiple cluster resource collectors with a empty string namespace provided",
			Collectors: []troubleshootv1beta2.Collect{
				{
					ClusterResources: &troubleshootv1beta2.ClusterResources{
						CollectorMeta: troubleshootv1beta2.CollectorMeta{
							CollectorName: "collectorname",
						},
						Namespaces: []string{"hello"},
					},
				},
				{
					ClusterResources: &troubleshootv1beta2.ClusterResources{
						CollectorMeta: troubleshootv1beta2.CollectorMeta{
							CollectorName: "collectorname",
						},
						Namespaces: []string{"hello2"},
					},
				},
				{
					ClusterResources: &troubleshootv1beta2.ClusterResources{
						CollectorMeta: troubleshootv1beta2.CollectorMeta{
							CollectorName: "collectorname",
						},
						Namespaces: []string{""},
					},
				},
			},
			want: &CollectClusterResources{
				Collector: &troubleshootv1beta2.ClusterResources{
					CollectorMeta: troubleshootv1beta2.CollectorMeta{
						CollectorName: "collectorname",
					},
					Namespaces: nil,
				},
			},
		},
		{
			name: "multiple cluster resource collectors with a nil namespace provided",
			Collectors: []troubleshootv1beta2.Collect{
				{
					ClusterResources: &troubleshootv1beta2.ClusterResources{
						CollectorMeta: troubleshootv1beta2.CollectorMeta{
							CollectorName: "collectorname",
						},
						Namespaces: []string{"hello"},
					},
				},
				{
					ClusterResources: &troubleshootv1beta2.ClusterResources{
						CollectorMeta: troubleshootv1beta2.CollectorMeta{
							CollectorName: "collectorname",
						},
						Namespaces: []string{"hello2"},
					},
				},
				{
					ClusterResources: &troubleshootv1beta2.ClusterResources{
						CollectorMeta: troubleshootv1beta2.CollectorMeta{
							CollectorName: "collectorname",
						},
						Namespaces: nil,
					},
				},
			},
			want: &CollectClusterResources{
				Collector: &troubleshootv1beta2.ClusterResources{
					CollectorMeta: troubleshootv1beta2.CollectorMeta{
						CollectorName: "collectorname",
					},
					Namespaces: nil,
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := require.New(t)

			var mergedCollectors []Collector
			allCollectors := make(map[reflect.Type][]Collector)
			collectorType := reflect.TypeOf(CollectClusterResources{})

			for _, collector := range tt.Collectors {
				collectorInterface, _ := GetCollector(&collector, "", "", nil, nil, nil)
				if mergeCollector, ok := collectorInterface.(MergeableCollector); ok {
					allCollectors[collectorType] = append(allCollectors[collectorType], mergeCollector)
				}
			}

			for _, collectors := range allCollectors {
				if mergeCollector, ok := collectors[0].(MergeableCollector); ok {
					mergedCollectors, _ = mergeCollector.Merge(collectors)
				}
			}

			clusterResourceCollector, _ := mergedCollectors[0].(*CollectClusterResources)

			req.EqualValues(tt.want, clusterResourceCollector)
		})
	}
}

func TestCollectClusterResources_CustomResource(t *testing.T) {
	ctx := context.Background()

	// Register supportbundle troubleshoot CRD
	dat, err := os.ReadFile("../../config/crds/troubleshoot.sh_supportbundles.yaml")
	require.NoError(t, err)

	obj, _, err := scheme.Codecs.UniversalDeserializer().Decode(dat, nil, nil)
	require.NoError(t, err)
	apixClient := apixfake.NewSimpleClientset(obj)

	// Create a CR
	sbObject := troubleshootv1beta2.SupportBundle{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "supportbundle",
			Namespace: "default",
		},
		TypeMeta: metav1.TypeMeta{
			Kind:       "SupportBundle",
			APIVersion: "troubleshoot.sh/v1beta2",
		},
		Spec: troubleshootv1beta2.SupportBundleSpec{
			Collectors: []*troubleshootv1beta2.Collect{
				{
					ClusterResources: &troubleshootv1beta2.ClusterResources{},
				},
			},
		},
	}

	dynamicClient := testdynamicclient.NewSimpleDynamicClient(scheme.Scheme, &sbObject)

	// Fetch the CR from cluster
	res, errs := crsV1(ctx, dynamicClient, apixClient.ApiextensionsV1(), []string{"default"})
	assert.Empty(t, errs)
	require.Equal(t, 1, len(res))
	assert.Equal(t, fromJSON(t, res["supportbundles.troubleshoot.sh/default.json"]), sbObject)
}

func TestCollectClusterResources_CustomResource_NamespaceRoleFallback(t *testing.T) {
	ctx := context.Background()

	dat, err := os.ReadFile("../../config/crds/troubleshoot.sh_supportbundles.yaml")
	require.NoError(t, err)

	obj, _, err := scheme.Codecs.UniversalDeserializer().Decode(dat, nil, nil)
	require.NoError(t, err)

	v1beta1CRD := &apiextensionsv1beta1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name: "supportbundles.troubleshoot.sh",
		},
		Spec: apiextensionsv1beta1.CustomResourceDefinitionSpec{
			Group:   "troubleshoot.sh",
			Version: "v1beta2",
			Scope:   apiextensionsv1beta1.NamespaceScoped,
			Names: apiextensionsv1beta1.CustomResourceDefinitionNames{
				Plural: "supportbundles",
			},
		},
	}

	apixClient := apixfake.NewSimpleClientset(obj, v1beta1CRD)

	allowedSB := troubleshootv1beta2.SupportBundle{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "allowed-sb",
			Namespace: "allowed-ns",
		},
		TypeMeta: metav1.TypeMeta{
			Kind:       "SupportBundle",
			APIVersion: "troubleshoot.sh/v1beta2",
		},
	}
	otherSB := troubleshootv1beta2.SupportBundle{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "other-sb",
			Namespace: "unrequested-ns",
		},
		TypeMeta: metav1.TypeMeta{
			Kind:       "SupportBundle",
			APIVersion: "troubleshoot.sh/v1beta2",
		},
	}

	newLeastPrivilegeClient := func() *testdynamicclient.FakeDynamicClient {
		dyn := testdynamicclient.NewSimpleDynamicClient(scheme.Scheme, &allowedSB, &otherSB)
		dyn.PrependReactor("list", "supportbundles", func(action k8stesting.Action) (bool, runtime.Object, error) {
			ns := action.GetNamespace()
			if ns == "" || ns == "denied-ns" {
				return true, nil, kuberneteserrors.NewForbidden(
					schema.GroupResource{Group: "troubleshoot.sh", Resource: "supportbundles"},
					"",
					fmt.Errorf("cannot list supportbundles in namespace %q", ns),
				)
			}
			return false, nil, nil
		})
		return dyn
	}

	t.Run("crsV1 falls back to per-namespace lists on cluster Forbidden", func(t *testing.T) {
		dyn := newLeastPrivilegeClient()
		res, errs := crsV1(ctx, dyn, apixClient.ApiextensionsV1(), []string{"allowed-ns", "denied-ns"})

		require.Contains(t, res, "supportbundles.troubleshoot.sh/allowed-ns.json")
		assert.NotContains(t, res, "supportbundles.troubleshoot.sh/unrequested-ns.json")
		assert.Equal(t, allowedSB, fromJSON(t, res["supportbundles.troubleshoot.sh/allowed-ns.json"]))
		require.Len(t, errs, 1)
		assert.Contains(t, errs["supportbundles.troubleshoot.sh/denied-ns"], "forbidden")
	})

	t.Run("crsV1beta falls back to per-namespace lists on cluster Forbidden", func(t *testing.T) {
		dyn := newLeastPrivilegeClient()
		res, errs := crsV1beta(ctx, dyn, apixClient.ApiextensionsV1beta1(), []string{"allowed-ns", "denied-ns"})

		require.Contains(t, res, "supportbundles.troubleshoot.sh/allowed-ns.json")
		assert.Equal(t, allowedSB, fromJSON(t, res["supportbundles.troubleshoot.sh/allowed-ns.json"]))
		require.Len(t, errs, 1)
		assert.Contains(t, errs["supportbundles.troubleshoot.sh/denied-ns"], "forbidden")
	})

	t.Run("crsV1 records CRD-level error when no namespaces are resolved", func(t *testing.T) {
		dyn := newLeastPrivilegeClient()
		res, errs := crsV1(ctx, dyn, apixClient.ApiextensionsV1(), nil)

		assert.Empty(t, res)
		require.Len(t, errs, 1)
		assert.Contains(t, errs["supportbundles.troubleshoot.sh"], "forbidden")
	})
}

func fromJSON(t *testing.T, dat []byte) troubleshootv1beta2.SupportBundle {
	sb := []troubleshootv1beta2.SupportBundle{}
	err := json.Unmarshal(dat, &sb)
	require.NoError(t, err)
	require.Equal(t, 1, len(sb))
	return sb[0]
}

func Test_getPodDisruptionBudgets(t *testing.T) {
	tests := []struct {
		name       string
		pdbNames   []string
		namespaces []string
	}{
		{
			name:       "single namespace",
			pdbNames:   []string{"test-pdb"},
			namespaces: []string{"default"},
		},
		{
			name:       "multiple namespaces",
			pdbNames:   []string{"test-pdb"},
			namespaces: []string{"default", "test"},
		},
		{
			name:       "multiple pdbs in different namespaces",
			pdbNames:   []string{"test-pdb", "another-pdb"},
			namespaces: []string{"default", "test"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := testclient.NewClientset()
			ctx := context.Background()
			err := createTestPodDisruptionBudgets(client, tt.pdbNames, tt.namespaces)
			assert.NoError(t, err)

			fakeDiscovery, ok := client.Discovery().(*fakediscovery.FakeDiscovery)
			if !ok {
				t.Fatalf("could not convert Discovery() to *FakeDiscovery")
			}
			fakeDiscovery.Resources = []*metav1.APIResourceList{
				{
					GroupVersion: "policy/v1",
					APIResources: []metav1.APIResource{
						{
							Kind: "PodDisruptionBudget",
						},
					},
				},
			}

			pdbs, errors := getPodDisruptionBudgets(ctx, client, tt.namespaces)
			assert.Empty(t, errors)
			assert.Equal(t, len(tt.namespaces), len(pdbs))

			for _, ns := range tt.namespaces {
				assert.NotEmpty(t, pdbs[ns+".json"])
				var pdbList policyv1.PodDisruptionBudgetList
				err := json.Unmarshal(pdbs[ns+".json"], &pdbList)
				assert.NoError(t, err)
				assert.Equal(t, len(tt.pdbNames), len(pdbList.Items))
				for _, pdb := range pdbList.Items {
					assert.Contains(t, tt.pdbNames, pdb.ObjectMeta.Name)
				}
			}
		})
	}
}

func Test_getPodDisruptionBudgets_v1beta1(t *testing.T) {
	tests := []struct {
		name       string
		pdbNames   []string
		namespaces []string
	}{
		{
			name:       "single namespace v1beta1",
			pdbNames:   []string{"test-pdb-beta"},
			namespaces: []string{"default"},
		},
		{
			name:       "multiple namespaces v1beta1",
			pdbNames:   []string{"test-pdb-beta"},
			namespaces: []string{"default", "test"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := testclient.NewClientset()
			ctx := context.Background()
			err := createTestPodDisruptionBudgetsV1beta1(client, tt.pdbNames, tt.namespaces)
			assert.NoError(t, err)

			fakeDiscovery, ok := client.Discovery().(*fakediscovery.FakeDiscovery)
			if !ok {
				t.Fatalf("could not convert Discovery() to *FakeDiscovery")
			}
			// Mock discovery to only have v1beta1 PodDisruptionBudget
			fakeDiscovery.Resources = []*metav1.APIResourceList{
				{
					GroupVersion: "policy/v1beta1",
					APIResources: []metav1.APIResource{
						{
							Kind: "PodDisruptionBudget",
						},
					},
				},
			}

			pdbs, errors := getPodDisruptionBudgets(ctx, client, tt.namespaces)
			assert.Empty(t, errors)
			assert.Equal(t, len(tt.namespaces), len(pdbs))

			for _, ns := range tt.namespaces {
				assert.NotEmpty(t, pdbs[ns+".json"])
				var pdbList policyv1beta1.PodDisruptionBudgetList
				err := json.Unmarshal(pdbs[ns+".json"], &pdbList)
				assert.NoError(t, err)
				assert.Equal(t, len(tt.pdbNames), len(pdbList.Items))
				for _, pdb := range pdbList.Items {
					assert.Contains(t, tt.pdbNames, pdb.ObjectMeta.Name)
				}
			}
		})
	}
}

func createTestPodDisruptionBudgets(client kubernetes.Interface, pdbNames []string, namespaces []string) error {
	for _, ns := range namespaces {
		for _, pdbName := range pdbNames {
			minAvailable := intstr.FromInt32(1)
			_, err := client.PolicyV1().PodDisruptionBudgets(ns).Create(context.Background(), &policyv1.PodDisruptionBudget{
				ObjectMeta: metav1.ObjectMeta{
					Name: pdbName,
				},
				Spec: policyv1.PodDisruptionBudgetSpec{
					MinAvailable: &minAvailable,
					Selector: &metav1.LabelSelector{
						MatchLabels: map[string]string{
							"app": "test-app",
						},
					},
				},
			}, metav1.CreateOptions{})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func createTestPodDisruptionBudgetsV1beta1(client kubernetes.Interface, pdbNames []string, namespaces []string) error {
	for _, ns := range namespaces {
		for _, pdbName := range pdbNames {
			minAvailable := intstr.FromInt32(1)
			_, err := client.PolicyV1beta1().PodDisruptionBudgets(ns).Create(context.Background(), &policyv1beta1.PodDisruptionBudget{
				ObjectMeta: metav1.ObjectMeta{
					Name: pdbName,
				},
				Spec: policyv1beta1.PodDisruptionBudgetSpec{
					MinAvailable: &minAvailable,
					Selector: &metav1.LabelSelector{
						MatchLabels: map[string]string{
							"app": "test-app",
						},
					},
				},
			}, metav1.CreateOptions{})
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func Test_CertificateSigningRequests(t *testing.T) {
	tests := []struct {
		name     string
		csrNames []string
	}{
		{
			name:     "single certificate signing request",
			csrNames: []string{"test-csr"},
		},
		{
			name:     "multiple certificate signing requests",
			csrNames: []string{"test-csr-1", "test-csr-2", "test-csr-3"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := testclient.NewSimpleClientset()
			ctx := context.Background()
			err := createTestCertificateSigningRequests(client, tt.csrNames)
			assert.NoError(t, err)

			csrs, csrErrors := certificateSigningRequests(ctx, client)
			assert.Empty(t, csrErrors)
			assert.NotEmpty(t, csrs)

			var csrList certificatesv1.CertificateSigningRequestList
			err = json.Unmarshal(csrs, &csrList)
			assert.NoError(t, err)
			assert.Equal(t, len(tt.csrNames), len(csrList.Items))
			for _, csr := range csrList.Items {
				assert.Contains(t, tt.csrNames, csr.ObjectMeta.Name)
			}
		})
	}
}

func Test_CertificateSigningRequests_PermissionDenied(t *testing.T) {
	client := testclient.NewSimpleClientset()
	ctx := context.Background()

	// Add a reactor to simulate permission denied error
	client.PrependReactor("list", "certificatesigningrequests", func(action k8stesting.Action) (handled bool, ret runtime.Object, err error) {
		return true, nil, fmt.Errorf("certificatesigningrequests.certificates.k8s.io is forbidden: User \"system:serviceaccount:default:default\" cannot list resource \"certificatesigningrequests\" in API group \"certificates.k8s.io\" at the cluster scope")
	})

	csrs, csrErrors := certificateSigningRequests(ctx, client)

	// Verify fail-safe behavior: returns nil data + error string (not panic)
	assert.Nil(t, csrs)
	assert.NotEmpty(t, csrErrors)
	assert.Len(t, csrErrors, 1)
	// Verify the error is captured as a string
	assert.IsType(t, "", csrErrors[0])
	assert.Contains(t, csrErrors[0], "forbidden")
}

func createTestCertificateSigningRequests(client kubernetes.Interface, csrNames []string) error {
	for _, csrName := range csrNames {
		_, err := client.CertificatesV1().CertificateSigningRequests().Create(context.Background(), &certificatesv1.CertificateSigningRequest{
			ObjectMeta: metav1.ObjectMeta{
				Name: csrName,
			},
			Spec: certificatesv1.CertificateSigningRequestSpec{
				Request:    []byte("-----BEGIN CERTIFICATE REQUEST-----\ntest\n-----END CERTIFICATE REQUEST-----"),
				SignerName: "kubernetes.io/kube-apiserver-client",
				Usages:     []certificatesv1.KeyUsage{certificatesv1.UsageClientAuth},
			},
		}, metav1.CreateOptions{})
		if err != nil {
			return err
		}
	}
	return nil
}

func Test_ValidatingWebhookConfigurations(t *testing.T) {
	tests := []struct {
		name     string
		vwcNames []string
	}{
		{
			name:     "single validating webhook configuration",
			vwcNames: []string{"test-vwc"},
		},
		{
			name:     "multiple validating webhook configurations",
			vwcNames: []string{"vwc-1", "vwc-2", "vwc-3"},
		},
		{
			name:     "empty list",
			vwcNames: []string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := testclient.NewSimpleClientset()
			ctx := context.Background()
			err := createTestValidatingWebhookConfigurations(client, tt.vwcNames)
			require.NoError(t, err)

			data, errs := validatingWebhookConfigurations(ctx, client)
			assert.Empty(t, errs)
			assert.NotNil(t, data)

			var list admissionregistrationv1.ValidatingWebhookConfigurationList
			err = json.Unmarshal(data, &list)
			require.NoError(t, err)
			assert.Len(t, list.Items, len(tt.vwcNames))
			for _, item := range list.Items {
				assert.Contains(t, tt.vwcNames, item.Name)
			}
		})
	}
}

func Test_ValidatingWebhookConfigurations_PermissionDenied(t *testing.T) {
	client := testclient.NewSimpleClientset()
	ctx := context.Background()

	client.PrependReactor("list", "validatingwebhookconfigurations", func(action k8stesting.Action) (handled bool, ret runtime.Object, err error) {
		return true, nil, fmt.Errorf("validatingwebhookconfigurations.admissionregistration.k8s.io is forbidden: User \"system:serviceaccount:default:default\" cannot list resource \"validatingwebhookconfigurations\" in API group \"admissionregistration.k8s.io\" at the cluster scope")
	})

	data, errs := validatingWebhookConfigurations(ctx, client)

	assert.Nil(t, data)
	require.NotEmpty(t, errs)
	assert.Len(t, errs, 1)
	assert.Contains(t, errs[0], "forbidden")
}

func createTestValidatingWebhookConfigurations(client kubernetes.Interface, names []string) error {
	for _, name := range names {
		_, err := client.AdmissionregistrationV1().ValidatingWebhookConfigurations().Create(context.Background(), &admissionregistrationv1.ValidatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{
				Name: name,
			},
			Webhooks: []admissionregistrationv1.ValidatingWebhook{
				{
					Name: "test-webhook.example.com",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{
							Namespace: "default",
							Name:      "webhook-service",
						},
					},
					AdmissionReviewVersions: []string{"v1"},
				},
			},
		}, metav1.CreateOptions{})
		if err != nil {
			return err
		}
	}
	return nil
}

func Test_MutatingWebhookConfigurations(t *testing.T) {
	tests := []struct {
		name     string
		mwcNames []string
	}{
		{
			name:     "single mutating webhook configuration",
			mwcNames: []string{"test-mwc"},
		},
		{
			name:     "multiple mutating webhook configurations",
			mwcNames: []string{"mwc-1", "mwc-2"},
		},
		{
			name:     "empty list",
			mwcNames: []string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := testclient.NewSimpleClientset()
			ctx := context.Background()
			err := createTestMutatingWebhookConfigurations(client, tt.mwcNames)
			require.NoError(t, err)

			data, errs := mutatingWebhookConfigurations(ctx, client)
			assert.Empty(t, errs)
			assert.NotNil(t, data)

			var list admissionregistrationv1.MutatingWebhookConfigurationList
			err = json.Unmarshal(data, &list)
			require.NoError(t, err)
			assert.Len(t, list.Items, len(tt.mwcNames))
			for _, item := range list.Items {
				assert.Contains(t, tt.mwcNames, item.Name)
			}
		})
	}
}

func Test_MutatingWebhookConfigurations_PermissionDenied(t *testing.T) {
	client := testclient.NewSimpleClientset()
	ctx := context.Background()

	client.PrependReactor("list", "mutatingwebhookconfigurations", func(action k8stesting.Action) (handled bool, ret runtime.Object, err error) {
		return true, nil, fmt.Errorf("mutatingwebhookconfigurations.admissionregistration.k8s.io is forbidden: User \"system:serviceaccount:default:default\" cannot list resource \"mutatingwebhookconfigurations\" in API group \"admissionregistration.k8s.io\" at the cluster scope")
	})

	data, errs := mutatingWebhookConfigurations(ctx, client)

	assert.Nil(t, data)
	require.NotEmpty(t, errs)
	assert.Len(t, errs, 1)
	assert.Contains(t, errs[0], "forbidden")
}

func createTestMutatingWebhookConfigurations(client kubernetes.Interface, names []string) error {
	for _, name := range names {
		_, err := client.AdmissionregistrationV1().MutatingWebhookConfigurations().Create(context.Background(), &admissionregistrationv1.MutatingWebhookConfiguration{
			ObjectMeta: metav1.ObjectMeta{
				Name: name,
			},
			Webhooks: []admissionregistrationv1.MutatingWebhook{
				{
					Name: "test-mutating-webhook.example.com",
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						Service: &admissionregistrationv1.ServiceReference{
							Namespace: "default",
							Name:      "webhook-service",
						},
					},
					AdmissionReviewVersions: []string{"v1"},
				},
			},
		}, metav1.CreateOptions{})
		if err != nil {
			return err
		}
	}
	return nil
}

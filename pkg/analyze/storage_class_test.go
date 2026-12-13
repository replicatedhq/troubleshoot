package analyzer

import (
	"encoding/json"
	"fmt"
	"testing"

	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestAnalyzeStorageClass(t *testing.T) {
	outcomes := []*troubleshootv1beta2.Outcome{
		{
			Fail: &troubleshootv1beta2.SingleOutcome{
				Message: "no default storage class",
			},
		},
		{
			Pass: &troubleshootv1beta2.SingleOutcome{
				Message: "default storage class exists",
			},
		},
	}

	tests := []struct {
		name             string
		analyzer         *troubleshootv1beta2.StorageClass
		storageClassList *storagev1.StorageClassList
		expectResult     AnalyzeResult
	}{
		{
			name:     "default storage class found",
			analyzer: &troubleshootv1beta2.StorageClass{Outcomes: outcomes},
			storageClassList: &storagev1.StorageClassList{
				Items: []storagev1.StorageClass{
					{ObjectMeta: metav1.ObjectMeta{Name: "standard"}},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "local-path",
							Annotations: map[string]string{
								"storageclass.kubernetes.io/is-default-class": "true",
							},
						},
					},
				},
			},
			expectResult: AnalyzeResult{
				IsPass:  true,
				Title:   "Default Storage Class",
				Message: "default storage class exists",
				IconKey: "kubernetes_storage_class",
				IconURI: "https://troubleshoot.sh/images/analyzer-icons/storage-class.svg?w=12&h=12",
			},
		},
		{
			// Storage classes exist, but none is annotated as the default.
			name:     "no storage class marked default",
			analyzer: &troubleshootv1beta2.StorageClass{Outcomes: outcomes},
			storageClassList: &storagev1.StorageClassList{
				Items: []storagev1.StorageClass{
					// No annotations at all: must not count as the default.
					{ObjectMeta: metav1.ObjectMeta{Name: "standard"}},
					{
						ObjectMeta: metav1.ObjectMeta{
							Name: "fast",
							Annotations: map[string]string{
								"storageclass.kubernetes.io/is-default-class": "false",
							},
						},
					},
				},
			},
			expectResult: AnalyzeResult{
				IsFail:  true,
				Title:   "Default Storage Class",
				Message: "no default storage class",
				IconKey: "kubernetes_storage_class",
				IconURI: "https://troubleshoot.sh/images/analyzer-icons/storage-class.svg?w=12&h=12",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := json.Marshal(tt.storageClassList)
			require.NoError(t, err)

			getFile := func(path string) ([]byte, error) {
				if path != "cluster-resources/storage-classes.json" {
					return nil, fmt.Errorf("unexpected file %q", path)
				}
				return b, nil
			}

			a := AnalyzeStorageClass{analyzer: tt.analyzer}
			result, err := a.analyzeStorageClass(tt.analyzer, getFile)
			require.NoError(t, err)
			assert.Equal(t, tt.expectResult, *result)
		})
	}
}

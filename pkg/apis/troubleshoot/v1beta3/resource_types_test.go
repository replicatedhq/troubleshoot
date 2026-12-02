package v1beta3

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
)

func TestResourceListsDecodeV1Beta3Items(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, AddToScheme(scheme))
	decoder := serializer.NewCodecFactory(scheme).UniversalDeserializer()

	for _, tc := range []struct {
		kind string
		list runtime.Object
	}{
		{"AnalyzerList", &AnalyzerList{Items: []Analyzer{{}}}},
		{"CollectorList", &CollectorList{Items: []Collector{{}}}},
		{"HostCollectorList", &HostCollectorList{Items: []HostCollector{{}}}},
		{"HostPreflightList", &HostPreflightList{Items: []HostPreflight{{}}}},
		{"RedactorList", &RedactorList{Items: []Redactor{{}}}},
		{"RemoteCollectorList", &RemoteCollectorList{Items: []RemoteCollector{{}}}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			data := fmt.Appendf(nil, "apiVersion: troubleshoot.sh/v1beta3\nkind: %s\nitems:\n  - {}\n", tc.kind)
			obj, gvk, err := decoder.Decode(data, nil, nil)
			require.NoError(t, err)
			require.Equal(t, SchemeGroupVersion.WithKind(tc.kind), *gvk)
			tc.list.GetObjectKind().SetGroupVersionKind(*gvk)
			require.Equal(t, tc.list, obj)
			require.Equal(t, obj, obj.DeepCopyObject())
		})
	}
}

package preflight

import (
	"context"
	"fmt"
	"strings"

	analyzer "github.com/replicatedhq/troubleshoot/pkg/analyze"
	v2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	v3 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta3"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	"github.com/replicatedhq/troubleshoot/pkg/k8sutil"
	"github.com/replicatedhq/troubleshoot/pkg/loader"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/client-go/kubernetes"
)

func resolveReferencedPreflights(ctx context.Context, kinds *loader.TroubleshootKinds) ([]v2.Preflight, []*analyzer.AnalyzeResult, error) {
	if len(kinds.PreflightDocuments) == 0 {
		return kinds.PreflightsV1Beta2, nil, nil
	}

	kubeconfig := k8sutil.GetKubeconfig()
	namespace, _, err := kubeconfig.Namespace()
	if err != nil {
		return nil, nil, fmt.Errorf("read Kubernetes namespace: %w", err)
	}
	config, err := kubeconfig.ClientConfig()
	if err != nil {
		return nil, nil, fmt.Errorf("read Kubernetes client config: %w", err)
	}
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, nil, fmt.Errorf("create Kubernetes client: %w", err)
	}

	return resolvePreflightDocuments(ctx, kinds.PreflightDocuments, client, namespace)
}

func resolvePreflightDocuments(ctx context.Context, docs []loader.PreflightDocument, client kubernetes.Interface, namespace string) ([]v2.Preflight, []*analyzer.AnalyzeResult, error) {
	preflights := make([]resolvedPreflight, 0, len(docs))
	for _, doc := range docs {
		if doc.V1Beta2 != nil {
			preflights = append(preflights, resolvedPreflight{spec: *doc.V1Beta2})
			continue
		}
		resolved, err := resolvePreflightReferences(ctx, *doc.V1Beta3, client, namespace)
		if err != nil {
			return nil, nil, err
		}
		preflights = append(preflights, resolved)
	}
	resolved, results := applyReferenceFailures(preflights)
	return concatAppPreflights(resolved), results, nil
}

type databaseCheck struct {
	kind string
	name string
}

func newDatabaseCheck(kind, name string) databaseCheck {
	if name == "" {
		name = kind
	}
	return databaseCheck{kind: kind, name: name}
}

type databaseReferenceFailure struct {
	check   databaseCheck
	message string
	matched bool
}

type resolvedPreflight struct {
	spec     v2.Preflight
	failures []*databaseReferenceFailure
}

// resolvePreflightReferences produces a spec used only for execution. The
// original document still contains only references for dry-run and rendering.
func resolvePreflightReferences(ctx context.Context, spec v3.Preflight, client kubernetes.Interface, namespace string) (resolvedPreflight, error) {
	resolved := resolvedPreflight{spec: v2.Preflight{
		TypeMeta:   spec.TypeMeta,
		ObjectMeta: spec.ObjectMeta,
		Spec: v2.PreflightSpec{
			UploadResultsTo:  spec.Spec.UploadResultsTo,
			RemoteCollectors: spec.Spec.RemoteCollectors,
			Analyzers:        spec.Spec.Analyzers,
			Uri:              spec.Spec.Uri,
		},
	}}
	resolved.spec.APIVersion = constants.Troubleshootv1beta2Kind
	if spec.Namespace != "" {
		namespace = spec.Namespace
	}

	for _, collector := range spec.Spec.Collectors {
		if collector == nil {
			continue
		}
		converted, check, failure := resolvePreflightCollector(ctx, collector, client, namespace)
		if err := ctx.Err(); err != nil {
			return resolvedPreflight{}, err
		}
		if failure != "" {
			resolved.failures = append(resolved.failures, &databaseReferenceFailure{check: check, message: failure})
			continue
		}
		if converted != nil {
			resolved.spec.Spec.Collectors = append(resolved.spec.Spec.Collectors, converted)
		}
	}
	return resolved, nil
}

func applyReferenceFailures(preflights []resolvedPreflight) ([]v2.Preflight, []*analyzer.AnalyzeResult) {
	// Specs without an upload destination run together. An analyzer can live
	// in a different document from its collector within that group.
	sharedFailures := make(map[databaseCheck][]*databaseReferenceFailure)
	for _, preflight := range preflights {
		if preflight.spec.Spec.UploadResultsTo != "" {
			continue
		}
		for _, failure := range preflight.failures {
			sharedFailures[failure.check] = append(sharedFailures[failure.check], failure)
		}
	}

	resolved := make([]v2.Preflight, 0, len(preflights))
	var results []*analyzer.AnalyzeResult
	for _, preflight := range preflights {
		localFailures := make(map[databaseCheck][]*databaseReferenceFailure)
		for _, c := range preflight.spec.Spec.Collectors {
			// A usable local collector takes precedence over failures in other documents.
			kind, db := databaseField(c.Postgres, c.Mysql, c.Mssql, c.Redis, c.ClickHouse)
			if db != nil && !db.Exclude.BoolOrDefaultFalse() {
				localFailures[newDatabaseCheck(kind, db.CollectorName)] = nil
			}
		}
		for _, failure := range preflight.failures {
			localFailures[failure.check] = append(localFailures[failure.check], failure)
		}
		spec := preflight.spec
		spec.Spec.Analyzers = nil
		for _, checkSpec := range preflight.spec.Spec.Analyzers {
			if checkSpec == nil {
				continue
			}
			var failures []*databaseReferenceFailure
			kind, db := databaseField(checkSpec.Postgres, checkSpec.Mysql, checkSpec.Mssql, checkSpec.Redis, checkSpec.ClickHouse)
			if db != nil {
				check := newDatabaseCheck(kind, db.CollectorName)
				var local bool
				failures, local = localFailures[check]
				if !local && spec.Spec.UploadResultsTo == "" {
					failures = sharedFailures[check]
				}
			}
			if len(failures) == 0 {
				spec.Spec.Analyzers = append(spec.Spec.Analyzers, checkSpec)
				continue
			}
			for _, failure := range failures {
				failure.matched = true
			}
			if analyzer.GetExcludeFlag(checkSpec).BoolOrDefaultFalse() {
				continue
			}
			results = append(results, &analyzer.AnalyzeResult{
				IsFail:  true,
				Strict:  analyzer.GetStrictFlag(checkSpec),
				Title:   analyzer.GetAnalyzer(checkSpec).Title(),
				Message: failures[0].message,
			})
		}
		resolved = append(resolved, spec)
	}
	for _, preflight := range preflights {
		for _, failure := range preflight.failures {
			if !failure.matched {
				results = append(results, &analyzer.AnalyzeResult{
					IsFail:  true,
					Title:   failure.check.name,
					Message: failure.message,
				})
			}
		}
	}
	return resolved, results
}

func resolvePreflightCollector(ctx context.Context, collector *v3.Collect, client kubernetes.Interface, namespace string) (*v2.Collect, databaseCheck, string) {
	kind, database := databaseField(collector.Postgres, collector.Mysql, collector.Mssql, collector.Redis, collector.ClickHouse)
	var check databaseCheck
	if database != nil {
		check = newDatabaseCheck(kind, database.CollectorName)
		if database.Exclude.BoolOrDefaultFalse() {
			return nil, check, ""
		}
	}
	if database.RequiresClient() && kind != "postgres" {
		return nil, check, fmt.Sprintf("The %s preflight collector does not support database references.", kind)
	}
	converted, err := v3.ConvertCollector(ctx, collector, client, namespace)
	switch {
	case apierrors.IsForbidden(err):
		return nil, check, "Cannot read a PostgreSQL database reference. Grant the preflight identity permission to get the referenced Secret or ConfigMap."
	case err != nil:
		return nil, check, "Cannot read a PostgreSQL database reference. Verify the referenced namespace, resource name, and key."
	case kind == "postgres" && strings.TrimSpace(converted.Postgres.URI) == "":
		return nil, check, "The PostgreSQL connection URI is empty or invalid. Set uri or check the Secret or ConfigMap key in uri.valueFrom."
	}
	return converted, check, ""
}

// Collectors and analyzers share the same database kinds and default names.
func databaseField[T any](postgres, mysql, mssql, redis, clickhouse *T) (string, *T) {
	switch {
	case postgres != nil:
		return "postgres", postgres
	case mysql != nil:
		return "mysql", mysql
	case mssql != nil:
		return "mssql", mssql
	case redis != nil:
		return "redis", redis
	case clickhouse != nil:
		return "clickhouse", clickhouse
	default:
		return "", nil
	}
}

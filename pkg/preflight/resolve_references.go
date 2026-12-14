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
		for _, failure := range preflight.failures {
			localFailures[failure.check] = append(localFailures[failure.check], failure)
		}
		localCollectors := make(map[databaseCheck]bool)
		for _, collector := range preflight.spec.Spec.Collectors {
			// An excluded alternative produces no data for a local analyzer.
			if db, ok := v2.GetCollector(collector).(*v2.Database); ok && !db.Exclude.BoolOrDefaultFalse() {
				localCollectors[getResolvedDatabaseCheck(collector)] = true
			}
		}

		spec := preflight.spec
		spec.Spec.Analyzers = nil
		for _, checkSpec := range preflight.spec.Spec.Analyzers {
			if checkSpec == nil {
				continue
			}
			check := getDatabaseAnalyzerCheck(checkSpec)
			failures := localFailures[check]
			if len(failures) == 0 && spec.Spec.UploadResultsTo == "" && !localCollectors[check] {
				failures = sharedFailures[check]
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
	kind, database := getDatabaseCollector(collector)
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
		return nil, check, "The PostgreSQL connection URI is empty. Set uri or check the Secret or ConfigMap key in uri.valueFrom."
	}
	return converted, check, ""
}

func getDatabaseCollector(collector *v3.Collect) (string, *v3.Database) {
	switch {
	case collector.Postgres != nil:
		return "postgres", collector.Postgres
	case collector.Mysql != nil:
		return "mysql", collector.Mysql
	case collector.Mssql != nil:
		return "mssql", collector.Mssql
	case collector.Redis != nil:
		return "redis", collector.Redis
	case collector.ClickHouse != nil:
		return "clickhouse", collector.ClickHouse
	default:
		return "", nil
	}
}

func getDatabaseAnalyzerCheck(spec *v2.Analyze) databaseCheck {
	switch {
	case spec.Postgres != nil:
		return newDatabaseCheck("postgres", spec.Postgres.CollectorName)
	case spec.Mysql != nil:
		return newDatabaseCheck("mysql", spec.Mysql.CollectorName)
	case spec.Mssql != nil:
		return newDatabaseCheck("mssql", spec.Mssql.CollectorName)
	case spec.Redis != nil:
		return newDatabaseCheck("redis", spec.Redis.CollectorName)
	case spec.ClickHouse != nil:
		return newDatabaseCheck("clickhouse", spec.ClickHouse.CollectorName)
	default:
		return databaseCheck{}
	}
}

func getResolvedDatabaseCheck(collector *v2.Collect) databaseCheck {
	if collector == nil {
		return databaseCheck{}
	}
	switch {
	case collector.Postgres != nil:
		return newDatabaseCheck("postgres", collector.Postgres.CollectorName)
	case collector.Mysql != nil:
		return newDatabaseCheck("mysql", collector.Mysql.CollectorName)
	case collector.Mssql != nil:
		return newDatabaseCheck("mssql", collector.Mssql.CollectorName)
	case collector.Redis != nil:
		return newDatabaseCheck("redis", collector.Redis.CollectorName)
	case collector.ClickHouse != nil:
		return newDatabaseCheck("clickhouse", collector.ClickHouse.CollectorName)
	default:
		return databaseCheck{}
	}
}

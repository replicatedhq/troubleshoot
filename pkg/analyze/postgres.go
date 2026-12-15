package analyzer

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/pkg/errors"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/collect"
)

type AnalyzePostgres struct {
	analyzer *troubleshootv1beta2.DatabaseAnalyze
}

func (a *AnalyzePostgres) Title() string {
	title := a.analyzer.CheckName
	if title == "" {
		title = a.collectorName()
	}

	return title
}

func (a *AnalyzePostgres) IsExcluded() (bool, error) {
	return isExcluded(a.analyzer.Exclude)
}

func (a *AnalyzePostgres) Analyze(getFile getCollectedFileContents, findFiles getChildCollectedFileContents) ([]*AnalyzeResult, error) {
	result, err := a.analyzePostgres(a.analyzer, getFile)
	if err != nil {
		return nil, err
	}
	result.Strict = a.analyzer.Strict.BoolOrDefaultFalse()
	return []*AnalyzeResult{result}, nil
}

func (a *AnalyzePostgres) collectorName() string {
	collectorName := a.analyzer.CollectorName
	if collectorName == "" {
		collectorName = "postgres"
	}

	return collectorName
}

func (a *AnalyzePostgres) analyzePostgres(analyzer *troubleshootv1beta2.DatabaseAnalyze, getCollectedFileContents func(string) ([]byte, error)) (*AnalyzeResult, error) {
	fullPath := path.Join("postgres", fmt.Sprintf("%s.json", a.collectorName()))

	collected, err := getCollectedFileContents(fullPath)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to read collected file name: %s", fullPath)
	}

	databaseConnection := collect.DatabaseConnection{}
	if err := json.Unmarshal(collected, &databaseConnection); err != nil {
		return nil, errors.Wrap(err, "failed to unmarshal databased connection result")
	}

	result := &AnalyzeResult{
		Title:   a.Title(),
		IconKey: "kubernetes_postgres_analyze",
		IconURI: "https://troubleshoot.sh/images/analyzer-icons/postgres-analyze.svg",
	}

	// The collector returns an empty version on a connection error and
	// "Unknown" when it cannot parse the server's version string.
	missingVersion := databaseConnection.Version == "" || databaseConnection.Version == "Unknown"
	versionUnavailable := false
	for _, outcome := range analyzer.Outcomes {
		condition := cmp.Or(outcome.Fail, outcome.Warn, outcome.Pass)
		if condition == nil {
			continue
		}
		if condition.When != "" {
			// Still honor explicit connection outcomes before a default pass.
			if missingVersion && strings.HasPrefix(strings.TrimSpace(condition.When), "version ") {
				versionUnavailable = true
				continue
			}
			match, err := compareDatabaseConditionalToActual(condition.When, &databaseConnection)
			if err != nil {
				return result, errors.Wrap(err, "failed to compare postgres database conditional")
			}
			if !match {
				continue
			}
		} else if versionUnavailable {
			break
		}

		result.IsFail = condition == outcome.Fail
		result.IsWarn = condition == outcome.Warn
		result.IsPass = condition == outcome.Pass
		result.Message = condition.Message
		result.URI = condition.URI
		if result.IsFail && condition.When != "" && databaseConnection.Error != "" {
			result.Message += " " + databaseConnection.Error
		}
		return result, nil
	}
	if versionUnavailable {
		result.IsFail = true
		result.Message = "Cannot check the PostgreSQL version. Verify the database connection and server version."
	}
	return result, nil
}

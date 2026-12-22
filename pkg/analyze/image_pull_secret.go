package analyzer

import (
	"encoding/json"
	"fmt"
	"path"

	"github.com/pkg/errors"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
)

type AnalyzeImagePullSecret struct {
	analyzer *troubleshootv1beta2.ImagePullSecret
}

func (a *AnalyzeImagePullSecret) Title() string {
	title := a.analyzer.CheckName
	if title == "" {
		title = "Image Pull Secrets"
	}

	return title
}

func (a *AnalyzeImagePullSecret) IsExcluded() (bool, error) {
	return isExcluded(a.analyzer.Exclude)
}

func (a *AnalyzeImagePullSecret) Analyze(getFile getCollectedFileContents, findFiles getChildCollectedFileContents) ([]*AnalyzeResult, error) {
	result, err := a.analyzeImagePullSecret(a.analyzer, findFiles)
	if err != nil {
		return nil, err
	}
	result.Strict = a.analyzer.Strict.BoolOrDefaultFalse()
	return []*AnalyzeResult{result}, nil
}

func (a *AnalyzeImagePullSecret) analyzeImagePullSecret(analyzer *troubleshootv1beta2.ImagePullSecret, getChildCollectedFileContents getChildCollectedFileContents) (*AnalyzeResult, error) {
	pattern := path.Join(constants.CLUSTER_RESOURCES_DIR, constants.CLUSTER_RESOURCES_IMAGE_PULL_SECRETS, "*", "*.json")
	imagePullSecrets, err := getChildCollectedFileContents(pattern, nil)
	if err != nil && !errors.Is(err, ErrNoCollectedFiles) {
		return nil, errors.Wrap(err, "failed to get file contents for image pull secrets")
	}

	found := false
	for _, data := range imagePullSecrets {
		var usernames map[string]string
		if err := json.Unmarshal(data, &usernames); err != nil {
			return nil, errors.Wrap(err, "failed to parse registry secret")
		}
		if _, ok := usernames[analyzer.RegistryName]; ok {
			found = true
		}
	}

	result := AnalyzeResult{
		Title:   a.Title(),
		IconKey: "kubernetes_image_pull_secret",
		IconURI: "https://troubleshoot.sh/images/analyzer-icons/image-pull-secret.svg?w=16&h=14",
		IsPass:  found,
		IsFail:  !found,
	}
	for _, outcome := range analyzer.Outcomes {
		if outcome == nil {
			continue
		}
		selected := outcome.Fail
		if found {
			selected = outcome.Pass
		}
		if selected != nil {
			result.Message = selected.Message
			result.URI = selected.URI
		}
	}

	if result.Message == "" {
		if result.IsPass {
			result.Message = fmt.Sprintf("Credentials to pull from: %s found", analyzer.RegistryName)
		} else {
			result.Message = fmt.Sprintf("Credentials to pull from: %s not found", analyzer.RegistryName)
		}
	}
	return &result, nil
}

package analyzer

import (
	"fmt"
	"path"
	"reflect"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	"github.com/replicatedhq/troubleshoot/internal/clusterresources"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/replicatedhq/troubleshoot/pkg/constants"
	iutils "github.com/replicatedhq/troubleshoot/pkg/interfaceutils"
	"gopkg.in/yaml.v2"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/klog/v2"
)

// Filemap maps each lowercased kind to its file or directory under cluster-resources.
var Filemap = clusterresources.Paths

type AnalyzeClusterResource struct {
	analyzer *troubleshootv1beta2.ClusterResource
}

func (a *AnalyzeClusterResource) Title() string {
	title := a.analyzer.CheckName
	if title == "" {
		title = a.analyzer.CollectorName
	}

	return title
}

func (a *AnalyzeClusterResource) IsExcluded() (bool, error) {
	return isExcluded(a.analyzer.Exclude)
}

func (a *AnalyzeClusterResource) Analyze(getFile getCollectedFileContents, findFiles getChildCollectedFileContents) ([]*AnalyzeResult, error) {
	result, err := a.analyzeResource(a.analyzer, getFile)
	if err != nil {
		return nil, err
	}
	return []*AnalyzeResult{result}, nil
}

// FindResource looks up a Kubernetes resource by name in a support bundle.
// Namespaced resources use the default namespace if none is provided.
func FindResource(kind string, clusterScoped bool, namespace string, name string, getFileContents getCollectedFileContents) (interface{}, error) {
	kind = strings.ToLower(kind)
	resourceLocation, ok := Filemap[kind]
	if !ok {
		return nil, errors.New("failed to find resource")
	}

	datapath := path.Join(constants.CLUSTER_RESOURCES_DIR, resourceLocation)
	if !clusterScoped {
		if namespace == "" {
			namespace = "default"
		}
		datapath = path.Join(datapath, namespace+".json")
	}

	file, err := getFileContents(datapath)
	if err != nil {
		return nil, errors.Wrap(err, "failed to read collected resources")
	}

	var resource interface{}
	err = yaml.Unmarshal(file, &resource)
	if err != nil {
		return nil, errors.Wrap(err, "failed to parse data as yaml doc")
	}

	items, err := resourceItems(kind, resource)
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		resourceName, err := iutils.GetAtPath(item, "metadata.name")
		if err != nil {
			return nil, errors.Wrapf(err, "Failed to find resource with name: %s", name)
		}
		if resourceName == name {
			return item, nil
		}
	}

	return nil, nil
}

// The namespace collector writes an array for a namespace filter and a single
// object for a single namespace. All other resources use Kubernetes lists.
func resourceItems(kind string, resource any) ([]any, error) {
	if kind == "namespace" {
		if namespaces, ok := resource.([]any); ok {
			return namespaces, nil
		}
		if ns, ok := resource.(map[any]any); ok && ns["items"] == nil && ns["metadata"] != nil {
			return []any{ns}, nil
		}
	}
	items, err := iutils.GetAtPath(resource, "items")
	if err != nil {
		return nil, errors.Wrap(err, "failed to get items from file")
	}
	if items == nil {
		return nil, nil
	}
	list, ok := items.([]any)
	if !ok {
		return nil, errors.Errorf("expected a list of %s items", kind)
	}
	return list, nil
}

func compareWhentoResource(w string, actual interface{}) (bool, error) {

	// check our "when" has operators
	var whenSplit []string
	if strings.ContainsAny(w, "!=<>") {
		whenSplit = strings.Split(strings.TrimSpace(w), " ")
	} else {
		return false, errors.New("no operators found")
	}

	// let's first check if we can cast "actual" as an int, that should inform us what comparison we're doing
	actualAsInt, ok := actual.(int)
	if ok {
		// it's an int! we can do integer comparison here
		// we're going to re-use an ill-fitting bit of code from the deployment analyzer for now
		return compareActualToWhen(w, actualAsInt)
	}

	// if we've fallen through here we're going to have to try a bit harder to work out what we're comparing
	// let's try making it a string
	actualAsString, ok := actual.(string)
	if !ok {
		return false, errors.New("could not cast found value as string")
	}

	// now we can try checking if it's a "quantity"
	actualASQuantity, err := resource.ParseQuantity(actualAsString)
	if err == nil {
		// it's probably a size, we can do some comparison here
		// but I'm being lazy here so we'll convert our last argument to an int and throw it back at our existing int comparison function
		whenAsQuantity, err := resource.ParseQuantity(whenSplit[1])
		if err != nil {
			// our when wasn't a size! naughty user
			return false, errors.New("Cannot compare size with not size")
		}
		whenIntAsString := strconv.FormatInt(whenAsQuantity.Value(), 10)
		// re-use that same compare function from earlier, might as well
		return compareActualToWhen(whenSplit[0]+" "+whenIntAsString, int(actualASQuantity.Value()))

	}

	return false, errors.New("could not match comparison method for result")
}

func analyzeWhenField(actual interface{}, outcomes []*troubleshootv1beta2.Outcome, checkName string) (*AnalyzeResult, error) {

	result := &AnalyzeResult{
		Title:   checkName,
		IconKey: "kubernetes_text_analyze",
		IconURI: "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg?w=13&h=16",
	}

	for _, outcome := range outcomes {
		if outcome.Fail != nil {
			if outcome.Fail.When != "" {
				compareResult, err := compareWhentoResource(outcome.Fail.When, actual)
				if err != nil {
					return nil, errors.Wrapf(err, "failed to process when statement: %s", outcome.Fail.When)
				}
				if compareResult {
					result.IsFail = true
					result.Message = outcome.Fail.Message
					result.URI = outcome.Fail.URI
					return result, nil
				}
			} else {
				result.IsFail = true
				result.Message = outcome.Fail.Message
				result.URI = outcome.Fail.URI

				return result, nil
			}
		}
		if outcome.Warn != nil {

			if outcome.Warn.When != "" {
				compareResult, err := compareWhentoResource(outcome.Warn.When, actual)
				if err != nil {
					return nil, errors.Wrapf(err, "failed to process when statement: %s", outcome.Warn.When)
				}
				if compareResult {
					result.IsWarn = true
					result.Message = outcome.Warn.Message
					result.URI = outcome.Warn.URI
					return result, nil
				}
			} else {
				result.IsWarn = true
				result.Message = outcome.Warn.Message
				result.URI = outcome.Warn.URI

				return result, nil
			}

		}
		if outcome.Pass != nil {

			if outcome.Pass.When != "" {
				compareResult, err := compareWhentoResource(outcome.Pass.When, actual)
				if err != nil {
					return nil, errors.Wrapf(err, "failed to process when statement: %s", outcome.Pass.When)
				}
				if compareResult {
					result.IsPass = true
					result.Message = outcome.Pass.Message
					result.URI = outcome.Pass.URI
					return result, nil
				}
			} else {
				result.IsPass = true
				result.Message = outcome.Pass.Message
				result.URI = outcome.Pass.URI

				return result, nil
			}
		}
	}

	return &AnalyzeResult{
		Title:   checkName,
		IconKey: "kubernetes_text_analyze",
		IconURI: "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg",
		IsFail:  true,
		Message: "Invalid analyzer",
	}, nil
}

func (a *AnalyzeClusterResource) analyzeResource(analyzer *troubleshootv1beta2.ClusterResource, getFileContents getCollectedFileContents) (*AnalyzeResult, error) {
	selected, err := FindResource(analyzer.Kind, analyzer.ClusterScoped, analyzer.Namespace, analyzer.Name, getFileContents)
	if err != nil {
		klog.Errorf("failed to find resource: %v", err)
	}
	if err != nil || selected == nil {
		var message string
		if analyzer.ClusterScoped {
			message = fmt.Sprintf("%s %s does not exist", analyzer.Kind, analyzer.Name)
		} else {
			message = fmt.Sprintf("%s %s in namespace %s does not exist", analyzer.Kind, analyzer.Name, analyzer.Namespace)
		}
		return &AnalyzeResult{
			Title:   a.Title(),
			IconKey: "kubernetes_text_analyze",
			IconURI: "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg",
			IsFail:  true,
			Message: message,
		}, nil
	}

	actual, err := iutils.GetAtPath(selected, analyzer.YamlPath)
	if err != nil {
		klog.Errorf("invalid yaml path: %s for kind: %s: %v", analyzer.YamlPath, analyzer.Kind, err)
		return &AnalyzeResult{
			Title:   a.Title(),
			IconKey: "kubernetes_text_analyze",
			IconURI: "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg",
			IsFail:  true,
			Message: "YAML path provided is invalid",
		}, nil
	}

	var expected interface{}
	err = yaml.Unmarshal([]byte(analyzer.ExpectedValue), &expected)
	if err != nil {
		return nil, errors.Wrap(err, "failed to parse expected value as yaml doc")
	}

	actualYAML, err := yaml.Marshal(actual)
	if err != nil {
		return nil, errors.Wrap(err, "failed to marshal actual value")
	}

	if analyzer.ExpectedValue != "" {
		result, err := analyzeValue(expected, actual, analyzer.Outcomes, a.Title())
		if err != nil {
			return nil, err
		}
		if result != nil {
			return result, nil
		}
	} else if analyzer.RegexPattern != "" {
		result, err := analyzeRegexPattern(analyzer.RegexPattern, actualYAML, analyzer.Outcomes, a.Title())
		if err != nil {
			return nil, err
		}
		if result != nil {
			return result, nil
		}
	} else if analyzer.RegexGroups != "" {
		result, err := analyzeRegexGroups(analyzer.RegexGroups, actualYAML, analyzer.Outcomes, a.Title())
		if err != nil {
			return nil, err
		}
		if result != nil {
			return result, nil
		}
	} else {
		// fall through to comparing from the when key
		result, err := analyzeWhenField(actual, analyzer.Outcomes, a.Title())
		if err != nil {
			return nil, err
		}
		if result != nil {
			return result, nil
		}
	}

	return &AnalyzeResult{
		Title:   a.Title(),
		IconKey: "kubernetes_text_analyze",
		IconURI: "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg",
		IsFail:  true,
		Message: "Invalid analyzer",
	}, nil
}

func analyzeValue(expected interface{}, actual interface{}, outcomes []*troubleshootv1beta2.Outcome, checkName string) (*AnalyzeResult, error) {
	var err error

	equal := reflect.DeepEqual(actual, expected)

	result := &AnalyzeResult{
		Title:   checkName,
		IconKey: "kubernetes_text_analyze",
		IconURI: "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg?w=13&h=16",
	}

	for _, outcome := range outcomes {
		if outcome.Fail != nil {
			when := false
			if outcome.Fail.When != "" {
				when, err = strconv.ParseBool(outcome.Fail.When)
				if err != nil {
					return nil, errors.Wrapf(err, "failed to process when statement: %s", outcome.Fail.When)
				}
			}

			if when == equal {
				result.IsFail = true
				result.Message = outcome.Fail.Message
				result.URI = outcome.Fail.URI
				return result, nil
			}
		} else if outcome.Warn != nil {
			when := false
			if outcome.Warn.When != "" {
				when, err = strconv.ParseBool(outcome.Warn.When)
				if err != nil {
					return nil, errors.Wrapf(err, "failed to process when statement: %s", outcome.Warn.When)
				}
			}

			if when == equal {
				result.IsWarn = true
				result.Message = outcome.Warn.Message
				result.URI = outcome.Warn.URI
				return result, nil
			}
		} else if outcome.Pass != nil {
			when := true // default to passing when values are equal
			if outcome.Pass.When != "" {
				when, err = strconv.ParseBool(outcome.Pass.When)
				if err != nil {
					return nil, errors.Wrapf(err, "failed to process when statement: %s", outcome.Pass.When)
				}
			}

			if when == equal {
				result.IsPass = true
				result.Message = outcome.Pass.Message
				result.URI = outcome.Pass.URI
				return result, nil
			}
		}
	}

	return &AnalyzeResult{
		Title:   checkName,
		IconKey: "kubernetes_text_analyze",
		IconURI: "https://troubleshoot.sh/images/analyzer-icons/text-analyze.svg",
		IsFail:  true,
		Message: "Invalid analyzer",
	}, nil
}

package analyzer

import (
	"encoding/json"
	"testing"

	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"github.com/stretchr/testify/assert"
)

func TestAnalyzeMysql_Analyze(t *testing.T) {
	outcomes := func(warnWhen string) []*troubleshootv1beta2.Outcome {
		return []*troubleshootv1beta2.Outcome{
			{
				Warn: &troubleshootv1beta2.SingleOutcome{
					When:    warnWhen,
					Message: "MySQL 8.4 or later is recommended",
				},
			},
			{
				Pass: &troubleshootv1beta2.SingleOutcome{
					Message: "The MySQL server is ready",
				},
			},
		}
	}

	tests := []struct {
		name     string
		warnWhen string
		want     AnalyzeResult
	}{
		{
			name:     "warn condition matches",
			warnWhen: "version < 8.4.x",
			want: AnalyzeResult{
				IsWarn:  true,
				Message: "MySQL 8.4 or later is recommended",
			},
		},
		{
			name:     "warn condition does not match",
			warnWhen: "version < 8.0.x",
			want: AnalyzeResult{
				IsPass:  true,
				Message: "The MySQL server is ready",
			},
		},
		{
			name: "warn without a condition",
			want: AnalyzeResult{
				IsWarn:  true,
				Message: "MySQL 8.4 or later is recommended",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &AnalyzeMysql{
				analyzer: &troubleshootv1beta2.DatabaseAnalyze{
					Outcomes: outcomes(tt.warnWhen),
				},
			}

			getFile := func(_ string) ([]byte, error) {
				return json.Marshal(map[string]any{
					"isConnected": true,
					"version":     "8.0.36",
				})
			}

			got, err := a.Analyze(getFile, nil)
			assert.NoError(t, err)

			tt.want.Title = "mysql"
			tt.want.IconKey = "kubernetes_mysql_analyze"
			tt.want.IconURI = "https://troubleshoot.sh/images/analyzer-icons/mysql-analyze.svg"
			assert.Equal(t, []*AnalyzeResult{&tt.want}, got)
		})
	}
}

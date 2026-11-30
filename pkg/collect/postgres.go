package collect

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/jackc/pgx/v5"
	"github.com/pkg/errors"
	troubleshootv1beta2 "github.com/replicatedhq/troubleshoot/pkg/apis/troubleshoot/v1beta2"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/klog/v2"
)

type CollectPostgres struct {
	Collector    *troubleshootv1beta2.Database
	BundlePath   string
	Namespace    string
	ClientConfig *rest.Config
	Client       kubernetes.Interface
	Context      context.Context
	RBACErrors
}

func (c *CollectPostgres) Title() string {
	return getCollectorName(c)
}

func (c *CollectPostgres) IsExcluded() (bool, error) {
	return isExcluded(c.Collector.Exclude)
}

func (c *CollectPostgres) createConnectConfig() (*pgx.ConnConfig, error) {
	if c.Collector.URI == "" {
		return nil, errors.New("postgres uri cannot be empty")
	}

	var clientCert, clientKey string
	if c.Collector.TLS != nil {
		klog.V(2).Infof("Connecting to postgres with TLS client config")
		caCert, cert, key, err := getTLSParamTriplet(c.Context, c.Client, c.Collector.TLS)
		if err != nil {
			return nil, err
		}
		clientCert, clientKey = cert, key

		if (clientCert == "") != (clientKey == "") {
			return nil, errors.New(`both "sslcert" and "sslkey" are required`)
		}

		// Only the CA cert is configured through libpq TLS environment
		// variables, which pgx consumes while parsing the connection string:
		// https://www.postgresql.org/docs/current/libpq-envars.html
		//
		// The client certificate and key are loaded directly into the parsed
		// config below instead. Since pgx v5.13.0, certificates configured
		// through PGSSLCERT/PGSSLKEY are lazily (re)read from their files on
		// every TLS handshake, which cannot work here: the temporary files
		// holding them are removed once this function returns, before the
		// connection is established.
		if caCert != "" {
			// Drop the CA cert to a file and set the path to its environment
			// variable. The environment variable is unset after the connection
			// config is created and its file is deleted as well.
			tmpdir, err := os.MkdirTemp("", "ts-postgres-collector")
			if err != nil {
				return nil, errors.Wrap(err, "failed to create temp dir to store postgres collector TLS files")
			}
			defer os.RemoveAll(tmpdir)

			caCertPath := filepath.Join(tmpdir, "ca.crt")
			err = os.WriteFile(caCertPath, []byte(caCert), 0644)
			if err != nil {
				return nil, errors.Wrap(err, "failed to write ca cert to file")
			}
			err = os.Setenv("PGSSLROOTCERT", caCertPath)
			if err != nil {
				return nil, errors.Wrap(err, "failed to set PGSSLROOTCERT environment variable")
			}
			klog.V(2).Infof("'PGSSLROOTCERT' environment variable set to %q", caCertPath)
			defer os.Unsetenv("PGSSLROOTCERT")
		}
	}

	cfg, err := pgx.ParseConfig(c.Collector.URI)
	if err != nil {
		return nil, errors.Wrap(err, "failed to parse postgres config")
	}
	klog.V(2).Infof("Successfully parsed postgres config")

	if clientCert != "" {
		certPair, err := tls.X509KeyPair([]byte(clientCert), []byte(clientKey))
		if err != nil {
			return nil, errors.Wrap(err, "failed to load client certificate")
		}
		// Set the certificate on every TLS config pgx may connect with. Doing
		// so explicitly overrides the file-backed certificate loader pgx
		// registers for sslcert/sslkey settings, including any inherited from
		// the process environment.
		tlsConfigs := []*tls.Config{cfg.TLSConfig}
		for _, fallback := range cfg.Fallbacks {
			tlsConfigs = append(tlsConfigs, fallback.TLSConfig)
		}
		for _, tlsConfig := range tlsConfigs {
			if tlsConfig != nil {
				tlsConfig.Certificates = []tls.Certificate{certPair}
			}
		}
	}

	return cfg, nil
}

func (c *CollectPostgres) connect() (*pgx.Conn, error) {
	connCfg, err := c.createConnectConfig()
	if err != nil {
		return nil, err
	}

	conn, err := pgx.ConnectConfig(c.Context, connCfg)
	if err != nil {
		return nil, err
	}

	return conn, nil
}

func (c *CollectPostgres) Collect(progressChan chan<- interface{}) (CollectorResult, error) {
	databaseConnection := DatabaseConnection{}

	conn, err := c.connect()
	if err != nil {
		klog.V(2).Infof("Postgres connection error: %s", err.Error())
		databaseConnection.Error = err.Error()
	} else {
		klog.V(2).Info("Successfully connected to postgres")
		defer conn.Close(c.Context)

		query := `select version()`
		row := conn.QueryRow(c.Context, query)
		version := ""
		if err := row.Scan(&version); err != nil {
			databaseConnection.Error = err.Error()
		} else {
			databaseConnection.IsConnected = true

			postgresVersion, err := parsePostgresVersion(version)
			if err != nil {
				databaseConnection.Version = "Unknown"
				databaseConnection.Error = err.Error()
			} else {
				databaseConnection.Version = postgresVersion
			}
		}
	}

	b, err := json.Marshal(databaseConnection)
	if err != nil {
		return nil, errors.Wrap(err, "failed to marshal database connection")
	}

	collectorName := c.Collector.CollectorName
	if collectorName == "" {
		collectorName = "postgres"
	}

	output := NewResult()
	output.SaveResult(c.BundlePath, fmt.Sprintf("postgres/%s.json", collectorName), bytes.NewBuffer(b))

	return output, nil
}

func parsePostgresVersion(postgresVersion string) (string, error) {
	re := regexp.MustCompile("PostgreSQL ([0-9.]*)")
	matches := re.FindStringSubmatch(postgresVersion)
	if len(matches) < 2 {
		return "", errors.Errorf("postgres version did not match regex: %q", postgresVersion)
	}

	return matches[1], nil

}

package cli

import (
	"os"

	"github.com/pkg/errors"
	"github.com/replicatedhq/troubleshoot/pkg/supportbundle"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

const (
	uploadDestinationHelp = "the verified license domain or replicated.app"
	uploadDomainHelp      = "override the upload host (defaults to " + uploadDestinationHelp + ")"
)

func UploadCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "upload [bundle-file]",
		Args:  cobra.ExactArgs(1),
		Short: "Upload a support bundle to " + uploadDestinationHelp,
		Long: `Upload a support bundle for analysis and troubleshooting.

This command automatically extracts the license ID and app slug from the bundle if not provided.
By default, it uses the verified license domain. If the bundle has no license
endpoint or you specify a different license ID, it uses replicated.app.

For a custom domain, use the account that collected the bundle on this machine
or specify a trusted host with --upload-domain.

Examples:
  # Auto-detect license and app from bundle
  support-bundle upload bundle.tar.gz

  # Specify license ID explicitly
  support-bundle upload bundle.tar.gz --license-id YOUR_LICENSE_ID

  # Specify both license and app
  support-bundle upload bundle.tar.gz --license-id YOUR_LICENSE_ID --app-slug my-app

  # Override the upload domain
  support-bundle upload bundle.tar.gz --upload-domain updates.example.com`,
		RunE: func(cmd *cobra.Command, args []string) error {
			v := viper.GetViper()
			bundlePath := args[0]

			// Check if bundle file exists
			if _, err := os.Stat(bundlePath); os.IsNotExist(err) {
				return errors.Errorf("bundle file does not exist: %s", bundlePath)
			}

			// Get upload parameters
			licenseID := v.GetString("license-id")
			appSlug := v.GetString("app-slug")
			uploadDomain := v.GetString("upload-domain")

			// Use auto-detection for uploads
			if err := supportbundle.UploadBundleAutoDetect(bundlePath, licenseID, appSlug, uploadDomain); err != nil {
				return errors.Wrap(err, "upload failed")
			}

			return nil
		},
	}

	cmd.Flags().String("license-id", "", "license ID for authentication (auto-detected from bundle if not provided)")
	cmd.Flags().String("app-slug", "", "application slug (auto-detected from bundle if not provided)")
	cmd.Flags().String("upload-domain", "", uploadDomainHelp)

	return cmd
}

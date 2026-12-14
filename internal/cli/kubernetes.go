package cli

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/discovery"
	"github.com/ashita-ai/tessera/internal/domain"
)

func newDiscoverKubernetesCmd() *cobra.Command {
	var server, key, format, namespace, kubeContext, file string
	var importServer, importLocal bool
	cmd := &cobra.Command{
		Use:   "k8s",
		Args:  cobra.NoArgs,
		Short: "Map Kubernetes workloads and Services from rendered manifests or kubectl",
		Long: "Preview workloads and Services with local kubectl or rendered manifests. " +
			"Use --import to run kubectl on the Tessera server. With --import-local, this machine reads one namespace and sends a minimal dependency map to the server.",
		Example: `  helm template my-app ./chart | tessera discover k8s --file -
  tessera discover k8s --file deployment.yaml -n shop
  tessera discover k8s --context dev -n shop
  tessera discover k8s --import-local --context dev -n shop`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := validateFormat(format); err != nil {
				return err
			}

			var res *domain.InfraDiscoveryResponse
			var err error
			switch {
			case cmd.Flags().Changed("file"):
				res, err = previewKubernetes(cmd.InOrStdin(), file, namespace)
			case importLocal:
				if !discovery.IsValidKubernetesNamespace(namespace) {
					return fmt.Errorf("--import-local requires a single valid namespace. Specify -n <namespace>")
				}
				// Import mode rejects partial lists before an incomplete map can
				// replace the server's evidence. The nil store keeps reads local.
				local, readErr := discovery.DiscoverKubernetes(cmd.Context(), nil, kubeContext, namespace, true)
				if readErr != nil {
					return readErr
				}
				payload := discovery.NewKubernetesSnapshot(local)
				// Keep malformed resource identities on this machine.
				if _, err := payload.Map(); err != nil {
					return fmt.Errorf("invalid local Kubernetes map: %w", err)
				}
				res = new(domain.InfraDiscoveryResponse)
				err = serverJSON(cmd.Context(), http.MethodPost, server, key, "/api/v1/discover/k8s/snapshot", payload, res)
			case importServer:
				payload := map[string]any{"namespace": namespace, "context": kubeContext, "auto_import": true}
				res = new(domain.InfraDiscoveryResponse)
				err = serverJSON(cmd.Context(), http.MethodPost, server, key, "/api/v1/discover/k8s", payload, res)
				if err != nil && strings.Contains(err.Error(), "kubectl CLI not found") {
					return fmt.Errorf("%w. To use kubectl on this machine instead, run tessera discover k8s --import-local -n <namespace>", err)
				}
			default:
				res, err = discovery.DiscoverKubernetes(cmd.Context(), nil, kubeContext, namespace, false)
			}
			if err != nil {
				return err
			}
			return writeInfraReport(cmd.OutOrStdout(), res, format)
		},
	}
	flags := cmd.Flags()
	flags.StringVarP(&namespace, "namespace", "n", "", "Kubernetes namespace (required for --import-local, otherwise defaults to all non-system namespaces)")
	flags.StringVar(&kubeContext, "context", "", "kubectl context override on the machine running kubectl")
	flags.BoolVar(&importServer, "import", false, "Discover and import workloads using kubectl on the Tessera server")
	flags.BoolVar(&importLocal, "import-local", false, "Use local kubectl to replace namespace evidence on the server (requires admin scope on authenticated servers)")
	flags.StringVar(&server, "server", envOr("TESSERA_URL", "http://localhost:9440"), "Tessera server URL")
	addAPIKeyFlag(cmd, &key)
	flags.StringVarP(&format, "format", "f", "table", "Output format (table|json)")
	flags.StringVar(&file, "file", "", "Preview rendered YAML or JSON locally, using - for stdin")
	cmd.MarkFlagsMutuallyExclusive("file", "context")
	cmd.MarkFlagsMutuallyExclusive("file", "import", "import-local")
	return cmd
}

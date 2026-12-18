package cli

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/domain"
)

const dependenciesPath = "/api/v1/dependencies"

func newDependencyCmd() *cobra.Command {
	var server, key, format string
	cmd := &cobra.Command{
		Use: "dependency", Short: "Declare consumer usage and require release review",
		Example: `  tessera dependency list --producer PRODUCER_ID
  tessera dependency declare --consumer CONSUMER_ID --producer PRODUCER_ID --interface INTERFACE_ID --operation 'GET /orders'
  tessera dependency condition DECLARATION_ID --trigger operation_change --if-updated-at TIMESTAMP`,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error { return validateFormat(format) },
	}
	addServerFlags(cmd, &server, &key)
	cmd.PersistentFlags().StringVarP(&format, "format", "f", "table", "Output format (table|json)")
	var consumer, producer, operation, iface, trigger, updated string
	var fields []string
	var verificationKey, expectedCondition string
	list := &cobra.Command{
		Use: "list", Short: "List declarations, inferred links and traffic for a service ID", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if consumer == "" && producer == "" {
				return fmt.Errorf("provide --consumer or --producer with an exact service ID")
			}
			q := url.Values{"consumer_service_id": {consumer}, "producer_service_id": {producer}}
			var result struct {
				Dependencies []domain.ServiceDependency `json:"dependencies"`
			}
			if err := serverJSON(cmd.Context(), http.MethodGet, server, key, dependenciesPath+"?"+q.Encode(), nil, &result); err != nil {
				return err
			}
			if operation != "" || iface != "" {
				matches := []domain.ServiceDependency{}
				for _, d := range result.Dependencies {
					if (operation == "" || d.OperationKey == operation) && (iface == "" || d.InterfaceID == iface) {
						matches = append(matches, d)
					}
				}
				result.Dependencies = matches
			}
			if format == "json" {
				return writeJSON(cmd.OutOrStdout(), result)
			}
			return printDependencies(cmd, result.Dependencies)
		},
	}
	save := func(cmd *cobra.Command, path string, body any) error {
		var d domain.ServiceDependency
		if err := serverJSON(cmd.Context(), http.MethodPost, server, key, path, body, &d); err != nil {
			return err
		}
		if d.ID == "" {
			return fmt.Errorf("server returned no dependency")
		}
		if format == "json" {
			return writeJSON(cmd.OutOrStdout(), d)
		}
		return printDependencies(cmd, []domain.ServiceDependency{d})
	}
	declare := &cobra.Command{
		Use: "declare", Short: "Create a declaration for an exact operation without replacing another team member's work", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if consumer == "" || producer == "" || iface == "" || strings.TrimSpace(operation) == "" || strings.TrimSpace(operation) == "*" {
				return fmt.Errorf("provide --consumer, --producer, --interface and an exact --operation")
			}
			return save(cmd, dependenciesPath, map[string]any{
				"consumer_service_id": consumer, "producer_service_id": producer, "interface_id": iface,
				"operation_key": operation, "expected_updated_at": "", "used_fields": fields,
			})
		},
	}
	for _, c := range []*cobra.Command{list, declare} {
		c.Flags().StringVar(&producer, "producer", "", "Producer service ID")
		c.Flags().StringVar(&consumer, "consumer", "", "Consumer service ID")
		c.Flags().StringVar(&operation, "operation", "", "Exact operation key")
		c.Flags().StringVar(&iface, "interface", "", "Producer interface ID")
	}
	declare.Flags().StringArrayVar(&fields, "field", nil, "Response field the consumer uses (repeat for more, omit for all)")
	condition := &cobra.Command{
		Use: "condition DECLARATION_ID", Short: "Set or clear a consumer release condition on the reviewed declaration",
		Args: cobra.ExactArgs(1),
		Long: `Use operation_change to require approval on changes to this operation or findings without operation scope.
Use interface_change to review all changes to this interface, including compatible changes to unrelated operations.
Use signed_operation_change or signed_interface_change with --verification-key to require a signed check.
Use off to remove the extra condition. Standard breaking-change checks still apply.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if !commandID.MatchString(args[0]) {
				return fmt.Errorf("use an exact declaration ID")
			}
			if !domain.ReleaseTrigger(trigger).Valid() && trigger != "off" {
				return fmt.Errorf("choose an operation, interface or signed review trigger, or off")
			}
			if ts, err := time.Parse(time.RFC3339Nano, updated); err != nil || ts.IsZero() {
				return fmt.Errorf("set --if-updated-at to the updated_at timestamp from dependency list")
			}
			body := map[string]string{"trigger": trigger, "expected_updated_at": updated}
			if domain.ReleaseTrigger(trigger).Signed() {
				if verificationKey == "" {
					return fmt.Errorf("signed conditions require --verification-key")
				}
				public, err := readVerificationKey(verificationKey)
				if err != nil {
					return err
				}
				body["verification_key"] = public
			} else if cmd.Flags().Changed("verification-key") {
				return fmt.Errorf("--verification-key requires a signed trigger")
			}
			if cmd.Flags().Changed("if-condition") {
				if !commandID.MatchString(expectedCondition) {
					return fmt.Errorf("--if-condition requires the current release condition ID")
				}
				body["expected_condition_id"] = expectedCondition
			}
			return save(cmd, dependenciesPath+"/"+url.PathEscape(args[0])+"/release-condition", body)
		},
	}
	condition.Flags().StringVar(&trigger, "trigger", "", "operation_change, interface_change, signed_operation_change, signed_interface_change or off")
	condition.Flags().StringVar(&verificationKey, "verification-key", "", "Ed25519 public key file in PKIX PEM format")
	condition.Flags().StringVar(&expectedCondition, "if-condition", "", "Current condition ID (required to edit or remove signed conditions)")
	condition.Flags().StringVar(&updated, "if-updated-at", "", "Require this exact declaration timestamp")
	cmd.AddCommand(list, declare, condition, inspectAgreementCmd(&server, &key, &format))
	return cmd
}

func printDependencies(cmd *cobra.Command, deps []domain.ServiceDependency) error {
	tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tCONSUMER\tPRODUCER\tINTERFACE\tOPERATION\tSOURCE\tFIELDS\tREVIEW\tUPDATED_AT")
	for _, d := range deps {
		trigger := "-"
		if d.ReleaseCondition != nil {
			trigger = string(d.ReleaseCondition.Trigger)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", d.ID, cmp.Or(d.ConsumerServiceName, d.ConsumerServiceID),
			cmp.Or(d.ProducerServiceName, d.ProducerServiceID), cmp.Or(d.InterfaceName, d.InterfaceID, "-"), d.OperationKey, d.Source,
			cmp.Or(strings.Join(d.UsedFields, ","), "-"), trigger, d.UpdatedAt.Format(time.RFC3339Nano))
	}
	return tw.Flush()
}

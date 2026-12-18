package cli

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ashita-ai/tessera/internal/coordinator"
	"github.com/ashita-ai/tessera/internal/domain"
)

func (opt *changeSetOptions) finalizeCmd() *cobra.Command {
	var actor, token string
	cmd := &cobra.Command{
		Use:   "finalize <id> --if-review <token>",
		Short: "Publish as the producer after all required consumers consent and at least one requests confirmation",
		Long:  "Review every response with tessera changeset show. When a required consumer replies ready and all conditions are met, use next_action.finalization_token from that review. A change in the proposal, responses or impact requires another review.",
		Args:  changeSetIDArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := hex.DecodeString(token); len(token) != 64 || err != nil || token != strings.ToLower(token) {
				return fmt.Errorf("--if-review requires the finalization token from tessera changeset show")
			}
			path := changeSetsPath + "/" + url.PathEscape(args[0]) + "/finalize"
			if opt.format != "json" {
				path = addView(path, "brief")
			}
			body := map[string]string{"finalization_token": token, "actor": actor}
			var raw json.RawMessage
			if err := serverJSON(cmd.Context(), http.MethodPost, opt.server, opt.apiKey, path, body, &raw); err != nil {
				return err
			}
			var result coordinator.ResponseBrief
			if err := json.Unmarshal(raw, &result); err != nil || result.ChangeSet == nil || result.ChangeSet.ID != args[0] || result.ChangeSet.Status != domain.ChangeSetPublished || result.ChangeSet.Forced || len(result.PublishedContracts) == 0 || result.PublicationReceipt == nil || result.PublicationReceipt.ID == "" || result.PublicationReceipt.SHA256 == "" {
				return fmt.Errorf("server did not confirm publication. Inspect the ChangeSet before retrying")
			}
			out := cmd.OutOrStdout()
			switch opt.format {
			case "json":
				return writeJSON(out, raw)
			case "brief":
				return json.NewEncoder(out).Encode(result)
			}
			fmt.Fprintf(out, "Published %s with producer confirmation.\nReceipt  %s · SHA-256 %s\n", result.ChangeSet.ID, result.PublicationReceipt.ID, result.PublicationReceipt.SHA256)
			for _, contract := range result.PublishedContracts {
				fmt.Fprintf(out, "  %s · %s · %s\n", contract.ID, contract.Protocol, contract.Version)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&token, "if-review", "", "Finalization token from the reviewed proposal (required)")
	cmd.Flags().StringVar(&actor, "actor", os.Getenv("USER"), "Actor name on an auth-disabled server")
	return cmd
}

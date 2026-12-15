package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"
)

const (
	watchFilename = "tessera-watches.json"
	maxWatchBytes = 512 << 10
)

type watchFile struct {
	Version int              `json:"version"`
	Watches []operationWatch `json:"watches"`
}

type operationWatch struct {
	Service               string `json:"service"`
	Operation             string `json:"operation"`
	Mode                  string `json:"mode"`
	Destination           string `json:"destination"`
	SpecPath              string `json:"spec_path,omitempty"`
	RegistrationFile      string `json:"registration_file,omitempty"`
	registrationOperation string
	registrationAdded     bool
	ambiguousWire         bool
}

type watchResult struct {
	Signal  string         `json:"signal"`
	Watch   operationWatch `json:"watch"`
	Status  string         `json:"status"`
	Reasons []string       `json:"reasons"`
	Callers []string       `json:"callers"`
}

type watchNotification struct {
	Destination string `json:"destination"`
	Text        string `json:"text"`
	Delivered   bool   `json:"delivered,omitempty"`
}

type watchPreview struct {
	BaseCommit    string              `json:"base_commit"`
	HeadCommit    string              `json:"head_commit,omitempty"`
	Results       []watchResult       `json:"results"`
	Notifications []watchNotification `json:"notifications"`
}

var watchDestination = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

func watchLabel(s string, size int) bool {
	return s != "" && len(s) <= size && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0 && !strings.Contains(s, "://") && !strings.Contains(s, "\\")
}

func watchPath(s string) bool {
	return watchLabel(s, 1024) && fs.ValidPath(s) && s != "." && !strings.ContainsAny(s, "\\:?#")
}

func decodeWatches(input io.Reader) ([]operationWatch, error) {
	data, err := io.ReadAll(io.LimitReader(input, maxWatchBytes+1))
	if err != nil || len(data) > maxWatchBytes || !utf8.Valid(data) {
		return nil, errors.New("expected a UTF-8 watch file up to 512 KiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var file watchFile
	if decoder.Decode(&file) != nil || decoder.Decode(new(any)) != io.EOF || file.Version != 1 || len(file.Watches) < 1 || len(file.Watches) > 100 {
		return nil, errors.New("expected a version 1 watch file with 1 to 100 watches and no unknown fields")
	}
	return validateWatches(file.Watches)
}

func validateWatches(rules []operationWatch) ([]operationWatch, error) {
	seen := make(map[[4]string]bool)
	for i, w := range rules {
		if !watchLabel(w.Service, 200) || !watchLabel(w.Operation, 500) || strings.ContainsAny(w.Operation, "*?#") ||
			!watchDestination.MatchString(w.Destination) {
			return nil, fmt.Errorf("watch %d needs an exact service, operation and lowercase destination name", i+1)
		}
		if (w.Mode != "any" && w.Mode != "breaking" && w.Mode != "source") || (w.Mode == "source" && w.RegistrationFile == "") {
			return nil, fmt.Errorf("watch %d needs mode any, breaking or source (requires registration_file)", i+1)
		}
		if (w.SpecPath == "" && w.RegistrationFile == "") || (w.SpecPath != "" && !watchPath(w.SpecPath)) || (w.RegistrationFile != "" && !watchPath(w.RegistrationFile)) {
			return nil, fmt.Errorf("watch %d needs a repository-relative spec_path or registration_file", i+1)
		}
		key := [4]string{w.Service, w.Operation, w.SpecPath, w.Destination}
		if seen[key] {
			return nil, fmt.Errorf("watch %d repeats an operation and destination", i+1)
		}
		seen[key] = true
	}
	return rules, nil
}

func readWatchFile(ctx context.Context, dir, filename, commit string) ([]operationWatch, error) {
	if !watchPath(filename) {
		return nil, errors.New("--file must be relative to the project directory")
	}
	if commit != "" {
		// Notification destinations must come from the trusted baseline.
		// Read the Git object itself, without following worktree symlinks.
		cmd := reviewGitCommand(ctx, dir, "cat-file", "blob", commit+":./"+filename)
		out, err := cmd.StdoutPipe()
		if err != nil || cmd.Start() != nil {
			return nil, errors.New("cannot read the baseline watch file")
		}
		rules, err := decodeWatches(out)
		out.Close()
		if cmd.Wait() != nil {
			return nil, errors.New("could not read the watch file from the baseline commit")
		}
		return rules, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := fs.Lstat(root.FS(), filename)
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("expected a regular local watch file. Export it from the contract catalog or use --file")
	}
	f, err := root.Open(filename)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return decodeWatches(f)
}

func newWatchCmd() *cobra.Command {
	var base, head, filename string
	var send, baselineRules bool
	cmd := &cobra.Command{
		Use:     "watch [directory]",
		Short:   "Preview operation changes for a Git comparison, optionally notifying Slack",
		Example: "  tessera watch\n  tessera watch --base origin/main --head HEAD --baseline-rules\n  tessera watch --base HEAD^ --head HEAD --notify",
		Args:    cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dir := "."
			if len(args) == 1 {
				dir = args[0]
			}
			if cmd.Flags().Changed("head") && strings.TrimSpace(head) == "" {
				return errors.New("--head requires a local Git revision")
			}
			if send && (head == "" || !cmd.Flags().Changed("base")) {
				return errors.New("--notify requires explicit --base and --head commits and reads rules from the base")
			}
			if head != "" && !cmd.Flags().Changed("base") {
				base = head + "^1"
			}
			ctx := cmd.Context()
			from, to, err := resolveReviewPair(ctx, dir, base, head)
			if err != nil {
				return err
			}
			var configCommit string
			if send || baselineRules {
				configCommit = from
			}
			rules, err := readWatchFile(ctx, dir, filename, configCommit)
			if err != nil {
				return err
			}
			var index reviewCallerIndex
			preview, err := index.previewWatches(ctx, dir, from, to, rules)
			if err != nil {
				return err
			}
			for _, result := range preview.Results {
				if result.Status == "incomplete" {
					err = errors.New("could not verify all watched operations. No notifications sent")
					break
				}
			}
			if send && err == nil {
				err = sendWatchAlerts(ctx, preview.Notifications, os.LookupEnv, deliverWatchSlack)
			}
			if writeErr := json.NewEncoder(cmd.OutOrStdout()).Encode(preview); writeErr != nil {
				return writeErr
			}
			return err
		},
	}
	cmd.Flags().StringVar(&base, "base", "HEAD", "Local Git baseline (defaults to the first parent with --head)")
	cmd.Flags().StringVar(&head, "head", "", "Compare this commit instead of tracked working files")
	cmd.Flags().StringVar(&filename, "file", watchFilename, "Project-relative JSON watch file")
	cmd.Flags().BoolVar(&baselineRules, "baseline-rules", false, "Preview using the watch file from the baseline commit")
	cmd.Flags().BoolVar(&send, "notify", false, "Send matching Slack alerts using trusted baseline rules and TESSERA_SLACK_<DESTINATION> secrets")
	return cmd
}
